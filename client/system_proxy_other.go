//go:build !windows

package main

import "errors"

type systemProxyManager struct{}

func newSystemProxyManager(string) *systemProxyManager { return &systemProxyManager{} }

func (*systemProxyManager) Status() (bool, string) {
	return false, "Automatic system-proxy control is supported on Windows only."
}

func (*systemProxyManager) Enable(string) error {
	return errors.New("automatic system-proxy control is supported on Windows only; configure your browser proxy manually")
}

func (*systemProxyManager) Disable() error { return nil }
