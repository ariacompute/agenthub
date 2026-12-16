// Package clientip resolves the originating client address of an HTTP request.
//
// X-Forwarded-For is caller-controlled unless the direct peer is a reverse proxy
// the operator explicitly trusts. Trusting the leftmost hop unconditionally lets
// a directly connected script rotate its rate-limit bucket or claim 127.0.0.1
// and skip both the limiter and the CSRF loopback exemption. This package
// therefore ignores the header by default and only reads it when the socket peer
// matches AGENTHUB_TRUSTED_PROXIES, walking the chain from right to left and
// skipping trusted proxy hops so a proxy that appends rather than overwrites
// cannot be used to spoof the client either.
package clientip

import (
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"strings"
)

// Resolver resolves a request's client IP against a fixed set of trusted
// proxies. The zero value trusts nobody and is safe to use without setup.
type Resolver struct {
	trusted []netip.Prefix
}

// New parses a comma-separated style list of proxy addresses (an IP or a CIDR).
// An empty list trusts nobody. Any malformed entry is a configuration error, not
// a silently ignored trust rule.
func New(trusted []string) (*Resolver, error) {
	r := &Resolver{}
	for _, raw := range trusted {
		entry := strings.TrimSpace(raw)
		if entry == "" {
			continue
		}
		prefix, err := parsePrefix(entry)
		if err != nil {
			return nil, fmt.Errorf("invalid trusted proxy %q: %w", entry, err)
		}
		r.trusted = append(r.trusted, prefix)
	}
	return r, nil
}

// Default returns a resolver that trusts no proxy headers: the client is always
// the socket peer.
func Default() *Resolver { return &Resolver{} }

func parsePrefix(entry string) (netip.Prefix, error) {
	if strings.Contains(entry, "/") {
		prefix, err := netip.ParsePrefix(entry)
		if err != nil {
			return netip.Prefix{}, err
		}
		return prefix.Masked(), nil
	}
	addr, err := netip.ParseAddr(strings.Trim(entry, "[]"))
	if err != nil {
		return netip.Prefix{}, err
	}
	return netip.PrefixFrom(addr, addr.BitLen()), nil
}

func (r *Resolver) trusts(addr netip.Addr) bool {
	addr = addr.Unmap()
	for _, prefix := range r.trusted {
		if prefix.Contains(addr) {
			return true
		}
	}
	return false
}

// Resolve returns the originating client address. With no trusted proxy matching
// the direct peer it returns the peer's host (or the raw RemoteAddr when it has
// no host:port form, such as a unix socket); the X-Forwarded-For header is
// ignored. When the peer is trusted, the header is walked right to left and the
// first untrusted address is returned; a malformed header falls back to the peer
// instead of inventing a bucket.
func (r *Resolver) Resolve(req *http.Request) string {
	if req == nil {
		return ""
	}
	peer := peerHost(req.RemoteAddr)
	// A nil receiver means "no trusted proxies", just like the zero value: the
	// peer wins. Guarding here, at the entry, is the only place every caller
	// passes through — a guard in trusts() is unreachable because the trusted
	// list is read before trusts() is ever called.
	if r == nil || len(r.trusted) == 0 {
		return peer
	}
	peerAddr, err := netip.ParseAddr(strings.Trim(peer, "[]"))
	if err != nil || !r.trusts(peerAddr) {
		return peer
	}
	xff := req.Header.Get("X-Forwarded-For")
	if strings.TrimSpace(xff) == "" {
		return peer
	}
	parts := strings.Split(xff, ",")
	leftmost := ""
	for i := len(parts) - 1; i >= 0; i-- {
		raw := strings.TrimSpace(parts[i])
		if raw == "" {
			return peer
		}
		addr, err := netip.ParseAddr(strings.Trim(raw, "[]"))
		if err != nil {
			return peer
		}
		addr = addr.Unmap()
		leftmost = addr.String()
		if r.trusts(addr) {
			continue
		}
		return addr.String()
	}
	// Every hop was trusted; leftmost was set on the last iteration (an empty
	// hop returns above), so it is always populated here.
	return leftmost
}

// peerHost extracts the host from a host:port address, leaving a portless value
// (a unix socket or an already bare address) untouched.
func peerHost(remoteAddr string) string {
	if host, _, err := net.SplitHostPort(remoteAddr); err == nil {
		return host
	}
	return remoteAddr
}
