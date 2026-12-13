package adapter

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"strings"

	"agenthub/internal/registry"
)

// lookPath is a seam: it keeps the CLI connector free of a direct os/exec import
// so a test can reason about health without the host's PATH, and it is the only
// place in the adapter package that asks where a binary is. Actual execution
// happens in the sandbox package, never here.
func lookPath(name string) (string, error) { return exec.LookPath(name) }

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

// mcpPost is one JSON-RPC request over Streamable HTTP. It is deliberately
// unaware of retries: an MCP call that fails is reported, not repeated, because
// repeating a tool call is a side effect, not a transport concern.
func mcpPost(ctx context.Context, client *http.Client, url string, payload string) ([]byte, error) {
	return mcpPostHeaders(ctx, client, url, payload, nil)
}

// mcpPostHeaders is the credential-aware form. Accept is intentionally JSON
// only: a server that offers SSE responds with a single event when both media
// types are advertised, and the callers here parse a plain JSON-RPC frame.
func mcpPostHeaders(ctx context.Context, client *http.Client, url string, payload string, headers map[string]string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, strings.NewReader(payload))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode/100 != 2 {
		return nil, fmt.Errorf("mcp: status %d", resp.StatusCode)
	}
	return io.ReadAll(io.LimitReader(resp.Body, 2<<20))
}

// mcpHeaders builds the outbound auth header for one MCP record. The token is
// read from the agenthub process environment at call time: only the variable
// name lives in the registry entry, never the secret itself.
func mcpHeaders(entry *registry.Entry) map[string]string {
	if entry == nil || entry.KindConfig == nil || entry.KindConfig.MCP == nil {
		return nil
	}
	cfg := entry.KindConfig.MCP
	if !strings.EqualFold(strings.TrimSpace(cfg.AuthScheme), "bearer") {
		return nil
	}
	name := strings.TrimSpace(cfg.CredentialEnv)
	if name == "" {
		return nil
	}
	token := strings.TrimSpace(os.Getenv(name))
	if token == "" {
		return nil
	}
	return map[string]string{"Authorization": "Bearer " + token}
}
