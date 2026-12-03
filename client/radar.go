// MedoFront Bridge - Radar.
//
// During a blackout the network can refuse Google outright, resolve everything
// to a block page, or serve DNS answers that lead nowhere. The Radar skips
// names entirely: it takes candidate IP ranges, sprays TCP to 443, and performs
// a domain fronted TLS handshake with a Chrome fingerprint for each one. The
// survivors are ranked by latency and can be pinned as the anchor's dial
// target, restoring a working front even when no resolver on the machine can
// be trusted.
package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// defaultRadarCIDRs are Google edge ranges (AS15169) that are commonly
// reachable when the user-facing names are not. They are a starting point,
// not a promise: the user can edit the list in the control panel, and during a
// real blackout they should narrow it to what answers in their network.
var defaultRadarCIDRs = []string{
	"142.250.0.0/16",
	"142.251.0.0/16",
	"172.217.0.0/16",
	"172.253.0.0/16",
	"74.125.0.0/16",
	"108.177.0.0/17",
	"209.85.128.0/17",
	"216.58.192.0/19",
	"64.233.160.0/19",
	"216.239.32.0/19",
	"72.14.192.0/18",
	"66.102.0.0/20",
	"66.249.64.0/20",
	"8.8.8.0/24",
	"8.8.4.0/24",
}

const (
	radarWorkerCount  = 48
	radarMaxProbes    = 4096
	radarProbeTimeout = 2500 * time.Millisecond
	radarFoundCap     = 25
)

type radarHit struct {
	IP        string  `json:"ip"`
	LatencyMS float64 `json:"latencyMs"`
}

type radarSnapshot struct {
	Running bool       `json:"running"`
	Done    int        `json:"done"`
	Total   int        `json:"total"`
	Found   []radarHit `json:"found"`
	Started string     `json:"started"`
	Message string     `json:"message"`
}

type radarScan struct {
	mu      sync.Mutex
	cancel  context.CancelFunc
	status  radarSnapshot
	started string
	foundMu sync.Mutex
	found   []radarHit
	done    atomic.Int64
	total   int
}

var radar = &radarScan{}

// radarTargets parses a comma/newline separated CIDR list and picks up to
// maxProbe IPs, spread evenly across every range so one huge range cannot
// swallow the whole budget.
func radarTargets(spec string, maxProbe int) ([]string, error) {
	if maxProbe < 1 {
		return nil, errors.New("probe budget must be positive")
	}
	spec = strings.ReplaceAll(spec, "\n", ",")
	var nets []*net.IPNet
	for _, part := range strings.Split(spec, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		ip, network, err := net.ParseCIDR(part)
		if err != nil {
			return nil, fmt.Errorf("invalid range %q (use CIDR like 142.250.0.0/16)", part)
		}
		if ip.To4() == nil {
			return nil, fmt.Errorf("%q is not IPv4; the radar scans IPv4 ranges", part)
		}
		nets = append(nets, network)
	}
	if len(nets) == 0 {
		return nil, errors.New("nothing to scan: add at least one CIDR range")
	}
	perNet := maxProbe / len(nets)
	if perNet < 1 {
		perNet = 1
	}
	targets := make([]string, 0, maxProbe)
	seen := make(map[string]bool)
	for _, network := range nets {
		ones, _ := network.Mask.Size()
		total := uint64(1) << uint(32-ones) // stays exact even for /0
		base := uint64(0)
		for i, b := range network.IP.To4() {
			base |= uint64(b) << uint(24-8*i)
		}
		per := uint64(perNet)
		if per > total {
			per = total
		}
		stride := total / per
		if stride == 0 {
			stride = 1
		}
		for i := uint64(0); i < per; i++ {
			v := base + i*stride
			ip := fmt.Sprintf("%d.%d.%d.%d", byte(v>>24), byte(v>>16), byte(v>>8), byte(v))
			if !seen[ip] {
				seen[ip] = true
				targets = append(targets, ip)
				if len(targets) == maxProbe {
					return targets, nil
				}
			}
		}
	}
	return targets, nil
}

// radarVerifyNames returns the names the scan accepts for the SNI. It
// deliberately matches what happens after pinning: a custom anchor verifies
// the certificate against the SNI and nothing else, so the probe must not be
// more generous than that.
func radarVerifyNames(sni string) []string {
	return []string{sni}
}

// radarProbe attempts one fronted TLS handshake with ip as the anchor
// address. A nil error means "this IP can carry the front".
func radarProbe(ctx context.Context, engine *frontEngine, ip string, sni string) (time.Duration, error) {
	if engine == nil {
		engine = newFrontEngine(frontSettings{Fronts: builtInFronts()})
	}
	front := FrontProfile{
		ID: "radar-probe", Name: "Radar probe",
		SNI: sni, DialHost: ip, VerifyAs: radarVerifyNames(sni),
	}
	ctx, cancel := context.WithTimeout(ctx, radarProbeTimeout)
	defer cancel()
	started := time.Now()
	conn, err := engine.dialFront(ctx, &front, sni, sni, "http/1.1")
	if err != nil {
		return 0, err
	}
	_ = conn.Close()
	return time.Since(started), nil
}

// Start expands the ranges and probes them concurrently. It fails if a scan
// is already running.
func (s *radarScan) Start(parent context.Context, engine *frontEngine, spec, sni string, onComplete ...func([]radarHit)) error {
	spec = strings.TrimSpace(spec)
	useBuiltInRanges := spec == ""
	if spec == "" {
		spec = strings.Join(defaultRadarCIDRs, ", ")
	}
	sni = strings.TrimSpace(sni)
	if sni == "" {
		sni = "www.google.com"
	}
	if strings.ContainsAny(sni, "/\\ \t\r\n") {
		return errors.New("the SNI must be a bare host name, without a scheme or path")
	}
	targets, err := radarTargets(spec, radarMaxProbes)
	if err != nil {
		return err
	}
	if useBuiltInRanges {
		known := "216.239.38.120"
		found := false
		for _, ip := range targets {
			if ip == known {
				found = true
				break
			}
		}
		if !found {
			targets = append([]string{known}, targets...)
		}
	}
	s.mu.Lock()
	if s.cancel != nil {
		s.mu.Unlock()
		return errors.New("a scan is already running; stop it first")
	}
	ctx, cancel := context.WithCancel(parent)
	s.cancel = cancel
	s.foundMu.Lock()
	s.found = nil
	s.foundMu.Unlock()
	s.done.Store(0)
	s.total = len(targets)
	s.started = time.Now().UTC().Format(time.RFC3339)
	s.status = radarSnapshot{
		Running: true, Total: len(targets), Started: s.started,
		Message: fmt.Sprintf("Probing %d Google edge candidates with SNI %s...", len(targets), sni),
	}
	s.mu.Unlock()
	if engine == nil {
		engine = newFrontEngine(frontSettings{Fronts: builtInFronts()})
	}
	var complete func([]radarHit)
	if len(onComplete) > 0 {
		complete = onComplete[0]
	}
	go s.run(ctx, engine, targets, sni, complete)
	return nil
}

func (s *radarScan) run(ctx context.Context, engine *frontEngine, targets []string, sni string, complete func([]radarHit)) {
	jobs := make(chan string, radarWorkerCount)
	var wg sync.WaitGroup
	for w := 0; w < radarWorkerCount; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for ip := range jobs {
				if ctx.Err() == nil {
					if latency, err := radarProbe(ctx, engine, ip, sni); err == nil {
						s.foundMu.Lock()
						s.found = append(s.found, radarHit{IP: ip, LatencyMS: float64(latency) / float64(time.Millisecond)})
						if len(s.found) > radarFoundCap {
							sort.Slice(s.found, func(i, j int) bool { return s.found[i].LatencyMS < s.found[j].LatencyMS })
							s.found = s.found[:radarFoundCap]
						}
						s.foundMu.Unlock()
					}
				}
				s.done.Add(1)
			}
		}()
	}
feed:
	for _, ip := range targets {
		select {
		case <-ctx.Done():
			break feed
		case jobs <- ip:
		}
	}
	close(jobs)
	wg.Wait()

	s.foundMu.Lock()
	sort.Slice(s.found, func(i, j int) bool { return s.found[i].LatencyMS < s.found[j].LatencyMS })
	found := append([]radarHit(nil), s.found...)
	s.foundMu.Unlock()

	s.mu.Lock()
	s.cancel = nil
	message := fmt.Sprintf("Scan finished: %d of %d candidates answered with a valid %s certificate.", len(found), s.total, sni)
	if ctx.Err() != nil {
		message = fmt.Sprintf("Scan stopped: %d candidates answered so far.", len(found))
	}
	s.status = radarSnapshot{
		Running: false, Done: s.total, Total: s.total, Found: found,
		Started: s.started, Message: message,
	}
	s.mu.Unlock()
	if complete != nil && ctx.Err() == nil && len(found) > 0 {
		complete(found)
	}
}

// Stop asks a running scan to halt; it reports whether one was running.
func (s *radarScan) Stop() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cancel == nil {
		return false
	}
	s.cancel()
	return true
}

// Snapshot returns a consistent view for the control panel.
func (s *radarScan) Snapshot() radarSnapshot {
	s.mu.Lock()
	snap := s.status
	s.mu.Unlock()
	snap.Done = int(s.done.Load())
	s.foundMu.Lock()
	found := append([]radarHit(nil), s.found...)
	s.foundMu.Unlock()
	sort.Slice(found, func(i, j int) bool { return found[i].LatencyMS < found[j].LatencyMS })
	if found == nil {
		found = []radarHit{}
	}
	snap.Found = found
	return snap
}

func (s *radarScan) containsVerifiedIP(ip string) bool {
	s.foundMu.Lock()
	defer s.foundMu.Unlock()
	for _, hit := range s.found {
		if hit.IP == ip {
			return true
		}
	}
	return false
}
