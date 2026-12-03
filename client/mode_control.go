package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"
)

type systemProxyControl interface {
	Status() (bool, string)
	Enable(string) error
	Disable() error
}

func (ui *clientUI) serviceContext() context.Context {
	if ui.serviceCtx != nil {
		return ui.serviceCtx
	}
	return context.Background()
}

// Close admission before canceling services. Callers already in progress are
// canceled too, and cannot create a replacement relay generation on Quit.
func (ui *clientUI) beginShutdown() {
	ui.closing.Store(true)
	ui.cancelRelayTraffic()
	if ui.serviceCancel != nil {
		ui.serviceCancel()
	}
	if ui.network != nil {
		ui.network.invalidate()
	}
	radar.Stop()
}

func (ui *clientUI) handleUnexpectedStop() {
	ui.controlMu.Lock()
	defer ui.controlMu.Unlock()
	if !ui.running() {
		if err := ui.disableSystemProxy(); err != nil {
			log.Printf("[system-proxy] restore after listener failure: %v", err)
		}
	}
}

func (ui *clientUI) proxyStatus() (bool, string) {
	if ui.systemProxy == nil {
		return false, "System proxy control is unavailable."
	}
	return ui.systemProxy.Status()
}

func (ui *clientUI) disableSystemProxy() error {
	if ui.systemProxy == nil {
		return nil
	}
	return ui.systemProxy.Disable()
}

// Every relay operation joins this cancellable generation, including controls
// started while the browser listener was stopped. Suspending new calls also
// cancels the calls that were already using Apps Script before a mode switch.
func (ui *clientUI) relayScope(parent context.Context) (context.Context, func(), error) {
	ui.relayMu.Lock()
	defer ui.relayMu.Unlock()
	if ui.closing.Load() {
		return nil, nil, errors.New("MedoFront is closing")
	}
	if ui.standaloneActive() {
		return nil, nil, errors.New("relay VPN is stopped while Domain fronting is active")
	}
	if ui.relayContext == nil || ui.relayContext.Err() != nil {
		ui.relayContext, ui.relayCancel = context.WithCancel(context.Background())
	}
	ctx, cancel := context.WithCancel(parent)
	stop := context.AfterFunc(ui.relayContext, cancel)
	return ctx, func() { stop(); cancel() }, nil
}

func (ui *clientUI) cancelRelayTraffic() {
	ui.relayMu.Lock()
	defer ui.relayMu.Unlock()
	if ui.relayCancel != nil {
		ui.relayCancel()
	}
}

func (ui *clientUI) standaloneActive() bool {
	if ui.relaySuspended.Load() {
		return true
	}
	if ui.controller == nil {
		return false
	}
	app := ui.controller.runningApp()
	return app != nil && app.standalone
}

func (c *proxyController) activeSettings() (relaySettings, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.runSettings, c.state == "running"
}
func (c *proxyController) checkVPN() error {
	check := c.vpnCheck
	if check == nil {
		check = activeVPNConflicts
	}
	if conflicts := check(); len(conflicts) > 0 {
		return &startError{"settings", fmt.Errorf("another VPN is running (%s); close the other VPN and try again", strings.Join(conflicts, ", "))}
	}
	return nil
}
func (c *proxyController) adoptAutomaticDetection(settings relaySettings) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.runSettings.NetworkMode, c.runSettings.BlackoutMode = "auto", false
	c.routeMode, c.routeLocked, c.routeIPs = "auto", true, append([]string(nil), settings.GoogleEdgeIPs...)
	if c.app != nil && c.app.standalone {
		return
	}
	if c.engine != nil {
		c.engine.setNetworkRoute(true, c.runSettings.relayEdgeCandidates(settings.GoogleEdgeIPs))
	}
	if c.pool != nil {
		c.pool.CloseIdleConnections()
	}
}

// A manual Radar pin is an explicit route change, unlike a scan's fallbacks.
// Update the running relay's preference as well as its immediate candidates,
// so the previous custom anchor cannot be reinserted ahead of the new pin.
func (c *proxyController) pinRelayRoute(settings relaySettings, locked bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	ips := append([]string(nil), settings.GoogleEdgeIPs...)
	c.routeMode, c.routeLocked, c.routeIPs = settings.NetworkMode, locked, ips
	if c.app == nil || c.app.standalone {
		return
	}
	c.runSettings.FrontID, c.runSettings.FrontSNI, c.runSettings.FrontDialHost = settings.FrontID, settings.FrontSNI, settings.FrontDialHost
	c.runSettings.GoogleEdgeIPs = append([]string(nil), ips...)
	c.engine.setNetworkRoute(locked, ips)
	c.frontProfile = relayFrontLabel(settings)
	if c.pool != nil {
		c.pool.CloseIdleConnections()
	}
}

func standaloneSettings(s relaySettings) relaySettings {
	if s.NetworkMode != "auto" && s.FrontSNI == "www.google.com" && s.FrontDialHost == defaultBlackoutIP {
		s.FrontID, s.FrontSNI, s.FrontDialHost = "auto", "", ""
	}
	s.NetworkMode, s.BlackoutMode, s.Standalone = "auto", false, true
	return s.normalized()
}

// Called under controlMu: validate before stopping the active mode, retain its
// actual configuration, and restore it if starting the replacement fails.
func (ui *clientUI) switchListener(ctx context.Context, settings relaySettings) (string, string, error) {
	if err := ctx.Err(); err != nil {
		return "", "", err
	}
	settings = settings.normalized()
	if err := settings.validate(); err != nil {
		return "", "", err
	}
	if err := ui.controller.checkVPN(); err != nil {
		return "", "", err
	}
	previous, running := ui.controller.activeSettings()
	if running && previous.Standalone == settings.Standalone {
		return "", "", errors.New("this browsing mode is already running; stop it before changing its settings")
	}
	if running {
		if _, _, _, err := ui.controller.ca.loadContext(ctx, false); err != nil {
			return "", "", fmt.Errorf("prepare the certificate before switching modes: %w", err)
		}
	}
	wasSuspended := ui.relaySuspended.Swap(settings.Standalone)
	if settings.Standalone {
		ui.cancelRelayTraffic()
	}
	committed := false
	defer func() {
		if !committed {
			ui.relaySuspended.Store(wasSuspended)
		}
	}()
	if settings.Standalone && ui.dns != nil {
		if err := ui.dns.stopRefresh(ctx); err != nil {
			return "", "", fmt.Errorf("cancel the relay DNS refresh before switching modes: %w", err)
		}
	}
	proxyWasEnabled := false
	if err := ctx.Err(); err != nil {
		return "", "", err
	}
	if ui.systemProxy != nil {
		proxyWasEnabled, _ = ui.systemProxy.Status()
		if err := ui.systemProxy.Disable(); err != nil {
			return "", "", fmt.Errorf("restore Windows proxy before switching modes: %w", err)
		}
	}
	if running {
		ui.controller.stop(ctx)
	}
	address, cert, err := ui.controller.startWithContext(ctx, settings, ui.guiAddress, ui.probeToken, ui)
	if err != nil {
		if running {
			restoreCtx, cancelRestore := context.WithTimeout(context.Background(), 12*time.Second)
			oldAddress, _, restoreErr := ui.controller.startWithContext(restoreCtx, previous, ui.guiAddress, ui.probeToken, ui)
			cancelRestore()
			if restoreErr != nil {
				return "", "", fmt.Errorf("new mode failed: %v; previous mode could not be restored: %w", err, restoreErr)
			}
			if proxyWasEnabled && ui.systemProxy != nil {
				if proxyErr := ui.systemProxy.Enable(oldAddress); proxyErr != nil {
					return "", "", fmt.Errorf("new mode failed: %v; previous listener restored but Windows proxy needs attention: %w", err, proxyErr)
				}
			}
			return "", "", fmt.Errorf("new mode failed; the previous browsing mode was restored: %w", err)
		}
		return "", "", err
	}
	committed = true
	return address, cert, nil
}
