// MedoFront Bridge
//
// A single-binary censorship-circumvention client: a local HTTP/HTTPS proxy
// that relays browser traffic through Google Apps Script and a Cloudflare
// Worker, with domain fronting built in. Nothing else has to be installed or
// running - the V2RayNG dependency of the earlier MedoVPN client is gone.
//
// Quick start:
//
//	medofront-bridge                 open the control panel and configure it
//	medofront-bridge -generate-cert   create the local CA and exit
//	medofront-bridge -v               log every fronted host (debugging only)
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

const appVersion = "2.2.10"

func main() {
	stateDir := defaultStateDir()
	listen := flag.String("listen", defaultBrowserProxy, "default browser proxy address (loopback only)")
	guiListen := flag.String("gui-listen", defaultGUIAddress, "control panel address (loopback only)")
	openGUI := flag.Bool("open-gui", true, "open the control panel in the system browser")
	settingsFile := flag.String("settings-file", filepath.Join(stateDir, "medofront-settings.json"), "settings and saved relay profiles (contains secrets; keep it private)")
	caDir := flag.String("ca-dir", filepath.Join(stateDir, "ca"), "directory for the local HTTPS interception CA")
	caCertPath := flag.String("ca-cert", "", "use this CA certificate instead of the generated one")
	caKeyPath := flag.String("ca-key", "", "matching private key for -ca-cert (defaults to the .key sibling)")
	generateCert := flag.Bool("generate-cert", false, "create the CA pair if it is missing, then exit")
	flag.BoolVar(&verboseFronting, "v", false, "log every fronted host (noisy; debugging only)")
	showVersion := flag.Bool("version", false, "print the version and exit")
	checkRoute := flag.String("check-route", "", "headless relay test of an HTTP(S) URL; never changes Windows proxy settings")
	singleIP := flag.Bool("single-ip", false, "force relay traffic to 216.239.38.120:443 with no direct DNS/DoH")
	refreshDNS := flag.Bool("refresh-dns", false, "refresh the global DNS database through Apps Script, then exit")
	dnsOutput := flag.String("dns-output", "", "output path for a headless DNS refresh")
	flag.Parse()

	if *showVersion {
		fmt.Printf("MedoFront Bridge %s\n", appVersion)
		return
	}

	logs := &logBuffer{maxLines: 800}
	log.SetFlags(log.Ldate | log.Ltime)
	// Write to both sinks independently: a GUI-subsystem Windows build has no
	// usable stderr, and io.MultiWriter would then drop every GUI log line.
	log.SetOutput(tolerantMultiWriter{os.Stderr, logs})

	ca := newCAManager(*caDir, *caCertPath, *caKeyPath)

	if *generateCert {
		exists, path := ca.Exists()
		if exists {
			log.Printf("a certificate already exists at %s; leaving it untouched", path)
			return
		}
		cert, err := ca.Generate("")
		if err != nil {
			log.Fatalf("could not generate the CA: %v", err)
		}
		log.Printf("generated %s (valid until %s)", ca.Status().Path, cert.NotAfter.Format(time.RFC3339))
		log.Printf("install it as a trusted root certificate before using HTTPS interception")
		return
	}

	scriptURL := strings.TrimSpace(os.Getenv("GAS_SCRIPT_URL"))
	key := strings.TrimSpace(os.Getenv("GAS_AUTH_KEY"))
	initial, profiles, activeProfileID, loadErr := loadSavedState(*settingsFile, settingsFromDefaults(*listen, scriptURL, key))
	if initial.GASURL == "" || initial.AuthKey == "" {
		log.Printf("Apps Script URL or AUTH_KEY is missing; configure the relay in the control panel")
	}
	if *singleIP {
		initial.NetworkMode = "single-ip"
		initial.BlackoutMode = true
		initial = initial.normalized()
	}
	if *checkRoute != "" {
		if !headlessRouteCheck(initial, *checkRoute) {
			os.Exit(1)
		}
		return
	}
	if *refreshDNS {
		if *dnsOutput == "" {
			log.Fatal("-refresh-dns requires -dns-output")
		}
		if !headlessDNSRefresh(initial, *dnsOutput) {
			os.Exit(1)
		}
		return
	}

	guiHost, _, splitErr := net.SplitHostPort(*guiListen)
	if splitErr != nil || !isLoopback(guiHost) {
		log.Fatal("the control panel must bind to a loopback address such as 127.0.0.1:5560")
	}
	guiListener, err := net.Listen("tcp", *guiListen)
	if err != nil {
		log.Fatalf("start the control panel at %s: %v", *guiListen, err)
	}
	probeToken, err := randomToken()
	if err != nil {
		_ = guiListener.Close()
		log.Fatalf("create the browser probe token: %v", err)
	}

	controller := newController(ca)
	controller.dns = newDNSStore(*settingsFile + ".dns.json")
	controller.usage = newUsageLedger(*settingsFile + ".usage.json")
	ui := &clientUI{
		defaults:        initial,
		profiles:        profiles,
		activeProfileID: activeProfileID,
		controller:      controller,
		systemProxy:     newSystemProxyManager(*settingsFile + ".windows-proxy-backup.json"),
		ca:              ca,
		logs:            logs,
		guiAddress:      guiListener.Addr().String(),
		probeToken:      probeToken,
		settingsFile:    *settingsFile,
		quit:            make(chan struct{}, 1),
		settingsLocked:  loadErr,
		dns:             controller.dns,
		usage:           controller.usage,
		relayHistory:    loadRelayHistory(*settingsFile),
	}
	controller.onUnexpectedStop = ui.handleUnexpectedStop
	// Build an engine up front so "Test fronting" works before Start.
	controller.engine = newFrontEngine(initial.frontSettings())
	controller.engine.dnsStore = ui.dns
	serviceCtx, serviceCancel := context.WithCancel(context.Background())
	defer serviceCancel()
	ui.serviceCtx, ui.serviceCancel = serviceCtx, serviceCancel
	ui.network = newNetworkMonitor(ui)
	ui.dns.lookupRemote = ui.resolveThroughRelay
	ui.dns.lookupWireRemote = ui.exchangeDNSThroughRelay
	if err := ui.dns.startPreferredServer(serviceCtx, initial.DNSListen); err != nil {
		log.Printf("[dns] mini DNS listener: %v", err)
	} else if address, _ := ui.dns.listenerStatus(); address != initial.DNSListen {
		log.Printf("[dns] configured address %s is unavailable; mini DNS uses %s (UDP/TCP)", initial.DNSListen, address)
	}
	ui.network.start(serviceCtx)

	guiServer := &http.Server{Addr: guiListener.Addr().String(), Handler: ui, ReadHeaderTimeout: 10 * time.Second}
	go func() {
		if err := guiServer.Serve(guiListener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Printf("control panel stopped: %v", err)
		}
	}()

	guiURL := "http://" + guiListener.Addr().String() + "/"
	log.Printf("MedoFront Bridge %s - control panel at %s", appVersion, guiURL)
	if exists, _ := ca.Exists(); !exists {
		log.Printf("no certificate yet: generate or upload one in the control panel (or run with -generate-cert)")
	}
	log.Printf("browser proxy will listen at %s once you press Start", initial.browserAddress())
	if *openGUI {
		openSystemBrowser(guiURL)
	} else {
		log.Printf("open the control panel manually at %s", guiURL)
	}

	// SIGTERM matters too: it is how `kill` and service managers ask to stop.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	select {
	case <-ctx.Done():
	case <-ui.quit:
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	ui.beginShutdown()
	ui.controlMu.Lock()
	controller.stop(shutdownCtx)
	_ = ui.dns.stopRefresh(shutdownCtx)
	ui.controlMu.Unlock()
	ui.usage.flush()
	_ = ui.dns.save()
	if err := ui.disableSystemProxy(); err != nil {
		log.Printf("restore Windows proxy settings during shutdown: %v", err)
	}
	_ = guiServer.Shutdown(shutdownCtx)
	log.Printf("MedoFront Bridge stopped")
}
