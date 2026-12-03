package main

import (
	"context"
	"net"
	"net/http"
	"time"
)

// Query actual DNS sockets. An OS-cached LookupIP success does not prove that
// a DNS server is currently reachable during network condition detection.
func probeDirectDNS(parent context.Context, servers []string) bool {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	results := make(chan bool, len(servers))
	for _, address := range servers {
		go func(address string) {
			ok := false
			defer func() { results <- ok }()
			q, err := buildDNSQuery("example.com")
			if err != nil {
				return
			}
			conn, err := (&net.Dialer{Timeout: 2 * time.Second}).DialContext(ctx, "udp", address)
			if err != nil {
				return
			}
			defer conn.Close()
			stop := context.AfterFunc(ctx, func() { conn.Close() })
			defer stop()
			deadline := time.Now().Add(2 * time.Second)
			if end, exists := ctx.Deadline(); exists && end.Before(deadline) {
				deadline = end
			}
			conn.SetDeadline(deadline)
			if _, err = conn.Write(q); err != nil {
				return
			}
			buf := make([]byte, 4096)
			n, err := conn.Read(buf)
			if err != nil || n < 12 {
				return
			}
			answer := buf[:n]
			if validateDNSReply(q, answer) != nil || answer[3]&15 != 0 {
				return
			}
			ips, err := parseDNSAnswerIPs(answer)
			if err != nil {
				return
			}
			for _, ip := range ips {
				if publicDNSIP(ip) {
					ok = true
					return
				}
			}
		}(address)
	}
	for range servers {
		select {
		case ok := <-results:
			if ok {
				return true
			}
		case <-ctx.Done():
			return false
		}
	}
	return false
}

func probeDoHProviders(parent context.Context, endpoints []string, transport http.RoundTripper) (bool, string) {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	results := make(chan string, len(endpoints))
	for _, endpoint := range endpoints {
		go func(endpoint string) {
			ips, err := dnsWireQuery(ctx, endpoint, "example.com", transport)
			if err == nil && len(ips) > 0 {
				results <- endpoint
			} else {
				results <- ""
			}
		}(endpoint)
	}
	for range endpoints {
		select {
		case endpoint := <-results:
			if endpoint != "" {
				return true, endpoint
			}
		case <-ctx.Done():
			return false, ""
		}
	}
	return false, ""
}
