package clientip

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func request(remote string, xff ...string) *http.Request {
	req := httptest.NewRequest(http.MethodGet, "/api/x", nil)
	req.RemoteAddr = remote
	for _, value := range xff {
		req.Header.Add("X-Forwarded-For", value)
	}
	return req
}

func TestDefaultIgnoresForwardedFor(t *testing.T) {
	r := Default()
	if r == nil {
		t.Fatal("Default returned nil")
	}
	req := request("203.0.113.9:1234", "127.0.0.1")
	if got := r.Resolve(req); got != "203.0.113.9" {
		t.Fatalf("default resolve = %q, want the socket peer", got)
	}
	req = request("unix-socket", "198.51.100.7")
	if got := r.Resolve(req); got != "unix-socket" {
		t.Fatalf("portless resolve = %q", got)
	}
	if got := (&Resolver{}).Resolve(nil); got != "" {
		t.Fatalf("nil request = %q", got)
	}
}

func TestNilReceiverTrustsNobody(t *testing.T) {
	// The nil guard lives at the Resolve entry, not in trusts(); a nil receiver
	// must resolve to the socket peer instead of panicking on len(r.trusted).
	var r *Resolver
	req := request("203.0.113.9:1234", "127.0.0.1")
	if got := r.Resolve(req); got != "203.0.113.9" {
		t.Fatalf("nil receiver resolve = %q, want the socket peer", got)
	}
}

func TestTrustedProxyWalksChainFromTheRight(t *testing.T) {
	r, err := New([]string{"127.0.0.1", "10.0.0.0/8", "::1"})
	if err != nil {
		t.Fatalf("new resolver: %v", err)
	}

	// The proxy overwrote the header with the real client.
	if got := r.Resolve(request("127.0.0.1:9000", "198.51.100.7")); got != "198.51.100.7" {
		t.Fatalf("overwritten header = %q", got)
	}
	// The proxy appended its own hop: the rightmost untrusted address is the
	// real client, not the caller-supplied leftmost value.
	if got := r.Resolve(request("127.0.0.1:9000", "203.0.113.9, 198.51.100.7")); got != "198.51.100.7" {
		t.Fatalf("appended chain = %q, want the rightmost untrusted hop", got)
	}
	// A chain of trusted proxies still resolves to the client to their left.
	if got := r.Resolve(request("10.0.0.2:9000", "203.0.113.9, 10.0.0.3")); got != "203.0.113.9" {
		t.Fatalf("trusted chain = %q", got)
	}
	// Everyone in the header is trusted: fall back to the leftmost entry.
	if got := r.Resolve(request("127.0.0.1:9000", "10.0.0.3, 10.0.0.2")); got != "10.0.0.3" {
		t.Fatalf("all-trusted chain = %q", got)
	}
	// No header at all keeps the peer.
	if got := r.Resolve(request("127.0.0.1:9000")); got != "127.0.0.1" {
		t.Fatalf("missing header = %q", got)
	}
}

func TestUntrustedPeerCannotSpoofForwardedFor(t *testing.T) {
	r, err := New([]string{"10.0.0.1"})
	if err != nil {
		t.Fatalf("new resolver: %v", err)
	}
	req := request("203.0.113.9:1234", "127.0.0.1")
	if got := r.Resolve(req); got != "203.0.113.9" {
		t.Fatalf("untrusted peer = %q, want its socket address", got)
	}
	req = request("not-an-ip:1234", "127.0.0.1")
	if got := r.Resolve(req); got != "not-an-ip" {
		t.Fatalf("unparseable peer = %q", got)
	}
	// A trusted proxy that sends a malformed header must not create a new bucket.
	req = request("10.0.0.1:1234", "not-an-ip, ")
	if got := r.Resolve(req); got != "10.0.0.1" {
		t.Fatalf("empty malformed header = %q, want the peer", got)
	}
	// A non-empty malformed rightmost hop takes the other fallback arm.
	req = request("10.0.0.1:1234", "198.51.100.7, not-an-ip")
	if got := r.Resolve(req); got != "10.0.0.1" {
		t.Fatalf("invalid hop header = %q, want the peer", got)
	}
}

func TestNewRejectsMalformedProxyEntries(t *testing.T) {
	for _, entries := range [][]string{{"proxy.local"}, {"10.0.0.0/33"}, {"not-an-ip/8"}} {
		if _, err := New(entries); err == nil {
			t.Fatalf("New(%v) succeeded, want an error", entries)
		}
	}
	if r, err := New([]string{" ", "127.0.0.1", "[::1]", "10.0.0.0/8"}); err != nil || len(r.trusted) != 3 {
		t.Fatalf("New with blanks = %v, %v", r, err)
	}
}
