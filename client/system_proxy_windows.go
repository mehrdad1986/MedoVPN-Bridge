//go:build windows

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"

	"golang.org/x/sys/windows/registry"
)

const windowsInternetSettingsKey = `Software\Microsoft\Windows\CurrentVersion\Internet Settings`

type systemProxyManager struct {
	mu         sync.Mutex
	active     bool
	key        registry.Key
	previous   map[string]registryValue
	applied    map[string]registryValue
	backupPath string
	address    string
}

type proxyBackup struct {
	Applied       string                   `json:"applied"`
	Previous      map[string]registryValue `json:"previous"`
	AppliedValues map[string]registryValue `json:"appliedValues"`
}

type registryValue = proxyRegistryValue

func newSystemProxyManager(backupPath string) *systemProxyManager {
	m := &systemProxyManager{backupPath: backupPath}
	if err := m.restoreStaleBackup(); err != nil {
		log.Printf("[system-proxy] stale proxy settings could not be restored: %v", err)
	}
	return m
}

func (m *systemProxyManager) Status() (bool, string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	key, err := registry.OpenKey(registry.CURRENT_USER, windowsInternetSettingsKey, registry.QUERY_VALUE)
	if err != nil {
		return false, "Cannot inspect Windows proxy: " + err.Error()
	}
	defer key.Close()
	server, err := readRegistryValue(key, "ProxyServer")
	if err != nil {
		return false, err.Error()
	}
	enabled, err := readRegistryValue(key, "ProxyEnable")
	if err != nil {
		return false, err.Error()
	}
	if m.active && server.Text == m.address && enabled.Number == 1 {
		return true, "Windows user proxy is using MedoFront."
	}
	if enabled.Number == 1 && server.Text != "" {
		return false, "Another Windows proxy is configured: " + server.Text + ". Disconnect it before connecting MedoFront."
	}
	return false, "Windows user proxy is not connected to MedoFront."
}

func (m *systemProxyManager) Enable(address string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.active {
		if m.address == "http="+address+";https="+address {
			current, err := readProxyValues(m.key)
			if err != nil {
				return fmt.Errorf("check the current Windows proxy before reconnecting: %w", err)
			}
			if current["ProxyServer"].Text == m.address && current["ProxyEnable"].Number == 1 {
				return nil
			}
			return errors.New("Windows proxy settings changed outside MedoFront; disconnect its proxy control before reconnecting")
		}
		return errors.New("disconnect the Windows proxy before changing its address")
	}
	if strings.TrimSpace(address) == "" {
		return errors.New("proxy address is empty")
	}
	// Recover a partial previous enable before a new snapshot can overwrite
	// its rollback record and lose the user's original Windows settings.
	if err := m.restoreStaleBackup(); err != nil {
		return fmt.Errorf("restore the pending Windows proxy rollback before reconnecting: %w", err)
	}
	key, err := registry.OpenKey(registry.CURRENT_USER, windowsInternetSettingsKey, registry.QUERY_VALUE|registry.SET_VALUE)
	if err != nil {
		return fmt.Errorf("open Windows Internet Settings: %w", err)
	}
	values := map[string]registryValue{}
	for _, name := range []string{"ProxyEnable", "ProxyServer", "ProxyOverride"} {
		values[name], err = readRegistryValue(key, name)
		if err != nil {
			_ = key.Close()
			return fmt.Errorf("read previous Windows %s setting: %w", name, err)
		}
	}
	if values["ProxyEnable"].Number == 1 && values["ProxyServer"].Text != "" {
		_ = key.Close()
		return errors.New("another Windows proxy is enabled; please disconnect it before connecting MedoFront")
	}
	server := "http=" + address + ";https=" + address
	override := values["ProxyOverride"].Text
	if !values["ProxyOverride"].Present {
		override = "<local>"
	}
	for _, bypass := range []string{"localhost", "127.*", "[::1]"} {
		if !containsProxyBypass(override, bypass) {
			if override != "" {
				override += ";"
			}
			override += bypass
		}
	}
	applied := map[string]registryValue{"ProxyServer": {Kind: registry.SZ, Text: server, Present: true}, "ProxyEnable": {Kind: registry.DWORD, Number: 1, Present: true}, "ProxyOverride": {Kind: registry.SZ, Text: override, Present: true}}
	backup := proxyBackup{Applied: server, Previous: values, AppliedValues: applied}
	if err := persistProxyBackup(m.backupPath, backup); err != nil {
		_ = key.Close()
		return fmt.Errorf("save rollback copy of Windows proxy settings: %w", err)
	}
	if err := key.SetStringValue("ProxyServer", server); err != nil {
		_ = os.Remove(m.backupPath)
		_ = key.Close()
		return fmt.Errorf("set Windows proxy server: %w", err)
	}
	if err := key.SetStringValue("ProxyOverride", override); err != nil {
		if restoreRegistry(key, values) == nil {
			_ = os.Remove(m.backupPath)
		}
		_ = key.Close()
		return fmt.Errorf("set Windows proxy bypass: %w", err)
	}
	if err := key.SetDWordValue("ProxyEnable", 1); err != nil {
		if restoreRegistry(key, values) == nil {
			_ = os.Remove(m.backupPath)
		}
		_ = key.Close()
		return fmt.Errorf("enable Windows proxy: %w", err)
	}
	m.key, m.previous, m.applied, m.active, m.address = key, values, applied, true, server
	notifyWindowsProxyChange()
	return nil
}

func (m *systemProxyManager) Disable() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.active {
		return m.restoreStaleBackup()
	}
	current, err := readProxyValues(m.key)
	if err != nil {
		return err
	}
	plan := proxyRestorePlan(current, m.previous, m.applied)
	if err := restoreRegistry(m.key, plan); err != nil {
		notifyWindowsProxyChange()
		return fmt.Errorf("restore previous Windows proxy settings (rollback retained for retry): %w", err)
	}
	if err := os.Remove(m.backupPath); err != nil && !os.IsNotExist(err) {
		return err
	}
	err = m.key.Close()
	m.key, m.previous, m.applied, m.active, m.address = 0, nil, nil, false, ""
	notifyWindowsProxyChange()
	return err
}
func readProxyValues(key registry.Key) (map[string]registryValue, error) {
	values := map[string]registryValue{}
	for _, name := range []string{"ProxyEnable", "ProxyServer", "ProxyOverride"} {
		v, err := readRegistryValue(key, name)
		if err != nil {
			return nil, err
		}
		values[name] = v
	}
	return values, nil
}

func persistProxyBackup(path string, backup proxyBackup) error {
	data, err := json.Marshal(backup)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	return atomicWriteFile(path, append(data, '\n'), 0600)
}

func (m *systemProxyManager) restoreStaleBackup() error {
	data, err := os.ReadFile(m.backupPath)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	var backup proxyBackup
	if err := json.Unmarshal(data, &backup); err != nil || backup.Applied == "" || len(backup.Previous) == 0 {
		return fmt.Errorf("invalid rollback record at %s", m.backupPath)
	}
	key, err := registry.OpenKey(registry.CURRENT_USER, windowsInternetSettingsKey, registry.QUERY_VALUE|registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer key.Close()
	current, err := readProxyValues(key)
	if err != nil {
		return err
	}
	if len(backup.AppliedValues) == 0 {
		// Recover records written by the previous version without overwriting
		// bypass edits made by another application.
		backup.AppliedValues = map[string]registryValue{"ProxyServer": {Kind: registry.SZ, Text: backup.Applied, Present: true}, "ProxyEnable": {Kind: registry.DWORD, Number: 1, Present: true}}
	}
	if err := restoreRegistry(key, proxyRestorePlan(current, backup.Previous, backup.AppliedValues)); err != nil {
		return err
	}

	if err := os.Remove(m.backupPath); err != nil && !os.IsNotExist(err) {
		return err
	}
	notifyWindowsProxyChange()
	return nil
}

func readRegistryValue(key registry.Key, name string) (registryValue, error) {
	if name == "ProxyEnable" {
		value, kind, err := key.GetIntegerValue(name)
		if err == registry.ErrNotExist {
			return registryValue{}, nil
		}
		if err != nil {
			return registryValue{}, err
		}
		return registryValue{Kind: kind, Number: value, Present: true}, nil
	}
	value, kind, err := key.GetStringValue(name)
	if err == registry.ErrNotExist {
		return registryValue{}, nil
	}
	if err != nil {
		return registryValue{}, err
	}
	return registryValue{Kind: kind, Text: value, Present: true}, nil
}

func restoreRegistry(key registry.Key, values map[string]registryValue) error {
	var first error
	for name, value := range values {
		var err error
		if !value.Present {
			err = key.DeleteValue(name)
			if err == registry.ErrNotExist {
				err = nil
			}
		} else if value.Kind == registry.DWORD {
			err = key.SetDWordValue(name, uint32(value.Number))
		} else if value.Kind == registry.QWORD {
			err = key.SetQWordValue(name, value.Number)
		} else if value.Kind == registry.EXPAND_SZ {
			err = key.SetExpandStringValue(name, value.Text)
		} else {
			err = key.SetStringValue(name, value.Text)
		}
		if err != nil && first == nil {
			first = err
		}
	}
	return first
}

func containsProxyBypass(current, wanted string) bool {
	for _, value := range strings.Split(current, ";") {
		if strings.EqualFold(strings.TrimSpace(value), wanted) {
			return true
		}
	}
	return false
}

func notifyWindowsProxyChange() {
	dll := syscall.NewLazyDLL("wininet.dll")
	proc := dll.NewProc("InternetSetOptionW")
	_, _, _ = proc.Call(0, 39, 0, 0) // INTERNET_OPTION_SETTINGS_CHANGED
	_, _, _ = proc.Call(0, 37, 0, 0) // INTERNET_OPTION_REFRESH
}
