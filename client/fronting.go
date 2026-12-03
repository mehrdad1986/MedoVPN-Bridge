// MedoFront Bridge - domain fronting engine.
//
// This file replaces the external V2RayNG proxy the older clients depended on.
// It provides, in-process:
//
//   - fronted DNS-over-HTTPS resolution, so a poisoned local resolver cannot
//     steer the connection to a block page before fronting even starts;
//   - uTLS (Chrome-fingerprint) TLS dialing where the SNI is an innocuous
//     "anchor" domain while the HTTP Host header carries the real destination;
//   - an http.RoundTripper built on top of that, used both for the Apps Script
//     relay and for the "exit IP" probe.
package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	utls "github.com/refraction-networking/utls"
)

var errNoRecords = errors.New("no A records")

// ---------------------------------------------------------------------------
// Front profiles
// ---------------------------------------------------------------------------

// FrontProfile is one domain fronting profile: what SNI the ISP sees, where
// the TCP connection is actually made, and which certificate names are
// acceptable on the other side.
type FrontProfile struct {
	ID       string   `json:"id"`
	Name     string   `json:"name"`
	SNI      string   `json:"sni"`
	DialHost string   `json:"dialHost"`
	VerifyAs []string `json:"verifyAs"`
}

// Built-in profiles. They mirror the working set from the standalone
// Domain-Fronting client, so behaviour is familiar.
func builtInFronts() []FrontProfile {
	return []FrontProfile{
		{
			ID: "google", Name: "Google (www.google.com)",
			SNI:      "www.google.com",
			VerifyAs: []string{"www.google.com", "dns.google", "www.googlevideo.com", "www.youtube.com", "script.google.com", "googleapis.com", "gstatic.com", "googleusercontent.com"},
		},
		{
			ID: "fastly", Name: "Fastly / GitHub (github.githubassets.com)",
			SNI:      "github.githubassets.com",
			DialHost: "github.githubassets.com",
			VerifyAs: []string{"github.githubassets.com", "githubassets.com", "github.io", "githubusercontent.com", "fastly.com", "www.fastly.com", "reddit.com", "redd.it", "redditstatic.com", "python.org", "pypi.org"},
		},
		{
			ID: "meta", Name: "Meta (www.microsoft.com)",
			SNI:      "www.microsoft.com",
			VerifyAs: []string{"www.microsoft.com", "www.google.com", "www.facebook.com", "www.instagram.com", "www.whatsapp.com", "www.meta.com", "fbcdn.net", "cdninstagram.com"},
		},
		{
			ID: "cloudflare", Name: "Cloudflare (cloudflare.com)",
			SNI:      "cloudflare.com",
			VerifyAs: []string{"cloudflare.com", "cloudflare-dns.com", "one.one.one.one", "workers.dev"},
		},
	}
}

// dnsFront is used for the fronted DoH lookups themselves.
var dnsFront = FrontProfile{
	ID: "dns", Name: "DNS over HTTPS",
	SNI:      "www.microsoft.com",
	DialHost: "1.1.1.1",
	VerifyAs: []string{"cloudflare-dns.com", "one.one.one.one", "www.microsoft.com", "www.google.com", "dns.google"},
}

// autoFrontRules maps the host being visited to the front used for it. Order
// matters: the first matching suffix wins.
var autoFrontRules = []struct {
	Suffixes []string
	FrontID  string
}{
	{[]string{"google.com", "googleapis.com", "gstatic.com", "googleusercontent.com", "youtube.com", "ytimg.com", "ggpht.com", "googlevideo.com", "gvt1.com", "gvt2.com"}, "google"},
	{[]string{"github.com", "github.io", "githubusercontent.com", "githubassets.com", "reddit.com", "redd.it", "redditstatic.com", "python.org", "pypi.org", "fastly.com", "fastly.net"}, "fastly"},
	{[]string{"facebook.com", "instagram.com", "whatsapp.com", "fbcdn.net", "cdninstagram.com", "meta.com", "fb.com"}, "meta"},
}

// ---------------------------------------------------------------------------
// Engine
// ---------------------------------------------------------------------------

type frontEngine struct {
	mu            sync.RWMutex
	fronts        map[string]FrontProfile
	blackoutMode  bool
	googleEdgeIPs []string
	// forceFront pins every connection to one profile ("" = pick per host).
	forceFront string
	// localDNS is a comma separated list of suffixes that must use the system
	// resolver (.ir and LAN names by default).
	localDNS []string
	// blockedSuffixes are answered with a 403 instead of being proxied.
	blockedSuffixes []string

	dnsMu          sync.Mutex
	dnsCache       map[string]dnsCacheEntry
	dnsInflight    map[string]*dnsLookup
	dohDownTill    time.Time
	dohConsecFails int
	verbose        bool

	// dialOverride replaces the TCP hop. Tests set it; production never does.
	dialOverride func(ctx context.Context, front *FrontProfile) (net.Conn, error)
	dialObserver func(string)
	// rootCAs overrides the trust store for edge certificates. Nil means the
	// system roots, which is what production always uses.
	rootCAs *x509.CertPool

	// dialed/verified counters are surfaced in the GUI.
	handshakes    atomic.Uint64
	dnsQueries    atomic.Uint64
	dnsFailures   atomic.Uint64
	activeEdgeIP  atomic.Value
	activeMu      sync.Mutex
	activeEdges   map[string]int
	dnsStore      *dnsStore
	cacheOnlyDNS  bool
	standaloneDNS bool
	edgeIndex     atomic.Uint64
}

type dnsCacheEntry struct {
	ips     []net.IP
	expires time.Time
}

// frontSettings is the engine configuration derived from the saved settings.
type frontSettings struct {
	Fronts        []FrontProfile
	ForceFront    string
	LocalDNS      []string
	BlockAds      bool
	Verbose       bool
	BlackoutMode  bool
	GoogleEdgeIPs []string
	CacheOnlyDNS  bool
	StandaloneDNS bool
}

func newFrontEngine(cfg frontSettings) *frontEngine {
	edgeIPs := append([]string(nil), cfg.GoogleEdgeIPs...)
	if cfg.BlackoutMode {
		edgeIPs = normalizeEdgeIPs(edgeIPs, "")
	}
	eng := &frontEngine{
		fronts:        make(map[string]FrontProfile, len(cfg.Fronts)),
		forceFront:    cfg.ForceFront,
		localDNS:      cfg.LocalDNS,
		verbose:       cfg.Verbose,
		blackoutMode:  cfg.BlackoutMode,
		googleEdgeIPs: edgeIPs,
		dnsCache:      map[string]dnsCacheEntry{},
		cacheOnlyDNS:  cfg.CacheOnlyDNS,
		standaloneDNS: cfg.StandaloneDNS,
	}
	eng.activeEdgeIP.Store("")
	if len(eng.localDNS) == 0 {
		eng.localDNS = []string{"ir", "localhost", "local", "lan", "internal"}
	}
	if cfg.BlockAds {
		eng.blockedSuffixes = []string{"doubleclick.net", "googlesyndication.com", "googleadservices.com", "google-analytics.com", "googletagmanager.com", "googletagservices.com"}
	}
	for _, f := range cfg.Fronts {
		if f.ID == "" || f.SNI == "" {
			continue
		}
		eng.fronts[f.ID] = f
	}
	return eng
}

func (e *frontEngine) list() []FrontProfile {
	e.mu.RLock()
	defer e.mu.RUnlock()
	out := make([]FrontProfile, 0, len(e.fronts))
	// Keep the built-in order stable.
	for _, id := range []string{"google", "fastly", "meta", "cloudflare"} {
		if f, ok := e.fronts[id]; ok {
			out = append(out, f)
		}
	}
	for id, f := range e.fronts {
		switch id {
		case "google", "fastly", "meta", "cloudflare":
			continue
		}
		out = append(out, f)
	}
	return out
}

func (e *frontEngine) frontByID(id string) (FrontProfile, bool) {
	e.mu.RLock()
	defer e.mu.RUnlock()
	f, ok := e.fronts[id]
	return f, ok
}

// frontFor picks the profile for a destination host.
func (e *frontEngine) frontFor(host string) FrontProfile {
	e.mu.RLock()
	defer e.mu.RUnlock()
	force := e.forceFront
	fronts := e.fronts

	host = strings.ToLower(strings.TrimSuffix(host, "."))
	destinationFront := func(f FrontProfile) FrontProfile {
		// Search frontends serve YouTube HTML but not signed video streams.
		// Keep the selected SNI while dialing the actual Google video CDN.
		if e.standaloneDNS && (host == "googlevideo.com" || strings.HasSuffix(host, ".googlevideo.com")) &&
			(strings.EqualFold(f.SNI, "www.google.com") || strings.EqualFold(f.SNI, "google.com")) {
			f.DialHost = host
		}
		return f
	}
	if force != "" {
		if f, ok := fronts[force]; ok {
			return destinationFront(f)
		}
	}
	for _, rule := range autoFrontRules {
		for _, suffix := range rule.Suffixes {
			if host == suffix || strings.HasSuffix(host, "."+suffix) {
				if f, ok := fronts[rule.FrontID]; ok {
					return destinationFront(f)
				}
			}
		}
	}
	// Default anchor: Google. It is the profile the Apps Script relay itself
	// needs, so an unmatched host still gets a working (if unusual) path.
	if f, ok := fronts["google"]; ok {
		return destinationFront(f)
	}
	for _, f := range fronts {
		return destinationFront(f)
	}
	return FrontProfile{SNI: "www.google.com", VerifyAs: []string{"www.google.com"}}
}

// isBlocked / useLocalDNS apply the routing tables shown in the GUI.
func (e *frontEngine) isBlocked(host string) bool {
	e.mu.RLock()
	defer e.mu.RUnlock()
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	for _, suffix := range e.blockedSuffixes {
		if host == suffix || strings.HasSuffix(host, "."+suffix) {
			return true
		}
	}
	return false
}

func (e *frontEngine) useLocalDNS(host string) bool {
	e.mu.RLock()
	defer e.mu.RUnlock()
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	for _, suffix := range e.localDNS {
		suffix = strings.ToLower(strings.TrimSpace(suffix))
		if suffix == "" {
			continue
		}
		if host == suffix || strings.HasSuffix(host, "."+suffix) {
			return true
		}
	}
	return false
}

// ---------------------------------------------------------------------------
// DNS: fronted DoH with a cached, poison-resistant result
// ---------------------------------------------------------------------------

func buildDNSQuery(name string) ([]byte, error) {
	name = strings.TrimSuffix(name, ".")
	if len(name) == 0 || len(name) > 253 {
		return nil, fmt.Errorf("%w: DNS name must be between 1 and 253 bytes", errNoRecords)
	}
	var msg []byte
	queryID := make([]byte, 2)
	if _, err := rand.Read(queryID); err != nil {
		return nil, fmt.Errorf("could not draw a DNS query ID: %w", err)
	}
	msg = append(msg, queryID...)
	msg = append(msg, 0x01, 0x00) // standard query, recursion desired
	msg = append(msg, 0x00, 0x01) // QDCOUNT
	msg = append(msg, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00)
	for _, label := range strings.Split(name, ".") {
		if label == "" || len(label) > 63 {
			return nil, fmt.Errorf("%w: invalid DNS label in %q", errNoRecords, name)
		}
		msg = append(msg, byte(len(label)))
		msg = append(msg, label...)
	}
	msg = append(msg, 0x00)
	msg = append(msg, 0x00, 0x01) // QTYPE = A
	msg = append(msg, 0x00, 0x01) // QCLASS = IN
	return msg, nil
}

// dohQuery performs one fronted DNS-over-HTTPS lookup for an A record.
func (e *frontEngine) dohQuery(ctx context.Context, name string) ([]net.IP, error) {
	return e.queryDNSFront(ctx, name, dnsFront, "cloudflare-dns.com")
}

func (e *frontEngine) queryDNSFront(ctx context.Context, name string, front FrontProfile, dohHost string) ([]net.IP, error) {
	if e.isBlackout() {
		return nil, errors.New("DNS-over-HTTPS is disabled in blackout mode")
	}
	ctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	body, err := buildDNSQuery(name)
	if err != nil {
		return nil, err
	}
	conn, err := e.dialFront(ctx, &front, dohHost, front.SNI, "http/1.1")
	if err != nil {
		return nil, fmt.Errorf("doh dial: %w", err)
	}
	defer conn.Close()
	stopContext := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stopContext()
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	}
	failure := func(operation string, err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("doh %s: %w", operation, err)
	}
	request := fmt.Sprintf(
		"POST /dns-query HTTP/1.1\r\nHost: %s\r\nContent-Type: application/dns-message\r\nAccept: application/dns-message\r\nContent-Length: %d\r\nConnection: close\r\n\r\n",
		dohHost, len(body))
	if _, err := conn.Write(append([]byte(request), body...)); err != nil {
		return nil, failure("write", err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		return nil, failure("read", err)
	}
	defer func() { _ = conn.Close(); _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("doh status %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 65536))
	if err != nil {
		return nil, failure("body", err)
	}
	if err := validateDNSReply(body, raw); err != nil {
		return nil, fmt.Errorf("doh response: %w", err)
	}
	switch rcode := raw[3] & 0x0f; rcode {
	case 0: // NOERROR: parse the answers below
	case 3: // NXDOMAIN: an honest "does not exist", not a network failure
		return nil, errNoRecords
	default:
		return nil, fmt.Errorf("doh server returned rcode %d", rcode)
	}
	ips, err := parseDNSAnswerIPs(raw)
	if err != nil {
		return nil, fmt.Errorf("doh parse: %w", err)
	}
	if len(ips) == 0 {
		return nil, errNoRecords
	}
	return ips, nil
}

// normalizeHost canonicalizes a host name so the cache keys and the DoH
// query always agree, regardless of case or a trailing dot.
func normalizeHost(host string) string {
	return strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
}

func (e *frontEngine) resolveHost(ctx context.Context, host string) ([]net.IP, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	host = normalizeHost(host)
	if ip := net.ParseIP(host); ip != nil {
		return []net.IP{ip}, nil
	}
	if e.dnsStore != nil {
		allowStale := e.isBlackout() || (!e.standaloneDNS && (e.cacheOnlyDNS || e.dnsStore.restricted.Load()))
		if ips, ok := e.dnsStore.lookup(host, allowStale); ok {
			e.dnsStore.cacheHits.Add(1)
			e.dnsStore.lastSource.Store("persistent DNS cache")
			return ips, nil
		}
	}
	if e.isBlackout() {
		return nil, errors.New("no offline DNS answer; remote websites are resolved by the Worker, not locally")
	}
	e.dnsMu.Lock()
	if entry, ok := e.dnsCache[host]; ok && time.Now().Before(entry.expires) {
		ips := copyDNSIPs(entry.ips)
		e.dnsMu.Unlock()
		return ips, nil
	}
	e.dnsMu.Unlock()
	if e.standaloneDNS {
		return e.resolveStandaloneDNS(ctx, host)
	}
	if e.cacheOnlyDNS {
		return nil, errors.New("standalone fronting needs a saved DNS answer or an IP anchor; refresh DNS through the relay before switching modes")
	}
	if e.dnsStore == nil {
		return nil, errors.New("no saved DNS answer and no relay DNS service; direct DNS and direct DoH fallback are disabled")
	}
	// The store's remote callback uses Apps Script -> Worker -> DoH. Never
	// resolve a browsing/anchor name through direct DoH or the OS resolver.
	ips, err := e.dnsStore.resolve(ctx, host)
	if err != nil {
		if ctx.Err() == nil {
			e.dnsFailures.Add(1)
		}
		return nil, err
	}
	e.dnsQueries.Add(1)
	return ips, nil
}

// resolveLocal uses the system resolver (IPv4 only, to match the DoH path).
func resolveLocal(ctx context.Context, host string) ([]net.IP, error) {
	if ip := net.ParseIP(host); ip != nil {
		return []net.IP{ip}, nil
	}
	ips, err := net.DefaultResolver.LookupIP(ctx, "ip4", host)
	if err != nil {
		return nil, err
	}
	if len(ips) == 0 {
		return nil, fmt.Errorf("no addresses for %s", host)
	}
	return ips, nil
}

// ---------------------------------------------------------------------------
// Fronted dialing
// ---------------------------------------------------------------------------

// blockPageCIDRs are the Iranian ISP block-page ranges; connecting there would
// waste a handshake and leak that we tried.
var blockPageCIDRs = []*net.IPNet{
	mustParseCIDR("10.10.34.0/24"),
	mustParseCIDR("2001:4188:2:600::/64"),
}

func mustParseCIDR(s string) *net.IPNet {
	_, network, err := net.ParseCIDR(s)
	if err != nil {
		panic(fmt.Sprintf("invalid CIDR %s: %v", s, err))
	}
	return network
}

func rejectBlockPage(network, address string, _ syscall.RawConn) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return nil
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return nil
	}
	for _, cidr := range blockPageCIDRs {
		if cidr.Contains(ip) {
			return errors.New("rejected: DNS answer is an ISP block page")
		}
	}
	return nil
}

// dialFront establishes a TCP connection to the anchor of the profile and then
// performs a Chrome-fingerprinted TLS handshake with the profile's SNI.
func (e *frontEngine) dialFront(ctx context.Context, front *FrontProfile, target, clientSNI, alpn string) (net.Conn, error) {
	locked, candidates := e.networkRoute()
	if locked || (isRelayHost(target) && len(candidates) > 0) {
		if front.ID == "radar-probe" {
			candidates = []string{front.DialHost}
		} else if len(candidates) == 0 {
			candidates = normalizeEdgeIPs(nil, front.DialHost)
		}
		var lastErr error
		for _, candidate := range candidates {
			attemptFront := *front
			attemptFront.DialHost = candidate
			raw, err := e.dialFrontRaw(ctx, &attemptFront, target)
			if err != nil {
				lastErr = err
				if ctx.Err() != nil {
					break
				}
				continue
			}
			conn, err := e.dialFrontConn(ctx, &attemptFront, clientSNI, alpn, raw)
			if err == nil {
				if front.ID == "radar-probe" {
					return conn, nil
				}
				return e.trackEdge(conn, raw.RemoteAddr()), nil
			}
			lastErr = err
			if ctx.Err() != nil {
				break
			}
		}
		return nil, fmt.Errorf("all configured Google edge IPs failed TCP/TLS validation without DNS: %w", lastErr)
	}
	raw, err := e.dialFrontRaw(ctx, front, target)
	if err != nil {
		return nil, err
	}
	conn, err := e.dialFrontConn(ctx, front, clientSNI, alpn, raw)
	if err == nil && front.ID != "radar-probe" {
		conn = e.trackEdge(conn, raw.RemoteAddr())
	}
	return conn, err
}

func (e *frontEngine) recordActiveEdge(addr net.Addr) {
	if addr == nil {
		return
	}
	host, _, err := net.SplitHostPort(addr.String())
	if err != nil {
		host = addr.String()
	}
	e.activeEdgeIP.Store(host)
}

func (e *frontEngine) dialFrontRaw(ctx context.Context, front *FrontProfile, target string) (net.Conn, error) {
	if e.dialOverride != nil {
		return e.dialOverride(ctx, front)
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	dialTo := front.DialHost
	if dialTo == "" {
		dialTo = target
	}
	if e.isBlackout() {
		ip := net.ParseIP(strings.TrimSpace(dialTo))
		if ip == nil || ip.To4() == nil {
			return nil, fmt.Errorf("blackout mode refuses DNS lookup for %q; use a radar-selected Google IPv4 address", dialTo)
		}
		dialer := &net.Dialer{Timeout: 3 * time.Second, KeepAlive: 11 * time.Second, Control: rejectBlockPage}
		if e.dialObserver != nil {
			e.dialObserver(net.JoinHostPort(ip.To4().String(), "443"))
		}
		return dialer.DialContext(ctx, "tcp4", net.JoinHostPort(ip.To4().String(), "443"))
	}
	ips, err := e.resolveHost(ctx, dialTo)
	if err != nil {
		return nil, fmt.Errorf("resolve %s: %w", dialTo, err)
	}
	dialer := &net.Dialer{
		Timeout:       5 * time.Second,
		KeepAlive:     11 * time.Second,
		FallbackDelay: 300 * time.Millisecond,
		Control:       rejectBlockPage,
	}
	var conn net.Conn
	var lastErr error
	for _, ip := range ips {
		if e.dialObserver != nil {
			e.dialObserver(net.JoinHostPort(ip.String(), "443"))
		}
		conn, lastErr = dialer.DialContext(ctx, "tcp", net.JoinHostPort(ip.String(), "443"))
		if lastErr == nil {
			break
		}
	}
	if conn == nil {
		return nil, fmt.Errorf("dial failed for all resolved IPs of %s: %w", dialTo, lastErr)
	}
	return conn, nil
}

func (e *frontEngine) dialFrontConn(ctx context.Context, front *FrontProfile, clientSNI, alpn string, raw net.Conn) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if alpn == "" {
		alpn = "http/1.1"
	}
	config := &utls.Config{
		ServerName:         front.SNI, // the anchor the ISP sees
		InsecureSkipVerify: true,      // verified manually below
	}
	conn := utls.UClient(raw, config, utls.HelloCustom)
	spec, err := utls.UTLSIdToSpec(utls.HelloChrome_Auto)
	if err != nil {
		_ = raw.Close()
		return nil, fmt.Errorf("build Chrome TLS spec: %w", err)
	}
	for _, ext := range spec.Extensions {
		if alpnExt, ok := ext.(*utls.ALPNExtension); ok {
			alpnExt.AlpnProtocols = []string{alpn}
		}
	}
	if err := conn.ApplyPreset(&spec); err != nil {
		_ = raw.Close()
		return nil, fmt.Errorf("apply uTLS preset: %w", err)
	}
	if err := conn.HandshakeContext(ctx); err != nil {
		_ = raw.Close()
		return nil, fmt.Errorf("TLS handshake failed (SNI %s): %w", front.SNI, err)
	}
	state := conn.ConnectionState()
	negotiated := state.NegotiatedProtocol
	if negotiated == "" {
		negotiated = "http/1.1"
	}
	if negotiated != alpn {
		_ = raw.Close()
		return nil, fmt.Errorf("ALPN mismatch: edge negotiated %q, needed %q", negotiated, alpn)
	}
	allowed := append([]string{clientSNI}, front.VerifyAs...)
	if err := verifyChain(state.PeerCertificates, allowed, e.rootCAs); err != nil {
		_ = raw.Close()
		return nil, fmt.Errorf("certificate verification failed: %w", err)
	}
	e.handshakes.Add(1)
	return conn, nil
}

// verifyChain verifies the peer chain against the system roots and requires at
// least one allowed name, because with fronting the certificate belongs to the
// anchor domain rather than to the host we actually requested.
func verifyChain(certs []*x509.Certificate, allowedNames []string, roots *x509.CertPool) error {
	if len(certs) == 0 {
		return errors.New("no peer certificate")
	}
	intermediates := x509.NewCertPool()
	for _, cert := range certs[1:] {
		intermediates.AddCert(cert)
	}
	if _, err := certs[0].Verify(x509.VerifyOptions{Intermediates: intermediates, Roots: roots}); err != nil {
		return fmt.Errorf("chain verification failed: %w", err)
	}
	for _, name := range allowedNames {
		if name == "" {
			continue
		}
		if certs[0].VerifyHostname(name) == nil {
			return nil
		}
	}
	return fmt.Errorf("certificate names %v match none of %v", certs[0].DNSNames, allowedNames)
}

// ---------------------------------------------------------------------------
// Fronted HTTP transport (replaces the V2RayNG upstream)
// ---------------------------------------------------------------------------

// frontTransport is an http.RoundTripper that sends every request through a
// domain fronting profile. It keeps a small pool of idle fronted connections
// so the relay does not pay a TLS handshake for every Apps Script call.
type frontTransport struct {
	engine *frontEngine
	// forceFront pins the transport to one profile (used for the relay so the
	// GAS URL always travels through the same anchor).
	forceFront   string
	maxBodyBytes int64

	mu    sync.Mutex
	idle  map[string][]*frontedConn
	epoch uint64
}

type frontedConn struct {
	net.Conn
	br       *bufio.Reader
	pooledAt time.Time
	epoch    uint64
}

const maxIdlePerKey = 4
const maxIdleConnections = 64
const idleConnLifetime = 45 * time.Second

func newFrontTransport(engine *frontEngine, forceFront string) *frontTransport {
	return &frontTransport{engine: engine, forceFront: forceFront, maxBodyBytes: 64 << 20, idle: map[string][]*frontedConn{}}
}

func (t *frontTransport) frontFor(host string) FrontProfile {
	if t.forceFront != "" {
		if f, ok := t.engine.frontByID(t.forceFront); ok {
			return f
		}
	}
	return t.engine.frontFor(host)
}

func (t *frontTransport) get(key string) *frontedConn {
	t.mu.Lock()
	defer t.mu.Unlock()
	list := t.idle[key]
	for len(list) > 0 {
		conn := list[len(list)-1]
		list = list[:len(list)-1]
		if conn.epoch != t.epoch || (!conn.pooledAt.IsZero() && time.Since(conn.pooledAt) > idleConnLifetime) {
			_ = conn.Close()
			continue
		}
		if len(list) == 0 {
			delete(t.idle, key)
		} else {
			t.idle[key] = list
		}
		return conn
	}
	delete(t.idle, key)
	return nil
}

func (t *frontTransport) put(key string, conn *frontedConn) {
	conn.pooledAt = time.Now()
	t.mu.Lock()
	defer t.mu.Unlock()
	if conn.epoch != t.epoch {
		_ = conn.Close()
		return
	}
	count := 0
	oldestKey, oldestIndex := "", -1
	var oldest time.Time
	for k, connections := range t.idle {
		for i, candidate := range connections {
			count++
			if oldestIndex < 0 || candidate.pooledAt.Before(oldest) {
				oldestKey, oldestIndex, oldest = k, i, candidate.pooledAt
			}
		}
	}
	if count >= maxIdleConnections && oldestIndex >= 0 {
		connections := t.idle[oldestKey]
		_ = connections[oldestIndex].Close()
		connections = append(connections[:oldestIndex], connections[oldestIndex+1:]...)
		if len(connections) == 0 {
			delete(t.idle, oldestKey)
		} else {
			t.idle[oldestKey] = connections
		}
	}
	list := t.idle[key]
	if len(list) >= maxIdlePerKey {
		_ = conn.Close()
		return
	}
	t.idle[key] = append(list, conn)
}

// CloseIdleConnections drops every pooled connection (called on stop).
func (t *frontTransport) CloseIdleConnections() {
	t.mu.Lock()
	pooled := t.idle
	t.idle = map[string][]*frontedConn{}
	t.epoch++
	t.mu.Unlock()
	for _, list := range pooled {
		for _, conn := range list {
			_ = conn.Close()
		}
	}
}

func (t *frontTransport) dial(ctx context.Context, host string) (*frontedConn, error) {
	t.mu.Lock()
	epoch := t.epoch
	t.mu.Unlock()
	front := t.frontFor(host)
	conn, err := t.engine.dialFront(ctx, &front, host, host, "http/1.1")
	if err != nil {
		return nil, err
	}
	return &frontedConn{Conn: conn, br: bufio.NewReader(conn), epoch: epoch}, nil
}

func (c *frontedConn) isStale() bool {
	if c.br.Buffered() > 0 {
		return true
	}
	if err := c.SetReadDeadline(time.Now().Add(2 * time.Millisecond)); err != nil {
		return true
	}
	_, err := c.br.Peek(1)
	if resetErr := c.SetReadDeadline(time.Time{}); resetErr != nil {
		return true
	}
	return !isTimeoutErr(err)
}

// RoundTrip implements http.RoundTripper.
func (t *frontTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	bodyToClose := req.Body
	defer func() {
		if bodyToClose != nil {
			_ = bodyToClose.Close()
		}
	}()
	if req.URL == nil || req.URL.Host == "" {
		return nil, errors.New("fronted transport needs an absolute URL")
	}
	if req.URL.Scheme != "https" {
		return nil, fmt.Errorf("fronted transport only carries https URLs, got %q", req.URL.Scheme)
	}
	host := req.URL.Hostname()
	port := req.URL.Port()
	if port != "" && port != "443" {
		return nil, fmt.Errorf("fronting supports port 443 only, got %q", port)
	}
	ctx := req.Context()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	key := host + "|" + t.frontFor(host).ID

	// Buffer the body: the relay always sends one complete JSON document and
	// an explicit Content-Length keeps the framing simple.
	var body []byte
	if req.Body != nil {
		limit := t.maxBodyBytes
		if limit <= 0 {
			limit = 64 << 20
		}
		if req.ContentLength > limit {
			return nil, &relayStatusError{http.StatusRequestEntityTooLarge, "fronted request body exceeds the upload limit"}
		}
		var err error
		stopRead := context.AfterFunc(ctx, func() { _ = req.Body.Close() })
		body, err = io.ReadAll(io.LimitReader(req.Body, limit+1))
		stopRead()
		_ = req.Body.Close()
		bodyToClose = nil
		if err != nil {
			return nil, fmt.Errorf("read request body: %w", err)
		}
		if int64(len(body)) > limit {
			return nil, &relayStatusError{http.StatusRequestEntityTooLarge, "fronted request body exceeds the upload limit"}
		}
	}

	var conn *frontedConn
	var stopWatch func() bool
	handedOff := false
	defer func() {
		if !handedOff && stopWatch != nil {
			stopWatch()
		}
	}()
	watch := func(c *frontedConn) {
		if stopWatch != nil {
			stopWatch()
		}
		stopWatch = context.AfterFunc(ctx, func() { _ = c.Close() })
	}
	reused := true
	if pooled := t.get(key); pooled != nil {
		if pooled.isStale() {
			_ = pooled.Close()
		} else {
			conn = pooled
		}
	}
	if err := ctx.Err(); err != nil {
		if conn != nil {
			_ = conn.Close()
		}
		return nil, err
	}
	if conn == nil {
		reused = false
		var err error
		conn, err = t.dial(ctx, host)
		if err != nil {
			return nil, err
		}
	}
	watch(conn)

	writeRequest := func() error {
		var sb strings.Builder
		fmt.Fprintf(&sb, "%s %s HTTP/1.1\r\n", req.Method, req.URL.RequestURI())
		// This is the whole trick: the TCP+TLS hop went to the anchor domain,
		// while this header names the real destination.
		fmt.Fprintf(&sb, "Host: %s\r\n", req.URL.Host)
		fmt.Fprintf(&sb, "User-Agent: %s\r\n", firstNonEmpty(req.Header.Get("User-Agent"), "Mozilla/5.0 (Windows NT 10.0; Win64; x64) MedoFront/2.0"))
		fmt.Fprintf(&sb, "Accept-Encoding: identity\r\n")
		fmt.Fprintf(&sb, "Content-Length: %d\r\n", len(body))
		fmt.Fprintf(&sb, "Connection: keep-alive\r\n")

		for name, values := range req.Header {
			lower := strings.ToLower(name)
			if hopByHop[lower] || lower == "host" || lower == "content-length" || lower == "accept-encoding" || lower == "user-agent" || strings.HasPrefix(lower, "x-medofront-") {
				continue
			}
			for _, value := range values {
				if strings.ContainsAny(name+value, "\r\n") {
					return errors.New("invalid outgoing header")
				}
				fmt.Fprintf(&sb, "%s: %s\r\n", name, value)
			}
		}
		sb.WriteString("\r\n")
		_ = conn.SetWriteDeadline(time.Now().Add(60 * time.Second))
		if _, err := conn.Write([]byte(sb.String())); err != nil {
			return err
		}
		if len(body) > 0 {
			if _, err := conn.Write(body); err != nil {
				return err
			}
		}
		return nil
	}

	readResponse := func() (*http.Response, error) {
		if deadline, ok := ctx.Deadline(); ok {
			_ = conn.SetReadDeadline(deadline)
		} else {
			_ = conn.SetReadDeadline(time.Now().Add(5 * time.Minute))
		}
		for informational := 0; informational < 10; informational++ {
			resp, err := http.ReadResponse(conn.br, req)
			if err != nil {
				return nil, err
			}
			if resp.StatusCode < 100 || resp.StatusCode >= 200 || resp.StatusCode == 101 {
				_ = conn.SetReadDeadline(time.Time{})
				return resp, nil
			}
			resp.Body.Close()
		}
		return nil, errors.New("too many informational HTTP responses")
	}

	if err := writeRequest(); err != nil {
		_ = conn.Close()
		if reused && isIdempotentMethod(req.Method) {
			// A failed write can have sent a partial request. Replay safe
			// methods only; POST might already have caused effects upstream.
			if conn, err = t.dial(ctx, host); err != nil {
				return nil, err
			}
			watch(conn)
			if err := writeRequest(); err != nil {
				_ = conn.Close()
				return nil, err
			}
		} else {
			return nil, fmt.Errorf("send fronted request: %w", err)
		}
	}

	resp, err := readResponse()
	if err != nil {
		_ = conn.Close()
		if reused && isIdempotentMethod(req.Method) {
			if conn, err = t.dial(ctx, host); err != nil {
				return nil, err
			}
			watch(conn)
			if err := writeRequest(); err != nil {
				_ = conn.Close()
				return nil, err
			}
			if resp, err = readResponse(); err != nil {
				_ = conn.Close()
				return nil, fmt.Errorf("read fronted response: %w", err)
			}
		} else {
			return nil, fmt.Errorf("read fronted response: %w", err)
		}
	}

	// Reuse the socket only when the framing allows it and the edge agrees.
	chunked := len(resp.TransferEncoding) == 1 && strings.EqualFold(resp.TransferEncoding[0], "chunked")
	reusable := !resp.Close && (resp.ContentLength >= 0 || chunked) && resp.StatusCode != http.StatusSwitchingProtocols
	resp.Body = &frontedBody{ReadCloser: resp.Body, conn: conn, stopWatch: stopWatch, remaining: resp.ContentLength, release: func(keep bool) {
		if keep && reusable {
			t.put(key, conn)
			return
		}
		_ = conn.Close()
	}}
	handedOff = true
	return resp, nil
}

// frontedBody returns the connection to the pool when the body is fully read.
type frontedBody struct {
	io.ReadCloser
	conn      *frontedConn
	release   func(keep bool)
	once      sync.Once
	closeErr  error
	stopWatch func() bool
	remaining int64
	eof       bool
}

func (b *frontedBody) Read(data []byte) (int, error) {
	// A standalone stream has no whole-request timeout. Bound each stalled
	// read while allowing a healthy long download to continue indefinitely.
	_ = b.conn.SetReadDeadline(time.Now().Add(60 * time.Second))
	n, err := b.ReadCloser.Read(data)
	if b.remaining >= 0 {
		b.remaining -= int64(n)
	}
	if err == io.EOF {
		b.eof = true
	}
	return n, err
}

func (b *frontedBody) Close() error {
	b.once.Do(func() {
		// False means cancellation has already started (or the watch has
		// already stopped). Its callback may still close this socket, so it
		// must never be handed to another request. Close is itself idempotent
		// so a repeated Close cannot touch a socket already returned to pool.
		detached := b.stopWatch == nil || b.stopWatch()
		complete := b.eof || b.remaining == 0
		if !complete || !detached {
			_ = b.conn.Close()
		}
		b.closeErr = b.ReadCloser.Close()
		// http.ReadResponse's body knows whether the full body was consumed;
		// only a clean EOF means the socket is back in a known-good state.
		b.release(b.closeErr == nil && complete && detached)
	})
	return b.closeErr
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

// ---------------------------------------------------------------------------
// Reachability probe used by "Test fronting"
// ---------------------------------------------------------------------------

// probeFront opens a fronted connection to host and reports the anchor, the
// edge's certificate name and the round trip time.
func (e *frontEngine) probeFront(ctx context.Context, host, frontID string) (FrontProfile, time.Duration, error) {
	var front FrontProfile
	var ok bool
	if frontID != "" {
		front, ok = e.frontByID(frontID)
		if !ok {
			return FrontProfile{}, 0, fmt.Errorf("unknown front profile %q", frontID)
		}
	} else {
		front = e.frontFor(host)
	}
	started := time.Now()
	conn, err := e.dialFront(ctx, &front, host, host, "http/1.1")
	if err != nil {
		return front, time.Since(started), err
	}
	_ = conn.Close()
	return front, time.Since(started), nil
}

// frontStats is what the GUI shows about the engine.
type frontStats struct {
	Handshakes    uint64   `json:"frontHandshakes"`
	DNSQueries    uint64   `json:"frontDNSQueries"`
	DNSFailures   uint64   `json:"frontDNSFailures"`
	DoHDown       bool     `json:"frontDoHDown"`
	DNSCache      int      `json:"frontDNSCache"`
	ActiveEdgeIP  string   `json:"activeEdgeIP"`
	BlackoutMode  bool     `json:"blackoutMode"`
	GoogleEdgeIPs []string `json:"googleEdgeIPs"`
}

func (e *frontEngine) stats() frontStats {
	locked, edges := e.networkRoute()
	e.dnsMu.Lock()
	down := time.Now().Before(e.dohDownTill)
	e.dnsMu.Unlock()
	return frontStats{
		Handshakes:    e.handshakes.Load(),
		DNSQueries:    e.dnsQueries.Load(),
		DNSFailures:   e.dnsFailures.Load(),
		DoHDown:       down,
		DNSCache:      e.dnsCacheSize(),
		ActiveEdgeIP:  e.activeEdgeIP.Load().(string),
		BlackoutMode:  locked,
		GoogleEdgeIPs: edges,
	}
}

// dnsCacheSize counts the unexpired entries the engine holds.
func (e *frontEngine) dnsCacheSize() int {
	e.dnsMu.Lock()
	defer e.dnsMu.Unlock()
	now := time.Now()
	count := 0
	for _, entry := range e.dnsCache {
		if now.Before(entry.expires) {
			count++
		}
	}
	return count
}

// flushDNS drops every cached answer and re-enables fronted DoH. It returns
// how many entries were cached at flush time.
func (e *frontEngine) flushDNS() int {
	e.dnsMu.Lock()
	defer e.dnsMu.Unlock()
	n := len(e.dnsCache)
	e.dnsCache = map[string]dnsCacheEntry{}
	e.dohDownTill = time.Time{}
	e.dohConsecFails = 0
	return n
}

// describeFront renders "Host: real -> SNI: anchor" for log lines.
func describeFront(front FrontProfile, host string) string {
	anchor := front.SNI
	if front.DialHost != "" {
		anchor += " (" + front.DialHost + ")"
	}
	return host + " -> SNI " + anchor
}

func isRelayHost(host string) bool {
	return strings.EqualFold(host, "script.google.com") || strings.EqualFold(host, "script.googleusercontent.com")
}
func (e *frontEngine) isBlackout() bool { e.mu.RLock(); defer e.mu.RUnlock(); return e.blackoutMode }
func (e *frontEngine) networkRoute() (bool, []string) {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.blackoutMode, append([]string(nil), e.googleEdgeIPs...)
}
func (e *frontEngine) setNetworkRoute(locked bool, ips []string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.blackoutMode = locked
	e.googleEdgeIPs = normalizeEdgeIPs(ips, "")
}
func (e *frontEngine) rotateEdge() {
	e.mu.Lock()
	defer e.mu.Unlock()
	if len(e.googleEdgeIPs) > 1 {
		e.googleEdgeIPs = append(append([]string(nil), e.googleEdgeIPs[1:]...), e.googleEdgeIPs[0])
	}
	e.activeEdgeIP.Store("")
}

type edgeConn struct {
	net.Conn
	once   sync.Once
	closed func()
}

func (c *edgeConn) Close() error { err := c.Conn.Close(); c.once.Do(c.closed); return err }
func (e *frontEngine) trackEdge(conn net.Conn, addr net.Addr) net.Conn {
	host, _, err := net.SplitHostPort(addr.String())
	if err != nil {
		host = addr.String()
	}
	e.activeMu.Lock()
	if e.activeEdges == nil {
		e.activeEdges = map[string]int{}
	}
	e.activeEdges[host]++
	e.activeEdgeIP.Store(host)
	e.activeMu.Unlock()
	return &edgeConn{Conn: conn, closed: func() {
		e.activeMu.Lock()
		defer e.activeMu.Unlock()
		e.activeEdges[host]--
		if e.activeEdges[host] <= 0 {
			delete(e.activeEdges, host)
		}
		if len(e.activeEdges) == 0 {
			e.activeEdgeIP.Store("")
		} else if e.activeEdges[e.activeEdgeIP.Load().(string)] == 0 {
			for ip := range e.activeEdges {
				e.activeEdgeIP.Store(ip)
				break
			}
		}
	}}
}
