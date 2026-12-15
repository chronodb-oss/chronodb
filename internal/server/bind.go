package server

import (
	"fmt"
	"net"
	"strings"
)

// CheckBindAuth refuses non-loopback binds when CHRONODB_PASSWORD is unset,
// unless allowInsecure is true. Loopback binds are always allowed.
func CheckBindAuth(addr string, allowInsecure bool) error {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		// Allow bare ports like ":50051" — treat as non-loopback.
		host = addr
		if strings.HasPrefix(addr, ":") {
			host = "0.0.0.0"
		}
	} else if host == "" {
		// net.SplitHostPort(":50051") succeeds with an empty host; that still binds all interfaces.
		host = "0.0.0.0"
	}
	if IsLoopbackHost(host) {
		return nil
	}
	if AuthRequired() {
		return nil
	}
	if allowInsecure {
		return nil
	}
	return fmt.Errorf("refusing non-loopback bind %q without CHRONODB_PASSWORD (set the password, bind 127.0.0.1, or pass --allow-insecure / CHRONODB_ALLOW_INSECURE=1)", addr)
}

// IsLoopbackHost reports whether host is empty, localhost, or a loopback IP.
func IsLoopbackHost(host string) bool {
	h := strings.TrimSpace(host)
	if h == "" || h == "localhost" {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}
