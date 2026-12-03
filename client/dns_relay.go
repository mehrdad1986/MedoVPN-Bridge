package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"time"
)

func dnsHasFamily(ips []net.IP, typ uint16) bool {
	for _, ip := range ips {
		if typ == 1 && ip.To4() != nil || typ == 28 && ip.To4() == nil && ip.To16() != nil {
			return true
		}
	}
	return false
}

// Keep the DNS question type and response code across the relay. An A-only
// cache entry must not manufacture a negative answer for an AAAA question.
// Shared replies get each waiting client's own transaction ID before return.
func (d *dnsStore) exchangeDNSQuestion(ctx context.Context, query []byte, host string, typ uint16) ([]byte, error) {
	host = normalizeHost(host)
	// Exclude only the transaction ID. EDNS/options and DNS flags affect the
	// response and must not be merged with a different client's question.
	key := "wire:" + string(query[2:])
	var flight *dnsLookup
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		d.mu.Lock()
		if active := d.inflight[key]; active != nil {
			d.mu.Unlock()
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-active.done:
				if errors.Is(active.err, context.Canceled) || errors.Is(active.err, context.DeadlineExceeded) {
					continue
				}
				if active.err != nil {
					return nil, active.err
				}
				answer := append([]byte(nil), active.wire...)
				copy(answer[:2], query[:2])
				return answer, nil
			}
		}
		flight = &dnsLookup{done: make(chan struct{})}
		if d.inflight == nil {
			d.inflight = map[string]*dnsLookup{}
		}
		d.inflight[key] = flight
		d.mu.Unlock()
		break
	}
	defer func() { d.mu.Lock(); delete(d.inflight, key); close(flight.done); d.mu.Unlock() }()
	d.remoteQueries.Add(1)
	answer, err := d.lookupWireRemote(ctx, query)
	if ctx.Err() != nil {
		err = ctx.Err()
	}
	if err == nil {
		err = validateDNSReply(query, answer)
	}
	var ips []net.IP
	if err == nil && answer[3]&15 == 0 {
		ips, err = parseDNSAnswerIPs(answer)
		for _, ip := range ips {
			if !publicDNSIP(ip) {
				err = errors.New("relayed DNS returned a private or blocked address")
				break
			}
		}
	}
	if err != nil {
		flight.err = err
		if ctx.Err() == nil {
			d.remoteFailures.Add(1)
			d.lastError.Store(safeErrorMessage(err))
		}
		return nil, err
	}
	code := answer[3] & 15
	if code != 0 && code != 3 {
		d.remoteFailures.Add(1)
		d.lastError.Store(fmt.Sprintf("DoH DNS response code %d", code))
	} else {
		d.lastSource.Store("Apps Script -> Worker -> DoH")
		d.lastError.Store("")
	}
	if len(ips) > 0 {
		d.cacheDNSFamily(host, typ, ips)
		d.scheduleSave()
	}
	flight.wire = append([]byte(nil), answer...)
	return append([]byte(nil), answer...), nil
}

func (d *dnsStore) cacheDNSFamily(host string, typ uint16, ips []net.IP, sources ...string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	old, exists := d.records[host]
	if !exists && len(d.records) >= 10000 {
		return
	}
	values := []string{}
	for _, value := range old.IPs {
		ip := net.ParseIP(value)
		if publicDNSIP(ip) && !dnsHasFamily([]net.IP{ip}, typ) {
			values = append(values, ip.String())
		}
	}
	for _, ip := range ips {
		values = append(values, ip.String())
	}
	now := time.Now().UTC()
	source := "relayed DoH"
	if len(sources) > 0 {
		source = sources[0]
	}
	d.records[host] = storedDNSRecord{Host: host, IPs: uniqueStrings(values), Updated: now, Expires: now.Add(5 * time.Minute), Source: source}
}
