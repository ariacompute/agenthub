package handlers

import (
	"net/http"
	"runtime/debug"

	"agenthub/internal/audit"
	"agenthub/internal/clientip"
	"agenthub/internal/config"
	"agenthub/internal/middleware"
)

// Wrap layers the security middleware over the router. It is applied only at
// process startup (see cmd/agenthub-server), not inside Register, so unit tests
// that call Register directly stay fast and deterministic and are not throttled
// or rejected by the guards.
//
// Order, outermost first:
//
//	Audit → Recover → SecurityHeaders → CSRF → RateLimit → routes
//
// Audit is outermost so that a panic, a CSRF rejection and a rate limit refusal
// are all recorded: "who tried what and was refused" is the most useful half of
// a trail. Recover runs inside it, so a panic is turned into a 500 before the
// recorder observes the status.
func Wrap(h http.Handler, cfg *config.Config) http.Handler {
	return WrapWithAudit(h, cfg, nil)
}

// NewClientIPResolver builds the trusted-proxy resolver from config. A bad
// TrustedProxies value is rejected at config-load time, so a parse failure here
// falls back to trusting nobody rather than failing the request path.
func NewClientIPResolver(cfg *config.Config) *clientip.Resolver {
	resolver := clientip.Default()
	if cfg != nil {
		if parsed, err := clientip.New(cfg.TrustedProxies); err == nil {
			resolver = parsed
		}
	}
	return resolver
}

// WrapWithAudit is Wrap with the audit trail attached. It builds its own
// resolver; callers that also hand a resolver to Deps should use
// WrapWithAuditResolver so both share one parsed instance.
func WrapWithAudit(h http.Handler, cfg *config.Config, sink audit.Sink) http.Handler {
	return WrapWithAuditResolver(h, cfg, NewClientIPResolver(cfg), sink)
}

// WrapWithAuditResolver is WrapWithAudit with an explicit shared resolver.
func WrapWithAuditResolver(h http.Handler, cfg *config.Config, resolver *clientip.Resolver, sink audit.Sink) http.Handler {
	limiter := middleware.NewLimiter()
	chain := middleware.SecurityHeaders(cfg.Env)(h)
	chain = middleware.CSRFWithResolver(chain, resolver)
	chain = middleware.RateLimitWithResolver(chain, limiter, isAuthPath, resolver)
	chain = recoverPanic(chain)
	if sink != nil {
		chain = audit.TapWithResolver(sink, resolver, chain)
	}
	return chain
}

// isAuthPath reports whether path is one of the identity endpoints, which get a
// tight per-IP rate ceiling (see middleware.RateLimit).
func isAuthPath(path string) bool {
	const authPrefix = "/api/auth/"
	return len(path) >= len(authPrefix) && path[:len(authPrefix)] == authPrefix
}

// recoverPanic converts an unexpected panic into a clean JSON error instead of
// letting the net/http default handler dump a stack trace to the client.
func recoverPanic(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if rec := recover(); rec != nil {
				debug.PrintStack()
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = w.Write([]byte(`{"code":"internal_error"}`))
			}
		}()
		next.ServeHTTP(w, r)
	})
}
