package main

import (
	"errors"
	"net"
	"net/url"
	"strings"
)

// Only the network next hop is restricted. The destination website travels
// inside JSON and is resolved remotely by the Worker, including in a blackout.
func blackoutHostAllowed(host string) bool {
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	return strings.TrimSpace(host) != "" && !strings.ContainsAny(host, "/\\\r\n\t ")
}

func validateBlackoutRequest(method, raw string) (string, bool, error) {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || !blackoutHostAllowed(u.Hostname()) || u.User != nil {
		return "", false, errors.New("relay requires an absolute HTTP or HTTPS website URL without embedded credentials")
	}
	if method == "" || strings.ContainsAny(method, "\r\n\t ") {
		return "", false, errors.New("invalid HTTP method")
	}
	return u.String(), false, nil
}
