package main

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// Provider quotas vary by account and reset policy. These are explicitly
// labelled local UTC-day budgets; never claim they are provider billing data.
type usageSnapshot struct {
	Day             string  `json:"day"`
	GASAttempts     uint64  `json:"gasAttempts"`
	WorkerResponses uint64  `json:"workerResponses"`
	FailedAttempts  uint64  `json:"failedAttempts"`
	GASLimit        uint64  `json:"gasLimit"`
	WorkerLimit     uint64  `json:"workerLimit"`
	GASRemaining    *uint64 `json:"gasRemaining"`
	WorkerRemaining *uint64 `json:"workerRemaining"`
	Source          string  `json:"source"`
	SaveError       string  `json:"saveError,omitempty"`
}

type usageLedger struct {
	mu        sync.Mutex
	path      string
	data      usageSnapshot
	timer     *time.Timer
	saveError string
}

func newUsageLedger(path string) *usageLedger {
	l := &usageLedger{path: path}
	if data, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(data, &l.data)
	}
	return l
}

func (l *usageLedger) rollLocked() {
	day := time.Now().UTC().Format("2006-01-02")
	if l.data.Day != day {
		l.data = usageSnapshot{Day: day}
	}
}

func (l *usageLedger) record(kind string) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.rollLocked()
	switch kind {
	case "gas":
		l.data.GASAttempts++
	case "worker":
		l.data.WorkerResponses++
	case "failure":
		l.data.FailedAttempts++
	}
	if l.timer == nil {
		l.timer = time.AfterFunc(time.Second, l.flush)
	}
}

func (l *usageLedger) flush() {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.timer != nil {
		l.timer.Stop()
		l.timer = nil
	}
	data, err := json.Marshal(l.data)
	if err == nil {
		err = os.MkdirAll(filepath.Dir(l.path), 0700)
	}
	if err == nil {
		err = atomicWriteFile(l.path, data, 0600)
	}
	if err != nil {
		l.saveError = err.Error()
	} else {
		l.saveError = ""
	}
}

func remaining(limit, used uint64) *uint64 {
	if limit == 0 {
		return nil
	}
	value := uint64(0)
	if used < limit {
		value = limit - used
	}
	return &value
}
func (l *usageLedger) snapshot(s relaySettings) usageSnapshot {
	if l == nil {
		return usageSnapshot{Source: "not initialized"}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.rollLocked()
	out := l.data
	out.GASLimit, out.WorkerLimit = s.GASDailyLimit, s.WorkerDailyLimit
	out.GASRemaining, out.WorkerRemaining = remaining(out.GASLimit, out.GASAttempts), remaining(out.WorkerLimit, out.WorkerResponses)
	out.Source = "Local UTC-day counters; Apps Script POST attempts include retries and tests. Worker responses are observed, not total provider usage. Configure budgets or query provider analytics."
	out.SaveError = l.saveError
	return out
}

type meteredTransport struct {
	base   http.RoundTripper
	ledger *usageLedger
}

func (t meteredTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Method == http.MethodPost && r.URL.Hostname() == "script.google.com" {
		t.ledger.record("gas")
	}
	resp, err := t.base.RoundTrip(r)
	if err != nil {
		t.ledger.record("failure")
	}
	return resp, err
}
func (t meteredTransport) CloseIdleConnections() {
	if c, ok := t.base.(interface{ CloseIdleConnections() }); ok {
		c.CloseIdleConnections()
	}
}
