package adapter

import (
	"context"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"agenthub/internal/httputil"
	"agenthub/internal/registry"
)

// DefaultProbeTimeout bounds one health probe. A probe runs outside a task, but
// it still has to give up: an endpoint that never answers must not leave a
// request behind forever.
const DefaultProbeTimeout = 10 * time.Second

// nothingMeasured is what a probe answers when the resource offers no address
// the adapter could reach — a stdio MCP server, a CLI with no command, a skill
// with no endpoint. Claiming healthy or unhealthy there would be a guess, and a
// guess is exactly what health stopped being: the record says the only true
// thing, which is that nothing was measured.
const nothingMeasured = registry.HealthUnknown

// probeHTTP makes one real request and translates the answer into a health:
// 2xx is healthy; a refused credential is degraded, because the endpoint
// answered and simply will not serve us; any other answer is unhealthy; and a
// request that never got an answer at all is an error, so the caller records
// unhealthy instead of keeping a value the probe just disproved.
func probeHTTP(ctx context.Context, client *http.Client, method, url string, headers map[string]string, body io.Reader) (registry.Health, error) {
	ctx, cancel := context.WithTimeout(ctx, DefaultProbeTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, url, body)
	if err != nil {
		return "", &httputil.Error{Code: CodeResourceUnreachable}
	}
	for name, value := range headers {
		if strings.TrimSpace(value) != "" {
			req.Header.Set(name, value)
		}
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", &httputil.Error{Code: CodeResourceUnreachable}
	}
	defer func() { _ = resp.Body.Close() }()
	// The body is irrelevant to health, but it has to be drained for the
	// connection to be reusable — bounded, so a chatty endpoint cannot stall it.
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64*1024))
	switch {
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		return registry.HealthHealthy, nil
	case resp.StatusCode == http.StatusUnauthorized, resp.StatusCode == http.StatusForbidden:
		return registry.HealthDegraded, nil
	default:
		return registry.HealthUnhealthy, nil
	}
}

// httpEndpoint returns the address when it is one the adapter could actually
// call, and an empty string otherwise, so a probe never dials a file path or a
// shell command by mistake.
func httpEndpoint(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if !isHTTP(trimmed) {
		return ""
	}
	return strings.TrimRight(trimmed, "/")
}

// endpointOf is the address a connector resolves against: the entry's endpoint,
// when it is one the adapter could actually call.
func endpointOf(e *registry.Entry) string {
	if e == nil {
		return ""
	}
	return httpEndpoint(e.Endpoint)
}

// bearerHeaders carries an environment-variable credential the way the real
// provider does: the entry names the variable and the value is read here.
func bearerHeaders(envName string) map[string]string {
	headers := map[string]string{}
	if envName = strings.TrimSpace(envName); envName != "" {
		if key := strings.TrimSpace(os.Getenv(envName)); key != "" {
			headers["Authorization"] = "Bearer " + key
		}
	}
	return headers
}

// modelAuthHeaders resolves the credential a probe should send: the environment
// variable when one is named, otherwise the stored key when the resource has
// one. Stored-key failures are returned as an error so a probe reports an
// unhealthy credential configuration instead of testing an unauthenticated call.
func modelAuthHeaders(ctx context.Context, cfg *registry.ModelConfig, resourceID string, resolver ModelAPIKeyResolver) (map[string]string, error) {
	if cfg == nil {
		return map[string]string{}, nil
	}
	if strings.TrimSpace(cfg.APIKeyEnv) != "" {
		return bearerHeaders(cfg.APIKeyEnv), nil
	}
	if cfg.APIKeyConfigured {
		key, err := resolveStoredModelAPIKey(ctx, resolver, resourceID)
		if err != nil {
			return nil, err
		}
		return map[string]string{"Authorization": "Bearer " + key}, nil
	}
	return map[string]string{}, nil
}
