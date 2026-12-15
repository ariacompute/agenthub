// Package netutil holds network helpers, chief among them an HTTP client that
// refuses to reach private, loopback, link-local and unspecified addresses — the
// SSRF surface — so a server-side request to a caller supplied URL (an A2A push
// callback, an upstream registry) can never be pivoted into the internal network.
package netutil

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// DefaultSafeTimeout / DefaultSafeMaxBytes cap a single outbound request.
const (
	DefaultSafeTimeout  = 15 * time.Second
	DefaultSafeMaxBytes = 8 << 20
)

// lookupIPAddr is the resolver seam. Tests replace it to describe a DNS answer
// deterministically: "a hostname that resolves to a private address" is the
// case a real network cannot be made to produce on demand.
var lookupIPAddr = net.DefaultResolver.LookupIPAddr

// SafeClient builds an *http.Client that blocks dangerous destinations, caps the
// response body and refuses to follow redirects (a redirect is an easy SSRF
// bypass). When allowPrivate is true the IP blocklist is relaxed, which is only
// appropriate for destinations an operator configured and explicitly trusts
// (e.g. an internal upstream registry); caller supplied callbacks must always
// pass allowPrivate=false.
func SafeClient(timeout time.Duration, maxBytes int64, allowPrivate bool) *http.Client {
	if timeout <= 0 {
		timeout = DefaultSafeTimeout
	}
	if maxBytes <= 0 {
		maxBytes = DefaultSafeMaxBytes
	}
	dialer := &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}
	tr := &http.Transport{
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			if network != "tcp" && network != "tcp4" && network != "tcp6" {
				return nil, fmt.Errorf("ssrf: unsupported network %q", network)
			}
			host, port, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, err
			}
			ips, err := lookupIPAddr(ctx, host)
			if err != nil {
				return nil, err
			}
			var safe net.IP
			for _, ipa := range ips {
				if allowPrivate || !isDangerous(ipa.IP) {
					safe = ipa.IP
					break
				}
			}
			if safe == nil {
				return nil, fmt.Errorf("ssrf: every address for %q is blocked", host)
			}
			return dialer.DialContext(ctx, network, net.JoinHostPort(safe.String(), port))
		},
		MaxIdleConns:    20,
		IdleConnTimeout: 90 * time.Second,
	}
	return &http.Client{
		Timeout:   timeout,
		Transport: bodyLimitTransport{base: tr, max: maxBytes},
		// Redirects are an SSRF bypass vector; surface them so the caller can
		// decide rather than silently following the attacker's second hop.
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// isDangerous reports whether ip is the sort of address an outbound request must
// never reach: loopback, private, link-local, multicast or unspecified. The
// IPv4-mapped IPv6 form is normalised before the same checks run.
func isDangerous(ip net.IP) bool {
	if v4 := ip.To4(); v4 != nil {
		ip = v4
	}
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() ||
		ip.IsLinkLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified() {
		return true
	}
	return false
}

// SafeClientWithAllowlist behaves like SafeClient but, instead of a blanket
// "allow private" switch, relaxes the SSRF blocklist only for destinations an
// operator enumerated in allow. Public addresses are always reachable; a
// dangerous address (loopback, private, link-local, …) is permitted only when
// it matches allow — by exact IP, by CIDR, or by the literal hostname. An empty
// allow keeps the strict default, so a caller-supplied URL still cannot pivot
// into the internal network.
func SafeClientWithAllowlist(timeout time.Duration, maxBytes int64, allow []string) *http.Client {
	if timeout <= 0 {
		timeout = DefaultSafeTimeout
	}
	if maxBytes <= 0 {
		maxBytes = DefaultSafeMaxBytes
	}
	dialer := &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}
	tr := &http.Transport{
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			if network != "tcp" && network != "tcp4" && network != "tcp6" {
				return nil, fmt.Errorf("ssrf: unsupported network %q", network)
			}
			host, port, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, err
			}
			ips, err := lookupIPAddr(ctx, host)
			if err != nil {
				return nil, err
			}
			hostAllowed := allowContainsHost(allow, host)
			var safe net.IP
			for _, ipa := range ips {
				if !isDangerous(ipa.IP) {
					safe = ipa.IP
					break
				}
				if hostAllowed || allowContainsIP(allow, ipa.IP) {
					safe = ipa.IP
					break
				}
			}
			if safe == nil {
				return nil, fmt.Errorf("ssrf: every address for %q is blocked", host)
			}
			return dialer.DialContext(ctx, network, net.JoinHostPort(safe.String(), port))
		},
		MaxIdleConns:    20,
		IdleConnTimeout: 90 * time.Second,
	}
	return &http.Client{
		Timeout:   timeout,
		Transport: bodyLimitTransport{base: tr, max: maxBytes},
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// bodyLimitTransport enforces the client's maxBytes on every response body so
// the parameter is not a decoration. http.MaxBytesReader is used with a nil
// ResponseWriter, making an oversized body surface as *http.MaxBytesError
// instead of being silently truncated by a downstream LimitReader
// (evaluation v14-N3).
type bodyLimitTransport struct {
	base http.RoundTripper
	max  int64
}

func (t bodyLimitTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.base.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	if resp != nil && resp.Body != nil {
		resp.Body = &limitedBodyReader{
			ReadCloser: http.MaxBytesReader(nil, resp.Body, t.max),
			limit:      t.max,
		}
	}
	return resp, nil
}

// ResponseTooLargeError reports that an upstream response body crossed the
// budget. It wraps the underlying http.MaxBytesError when one exists, while
// presenting a message that names the response rather than a request body.
type ResponseTooLargeError struct {
	Limit int64
	cause error
}

func (e *ResponseTooLargeError) Error() string {
	return fmt.Sprintf("response body exceeds %d bytes", e.Limit)
}

func (e *ResponseTooLargeError) Unwrap() error { return e.cause }

type limitedBodyReader struct {
	io.ReadCloser
	limit int64
}

func (r *limitedBodyReader) Read(p []byte) (int, error) {
	n, err := r.ReadCloser.Read(p)
	if err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			return n, &ResponseTooLargeError{Limit: r.limit, cause: err}
		}
	}
	return n, err
}

// ReadLimited reads at most limit bytes and reports a response that carries one
// more byte as ResponseTooLargeError instead of silently truncating it. Callers
// pair it with a client maxBytes above the semantic budget so the reader, not
// the transport, decides when a valid response has ended.
func ReadLimited(r io.Reader, limit int64) ([]byte, error) {
	buf, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		if IsBodyTooLarge(err) {
			var tooLarge *ResponseTooLargeError
			if errors.As(err, &tooLarge) {
				return nil, tooLarge
			}
			return nil, &ResponseTooLargeError{Limit: limit, cause: err}
		}
		return nil, err
	}
	if int64(len(buf)) > limit {
		return nil, &ResponseTooLargeError{Limit: limit}
	}
	return buf, nil
}

// IsBodyTooLarge reports whether err is the limit error produced by a
// SafeClient response body once maxBytes is exceeded.
func IsBodyTooLarge(err error) bool {
	var tooLarge *ResponseTooLargeError
	if errors.As(err, &tooLarge) {
		return true
	}
	var mbe *http.MaxBytesError
	return errors.As(err, &mbe)
}

// allowContainsHost reports whether host matches an allow entry verbatim, so a
// hostname such as "localhost" covers its loopback resolution.
func allowContainsHost(allow []string, host string) bool {
	h := strings.ToLower(strings.TrimSpace(host))
	for _, a := range allow {
		if strings.EqualFold(strings.TrimSpace(a), h) {
			return true
		}
	}
	return false
}

// allowContainsIP reports whether ip is listed verbatim or falls inside a CIDR in
// allow. Bracketed IPv6 literals are accepted.
func allowContainsIP(allow []string, ip net.IP) bool {
	for _, a := range allow {
		a = strings.TrimSpace(a)
		if a == "" {
			continue
		}
		if strings.HasPrefix(a, "[") && strings.HasSuffix(a, "]") {
			a = a[1 : len(a)-1]
		}
		if _, cidr, err := net.ParseCIDR(a); err == nil {
			if cidr.Contains(ip) {
				return true
			}
			continue
		}
		if got := net.ParseIP(a); got != nil && got.Equal(ip) {
			return true
		}
	}
	return false
}

// ValidateURL checks that u is an absolute http(s) URL and, unless allowHTTP is
// true, that it is https. Scheme and host validation run before any connection;
// the IP allow/deny decision is made later by SafeClient at dial time.
func ValidateURL(u string, allowHTTP bool) error {
	parsed, err := url.Parse(u)
	if err != nil {
		return fmt.Errorf("ssrf: bad url: %w", err)
	}
	if parsed.Host == "" {
		return fmt.Errorf("ssrf: url has no host")
	}
	switch parsed.Scheme {
	case "https":
	case "http":
		if !allowHTTP {
			return fmt.Errorf("ssrf: only https is allowed")
		}
	default:
		return fmt.Errorf("ssrf: unsupported scheme %q", parsed.Scheme)
	}
	return nil
}
