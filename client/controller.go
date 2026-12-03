// MedoFront Bridge - lifecycle controller.
//
// Owns the start/stop state machine, the CA manager, the fronting engine and
// everything the GUI polls. There is no external proxy process: starting the
// app starts the browser listener, the CA and the embedded fronting transport.
package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

type startError struct {
	component string // "settings", "fronting", "gas", "ca" or "listen"
	err       error
}

func (e *startError) Error() string { return e.err.Error() }
func (e *startError) Unwrap() error { return e.err }

type proxyController struct {
	mu               sync.Mutex
	state            string // "", "starting", "running", "stopping"
	gen              uint64
	startCancel      context.CancelFunc
	startDone        chan struct{}
	stopDone         chan struct{}
	server           *http.Server
	listener         net.Listener
	app              *proxyApp
	engine           *frontEngine
	pool             *frontTransport
	ca               *caManager
	dns              *dnsStore
	usage            *usageLedger
	routeMode        string
	routeLocked      bool
	routeIPs         []string
	runSettings      relaySettings
	vpnCheck         func() []string
	onUnexpectedStop func()

	// Fronting status shown in the GUI.
	frontKnown   bool
	frontWorking bool
	frontMessage string
	frontProfile string
	frontLatency float64

	// Relay (Apps Script) status.
	gasKnown     bool
	gasConnected bool
	gasMessage   string

	metrics   *relayMetrics
	test      gasTestResult
	testKnown bool
	testAt    time.Time
	runHash   string
}

type controllerSnapshot struct {
	Destination        destinationResponse `json:"destination"`
	State              string              `json:"state"`
	Running            bool                `json:"running"`
	Mode               string              `json:"mode"`
	Standalone         bool                `json:"standalone"`
	BrowserAddress     string              `json:"browserAddress"`
	BrowserConnected   bool                `json:"browserConnected"`
	BrowserLastSeen    int64               `json:"browserLastSeen"`
	FrontKnown         bool                `json:"frontKnown"`
	FrontWorking       bool                `json:"frontWorking"`
	FrontMessage       string              `json:"frontMessage"`
	FrontProfile       string              `json:"frontProfile"`
	FrontLatencyMS     float64             `json:"frontLatencyMs"`
	FrontHandshakes    uint64              `json:"frontHandshakes"`
	FrontDNSQueries    uint64              `json:"frontDNSQueries"`
	FrontDNSFailures   uint64              `json:"frontDNSFailures"`
	FrontDoHDown       bool                `json:"frontDoHDown"`
	FrontDNSCache      int                 `json:"frontDNSCache"`
	ActiveEdgeIP       string              `json:"activeEdgeIP"`
	BlackoutMode       bool                `json:"blackoutMode"`
	GoogleEdgeIPs      []string            `json:"googleEdgeIPs"`
	SystemProxyEnabled bool                `json:"systemProxyEnabled"`
	SystemProxyMessage string              `json:"systemProxyMessage"`
	GASKnown           bool                `json:"gasKnown"`
	GASConnected       bool                `json:"gasConnected"`
	GASMessage         string              `json:"gasMessage"`
	SentRequests       uint64              `json:"sentRequests"`
	SentBytes          uint64              `json:"sentBytes"`
	ReceivedResponses  uint64              `json:"receivedResponses"`
	ReceivedBytes      uint64              `json:"receivedBytes"`
	FrontedRequests    uint64              `json:"frontedRequests"`
	DirectRequests     uint64              `json:"directRequests"`
	BlockedRequests    uint64              `json:"blockedRequests"`
	MetricKnown        bool                `json:"metricKnown"`
	MetricConnected    bool                `json:"metricConnected"`
	ConnectionQuality  string              `json:"connectionQuality"`
	LatencyMS          float64             `json:"latencyMs"`
	FullLatencyMS      float64             `json:"fullLatencyMs"`
	LatencyReady       bool                `json:"latencyReady"`
	JitterMS           float64             `json:"jitterMs"`
	JitterReady        bool                `json:"jitterReady"`
	MetricSuccessRate  float64             `json:"metricSuccessRate"`
	MetricSampleCount  int                 `json:"metricSampleCount"`
	MetricFailureCount int                 `json:"metricFailureCount"`
	MetricError        string              `json:"metricError"`
	MetricUpdatedAt    string              `json:"metricUpdatedAt"`
	RelayRetries       uint64              `json:"relayRetries"`
	QueueMS            uint64              `json:"queueMs"`
	CertRejects        uint64              `json:"certRejects"`
	TestKnown          bool                `json:"testKnown"`
	TestOK             bool                `json:"testOk"`
	TestMessage        string              `json:"testMessage"`
	TestFrontChecked   bool                `json:"testFrontChecked"`
	TestFrontWorking   bool                `json:"testFrontWorking"`
	TestRelayChecked   bool                `json:"testRelayChecked"`
	TestRelayWorking   bool                `json:"testRelayWorking"`
	CA                 caStatus            `json:"ca"`
}

func newController(ca *caManager) *proxyController {
	return &proxyController{
		state:      "stopped",
		ca:         ca,
		metrics:    &relayMetrics{},
		gasMessage: "Not checked yet.",
	}
}

// Build privately: a failed/canceled start or a diagnostic must not replace
// the engine associated with the last successfully published listener.
func (c *proxyController) buildEngine(settings relaySettings) *frontEngine {
	cfg := settings.frontSettings()
	if settings.Standalone {
		cfg.BlackoutMode = false
		cfg.GoogleEdgeIPs = nil
	}
	engine := newFrontEngine(cfg)
	engine.dnsStore = c.dns
	engine.verbose = verboseFronting
	c.mu.Lock()
	if !settings.Standalone && c.routeMode == settings.NetworkMode && len(c.routeIPs) > 0 {
		engine.setNetworkRoute(c.routeLocked, settings.relayEdgeCandidates(c.routeIPs))
	}
	c.mu.Unlock()
	return engine
}

func (c *proxyController) setDetectedRoute(mode string, locked bool, ips []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.routeMode, c.routeLocked, c.routeIPs = mode, locked, append([]string(nil), ips...)
	if c.app != nil && c.app.standalone {
		return
	}
	if c.engine != nil {
		c.engine.setNetworkRoute(locked, c.runSettings.relayEdgeCandidates(ips))
	}
	if c.pool != nil {
		c.pool.CloseIdleConnections()
	}
}

func (c *proxyController) engineSnapshot() *frontEngine {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.engine
}

func (c *proxyController) start(settings relaySettings, guiAddress, probeToken string, dashboardHandler http.Handler) (string, string, error) {
	return c.startWithContext(context.Background(), settings, guiAddress, probeToken, dashboardHandler)
}

func (c *proxyController) startWithContext(parent context.Context, settings relaySettings, guiAddress, probeToken string, dashboardHandler http.Handler) (string, string, error) {
	if err := parent.Err(); err != nil {
		return "", "", err
	}
	settings = settings.normalized()
	if err := settings.validateNetwork(); err != nil {
		return "", "", &startError{"settings", err}
	}
	if err := settings.validateFronting(); err != nil {
		return "", "", &startError{"fronting", err}
	}
	if !settings.Standalone {
		if err := settings.validateGASURL(); err != nil {
			return "", "", &startError{"gas", err}
		}
		if strings.TrimSpace(settings.AuthKey) == "" {
			return "", "", &startError{"gas", errors.New("the Apps Script AUTH_KEY is required")}
		}
	}
	if err := c.checkVPN(); err != nil {
		return "", "", err
	}

	c.mu.Lock()
	if c.state != "" && c.state != "stopped" {
		state := c.state
		c.mu.Unlock()
		return "", "", fmt.Errorf("MedoFront is already %s", state)
	}
	c.state = "starting"
	c.gen++
	myGen := c.gen
	startCtx, cancel := context.WithCancel(parent)
	startDone := make(chan struct{})
	c.startCancel, c.startDone = cancel, startDone
	c.mu.Unlock()

	published := false
	defer func() {
		cancel()
		if !published {
			c.mu.Lock()
			if c.gen == myGen && c.state == "starting" {
				c.state = "stopped"
			}
			c.mu.Unlock()
		}
		close(startDone)
	}()
	cancellationError := func() error {
		if err := startCtx.Err(); err != nil {
			return err
		}
		return errors.New("start cancelled")
	}

	// 1. CA. Generate only when nothing exists, so a certificate the browser
	//    already trusts is never silently replaced.
	caCert, caKey, caPath, caErr := c.ca.loadContext(startCtx, true)
	if startCtx.Err() != nil {
		return "", "", cancellationError()
	}
	if caErr != nil {
		return "", "", &startError{"ca", fmt.Errorf("prepare the HTTPS interception CA: %w", caErr)}
	}

	// 2. Embedded fronting engine and relay client. No port probe any more:
	//    there is no upstream process that could be "not running".
	engine := c.buildEngine(settings)
	frontID := settings.relayFrontID()
	if settings.Standalone {
		frontID = ""
	}
	pool := newFrontTransport(engine, frontID)
	if settings.Standalone {
		pool.maxBodyBytes = maxRequestBody
	}
	client := &http.Client{
		Transport: meteredTransport{base: pool, ledger: c.usage}, Timeout: 0,
		CheckRedirect: relayRedirectPolicy(settings.BlackoutMode),
	}
	if settings.Standalone {
		client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	}

	listener, err := net.Listen("tcp", settings.browserAddress())
	if err != nil {
		pool.CloseIdleConnections()
		return "", "", &startError{"listen", fmt.Errorf("the local proxy address %s is unavailable; another proxy may be using it. Close that proxy or choose another port: %w", settings.browserAddress(), err)}
	}
	if startCtx.Err() != nil {
		_ = listener.Close()
		pool.CloseIdleConnections()
		return "", "", cancellationError()
	}
	_, guiPortText, err := net.SplitHostPort(guiAddress)
	if err != nil {
		_ = listener.Close()
		pool.CloseIdleConnections()
		return "", "", fmt.Errorf("read the GUI address: %w", err)
	}
	guiPort, err := strconv.Atoi(guiPortText)
	if err != nil {
		_ = listener.Close()
		pool.CloseIdleConnections()
		return "", "", fmt.Errorf("read the GUI port: %w", err)
	}
	baseCtx, cancelAll := context.WithCancel(context.Background())
	app := &proxyApp{
		scriptURL:         settings.GASURL,
		key:               settings.AuthKey,
		caCert:            caCert,
		caKey:             caKey,
		http:              client,
		engine:            engine,
		dashboardPort:     guiPort,
		dashboardHandler:  dashboardHandler,
		browserProbeToken: probeToken,
		baseCtx:           baseCtx,
		cancelAll:         cancelAll,
		relaySlots:        make(chan struct{}, maxParallelRelays),
		uploadSlots:       make(chan struct{}, maxParallelUploads),
		memBudget:         newByteBudget(responseMemoryBudget),
		rejectLogged:      map[string]time.Time{},
		standalone:        settings.Standalone,
		usage:             c.usage,
	}
	server := &http.Server{
		Addr: listener.Addr().String(), Handler: app,
		ReadHeaderTimeout: 15 * time.Second, IdleTimeout: 90 * time.Second,
	}

	c.mu.Lock()
	if c.gen != myGen || startCtx.Err() != nil {
		c.mu.Unlock()
		_ = listener.Close()
		pool.CloseIdleConnections()
		cancelAll()
		return "", "", cancellationError()
	}
	// Detection may have completed while the certificate/listener was being
	// prepared. Apply the latest route before publishing this generation.
	if !settings.Standalone && c.routeMode == settings.NetworkMode && len(c.routeIPs) > 0 {
		engine.setNetworkRoute(c.routeLocked, settings.relayEdgeCandidates(c.routeIPs))
	}
	c.engine = engine
	c.state = "running"
	published = true
	if c.metrics == nil {
		c.metrics = &relayMetrics{}
	}
	c.metrics.reset()
	app.metrics = c.metrics
	app.onResult = func(connected bool, message string) {
		c.recordRelayFrom(app, connected, message)
	}
	c.server, c.listener, c.app = server, listener, app
	c.runSettings = settings
	c.pool = pool
	c.frontKnown = false
	c.frontWorking = false
	c.frontMessage = startingFrontMessage(settings)
	c.frontProfile = frontLabel(settings)
	if !settings.Standalone {
		c.frontProfile = relayFrontLabel(settings)
	}
	c.frontLatency = 0
	c.gasKnown = false
	c.gasConnected = false
	c.gasMessage = "Waiting for the first relayed request."
	if settings.Standalone {
		c.gasKnown = true
		c.gasMessage = "Relay VPN stopped. Only Domain fronting is running."
	}
	c.runHash = settingsHash(settings, frontFingerprint(settings))
	address := listener.Addr().String()
	c.mu.Unlock()

	go func() {
		serveErr := server.Serve(listener)
		pool.CloseIdleConnections()
		if serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
			message := fmt.Sprintf("the browser proxy stopped unexpectedly: %v", serveErr)
			app.shutdownNow()
			c.mu.Lock()
			var stopped func()
			unexpected := c.server == server && c.state == "running" && c.gen == myGen
			if unexpected {
				c.server, c.listener, c.app, c.pool = nil, nil, nil, nil
				c.state = "stopped"
				c.runHash = ""
				c.gasKnown, c.gasConnected, c.gasMessage = true, false, message
				c.metrics.recordFailure(message)
				stopped = c.onUnexpectedStop
			}
			c.mu.Unlock()
			if unexpected {
				log.Print(message)
			}
			if stopped != nil {
				stopped()
			}
		}
	}()

	log.Printf("browser proxy listening at %s", address)
	log.Printf("fronting: %s (no external VPN client involved)", c.snapshot().FrontProfile)
	if settings.Standalone {
		log.Printf("Relay VPN stopped; Domain fronting is the only active browsing mode")
	} else {
		log.Printf("Apps Script relay: %s", settings.GASURL)
	}
	log.Printf("HTTPS interception CA: %s", caPath)
	return address, caPath, nil
}

// relayFrontID is the anchor pinned for the Apps Script hop. script.google.com
// is served by Google's edge, so the Google profile is the safe default.
func (c *proxyController) closeIdlePool() {
	c.mu.Lock()
	p := c.pool
	c.mu.Unlock()
	if p != nil {
		p.CloseIdleConnections()
	}
}
func (c *proxyController) runningApp() *proxyApp { c.mu.Lock(); defer c.mu.Unlock(); return c.app }
func (c *proxyController) browserAddress() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.listener != nil {
		return c.listener.Addr().String()
	}
	return ""
}

func (s relaySettings) customGoogleAnchor() bool {
	sni := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(s.FrontSNI), "."))
	return sni == "www.google.com" || sni == "google.com"
}

func (s relaySettings) relayFrontID() string {
	if s.customGoogleAnchor() {
		return "custom"
	}
	// A standalone CDN selection must never change the Apps Script hop.
	return "google"
}

func relayFrontLabel(s relaySettings) string {
	if s.relayFrontID() == "custom" {
		return "custom anchor " + s.FrontSNI
	}
	return "Google (www.google.com)"
}

func frontLabel(s relaySettings) string {
	if s.FrontSNI != "" {
		return "custom anchor " + s.FrontSNI
	}
	for _, f := range builtInFronts() {
		if f.ID == s.FrontID {
			return f.Name
		}
	}
	return "automatic per host"
}

func startingFrontMessage(s relaySettings) string {
	label := frontLabel(s)
	if !s.Standalone {
		label = relayFrontLabel(s)
	}
	return "Fronting is armed with " + label + ". The first request decides whether the edge accepts it."
}

func frontFingerprint(s relaySettings) string {
	return s.FrontID + "|" + s.FrontSNI + "|" + s.FrontDialHost
}

func (c *proxyController) recordFront(working bool, profile, message string, latency time.Duration) {
	c.mu.Lock()
	c.frontKnown = true
	c.frontWorking = working
	c.frontProfile = profile
	c.frontMessage = message
	c.frontLatency = float64(latency) / float64(time.Millisecond)
	c.mu.Unlock()
}

func (c *proxyController) recordRelay(connected bool, message string) {
	c.mu.Lock()
	c.gasKnown, c.gasConnected, c.gasMessage = true, connected, message
	c.mu.Unlock()
}

func (c *proxyController) recordRelayFrom(app *proxyApp, connected bool, message string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.app != app {
		return
	}
	if app.standalone {
		c.frontKnown, c.frontWorking, c.frontMessage = true, connected, message
		c.gasKnown, c.gasConnected, c.gasMessage = true, false, "Relay VPN stopped. Only Domain fronting is running."
		return
	}
	c.gasKnown, c.gasConnected, c.gasMessage = true, connected, message
	if connected {
		c.frontKnown, c.frontWorking = true, true
		if c.frontMessage == "" || strings.HasPrefix(c.frontMessage, "Fronting is armed") {
			c.frontMessage = "A fronted relay request reached the Apps Script edge."
		}
	}
}

func (c *proxyController) recordTest(res gasTestResult) {
	c.mu.Lock()
	c.testKnown, c.test, c.testAt = true, res, time.Now()
	c.mu.Unlock()
}

func (c *proxyController) probeGeneration() uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.gen
}

func (c *proxyController) recordProbeResult(generation uint64, res gasTestResult) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if generation != c.gen {
		return
	}
	c.testKnown, c.test, c.testAt = true, res, time.Now()
	if c.state == "running" && c.app != nil && res.standaloneProbe != c.app.standalone {
		return
	}
	if res.FrontChecked {
		c.frontKnown, c.frontWorking, c.frontMessage = true, res.FrontWorking, res.Message
		c.frontProfile, c.frontLatency = res.FrontProfile, res.LatencyMS
	}
	if res.RelayChecked && (c.app == nil || !c.app.standalone) {
		c.gasKnown, c.gasConnected, c.gasMessage = true, res.RelayWorking, res.Message
	}
}

func (c *proxyController) stop(ctx context.Context) {
	c.mu.Lock()
	state := c.state
	if state == "stopping" {
		done := c.stopDone
		c.mu.Unlock()
		select {
		case <-done:
		case <-ctx.Done():
		}
		return
	}
	var startDone chan struct{}
	if state == "starting" {
		if c.startCancel != nil {
			c.startCancel()
		}
		startDone = c.startDone
	}
	server, listener, app, pool := c.server, c.listener, c.app, c.pool
	c.gen++
	c.app = nil
	// Reserve the transition even when already stopped, so a concurrent Start
	// cannot publish a listener that the end of this Stop would erase.
	c.state = "stopping"
	stopDone := make(chan struct{})
	c.stopDone = stopDone
	metrics := c.metrics
	c.mu.Unlock()
	if startDone != nil {
		select {
		case <-startDone:
		case <-ctx.Done():
		}
	}
	if app != nil {
		app.shutdownNow()
	}
	if pool != nil {
		pool.CloseIdleConnections()
	}
	// Shutdown can run before Serve registers this listener. In that case
	// net/http cannot close it, and Serve exits early with ErrServerClosed.
	// Always close our owned listener as well to release the local port.
	if listener != nil {
		_ = listener.Close()
	}
	if metrics != nil {
		metrics.reset()
	}
	if server != nil {
		if err := server.Shutdown(ctx); err != nil {
			if !errors.Is(err, net.ErrClosed) && !errors.Is(err, http.ErrServerClosed) {
				log.Printf("stop the browser proxy: %v", err)
			}
			_ = server.Close()
		}
	}
	c.mu.Lock()
	c.server, c.listener, c.app, c.pool = nil, nil, nil, nil
	c.state = "stopped"
	c.runHash = ""
	c.gasKnown, c.gasConnected = true, false
	c.gasMessage = "MedoFront is stopped."
	c.mu.Unlock()
	if stopDone != nil {
		close(stopDone)
		c.mu.Lock()
		if c.stopDone == stopDone {
			c.stopDone = nil
		}
		c.mu.Unlock()
	}
	if server != nil {
		log.Printf("browser proxy stopped")
	}
}

func (c *proxyController) snapshot() controllerSnapshot {
	c.mu.Lock()
	defer c.mu.Unlock()
	state := c.state
	if state == "" {
		state = "stopped"
	}
	running := state == "running"
	snapshot := controllerSnapshot{
		State: state, Running: running,
		Mode:       "stopped",
		FrontKnown: c.frontKnown, FrontWorking: c.frontWorking,
		FrontMessage: c.frontMessage, FrontProfile: c.frontProfile, FrontLatencyMS: c.frontLatency,
		GASKnown: c.gasKnown, GASConnected: c.gasConnected, GASMessage: c.gasMessage,
		TestKnown: c.testKnown, TestOK: c.test.OK, TestMessage: c.test.Message,
		TestFrontChecked: c.test.FrontChecked, TestFrontWorking: c.test.FrontWorking,
		TestRelayChecked: c.test.RelayChecked, TestRelayWorking: c.test.RelayWorking,
	}
	if c.engine != nil {
		stats := c.engine.stats()
		snapshot.FrontHandshakes = stats.Handshakes
		snapshot.FrontDNSQueries = stats.DNSQueries
		snapshot.FrontDNSFailures = stats.DNSFailures
		snapshot.FrontDoHDown = stats.DoHDown
		snapshot.FrontDNSCache = stats.DNSCache
		snapshot.ActiveEdgeIP = stats.ActiveEdgeIP
		snapshot.BlackoutMode = stats.BlackoutMode
		snapshot.GoogleEdgeIPs = stats.GoogleEdgeIPs
	}
	metricSnapshot := c.metrics.snapshot()
	snapshot.MetricKnown = metricSnapshot.Known
	snapshot.MetricConnected = metricSnapshot.Connected
	snapshot.ConnectionQuality = metricSnapshot.Quality
	snapshot.LatencyMS = metricSnapshot.LatencyMS
	snapshot.FullLatencyMS = metricSnapshot.FullLatencyMS
	snapshot.LatencyReady = metricSnapshot.LatencyReady
	snapshot.JitterMS = metricSnapshot.JitterMS
	snapshot.JitterReady = metricSnapshot.JitterReady
	snapshot.MetricSuccessRate = metricSnapshot.SuccessRate
	snapshot.MetricSampleCount = metricSnapshot.SampleCount
	snapshot.MetricFailureCount = metricSnapshot.FailureCount
	snapshot.MetricError = metricSnapshot.ErrorMessage
	snapshot.MetricUpdatedAt = metricSnapshot.UpdatedAt
	if !running {
		snapshot.ConnectionQuality = "DISCONNECTED"
		snapshot.MetricConnected = false
	}
	if c.listener != nil {
		snapshot.BrowserAddress = c.listener.Addr().String()
	}
	if c.app != nil {
		snapshot.Destination = c.app.destinationStatus()
		snapshot.Standalone = c.app.standalone
		snapshot.Mode = "relay"
		if c.app.standalone {
			snapshot.Mode = "fronting"
		}
		snapshot.BrowserLastSeen = c.app.lastBrowserSeen.Load()
		if snapshot.BrowserLastSeen > 0 && time.Since(time.UnixMilli(snapshot.BrowserLastSeen)) < 8*time.Second {
			snapshot.BrowserConnected = true
		}
		snapshot.SentRequests = c.app.sentRequests.Load()
		snapshot.SentBytes = c.app.sentBytes.Load()
		snapshot.ReceivedResponses = c.app.receivedResponses.Load()
		snapshot.ReceivedBytes = c.app.receivedBytes.Load()
		snapshot.FrontedRequests = c.app.frontedRequests.Load()
		snapshot.DirectRequests = c.app.directRequests.Load()
		snapshot.BlockedRequests = c.app.blockedRequests.Load()
		snapshot.RelayRetries = c.app.retries.Load()
		snapshot.QueueMS = c.app.queueWaitMS.Load()
		snapshot.CertRejects = c.app.certRejects.Load()
	}
	return snapshot
}
