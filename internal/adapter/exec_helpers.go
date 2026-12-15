package adapter

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"strings"

	"agenthub/internal/netutil"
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

// mcpMediaTypes is the Accept pair the MCP Streamable HTTP specification
// requires of a client: a server may answer a request either with a plain
// JSON-RPC body or with a text/event-stream whose `data:` frames carry the same
// message. Both are advertised, and both are read below — a client that lists
// only application/json breaks against a compliant server that streams.
const mcpMediaTypes = "application/json, text/event-stream"

// mcpFrameLimit is the body budget for one MCP reply, whichever media type the
// server chose. The JSON arm and the event-stream arm must agree: a server must
// not get a larger answer through simply by switching from application/json to
// text/event-stream (evaluation v12-N1). Both arms also report an over-budget
// reply the same way — as errStreamTooLarge — so a caller can tell "the server
// advertises no tools" from "the reply was truncated" (evaluation v14-N1).
const mcpFrameLimit = 2 << 20

// mcpClientLimit leaves one byte above mcpFrameLimit so ReadLimited sees an
// oversized reply itself and returns errStreamTooLarge. The transport cap is a
// backstop, not the primary decision point.
const mcpClientLimit = mcpFrameLimit + 1

// readBounded reads at most limit bytes from r. A body that would exceed the
// budget is reported as errStreamTooLarge instead of being silently truncated:
// the JSON arm of mcpReadFrame must fail the same way the SSE arm does
// (evaluation v14-N1).
func readBounded(r io.Reader, limit int64) ([]byte, error) {
	buf, err := netutil.ReadLimited(r, limit)
	if err != nil {
		if netutil.IsBodyTooLarge(err) {
			return nil, errStreamTooLarge
		}
		return nil, err
	}
	return buf, nil
}

// mcpPostHeaders is the credential-aware form of mcpPost.
func mcpPostHeaders(ctx context.Context, client *http.Client, url string, payload string, headers map[string]string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, strings.NewReader(payload))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", mcpMediaTypes)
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
	return mcpReadFrame(resp)
}

// mcpReadFrame returns the JSON-RPC message a Streamable HTTP server answered
// with, whichever of the two media types it chose.
//
// A JSON body is the frame verbatim. An event stream is read event by event
// until a frame that is a JSON-RPC *response*, and then abandoned: the
// specification lets a server keep the stream open for notifications, so reading
// it to EOF would hang the call, and the stream may legitimately carry
// notifications before the answer. The reader is the one the model and agent
// connectors share, so all three understand the same dialect (comments as
// keep-alives, multi-line data joined with newlines, an incomplete final frame
// still delivered).
func mcpReadFrame(resp *http.Response) ([]byte, error) {
	if !strings.Contains(strings.ToLower(resp.Header.Get("Content-Type")), "text/event-stream") {
		return readBounded(resp.Body, mcpFrameLimit)
	}
	dec := newSSEDecoderLimit(resp.Body, mcpFrameLimit)
	for {
		_, data, ok, err := dec.Next()
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, fmt.Errorf("mcp: the event stream carried no JSON-RPC frame")
		}
		if frame, isResponse := mcpResponseFrame(data); isResponse {
			return frame, nil
		}
	}
}

// mcpResponseFrame accepts one event payload as the answer to our request: a
// JSON object carrying both an `id` and a `result` or `error`. A notification
// (no id) and a terminal sentinel are both skipped rather than read as a reply.
func mcpResponseFrame(data string) ([]byte, bool) {
	frame := strings.TrimSpace(data)
	if !strings.HasPrefix(frame, "{") {
		return nil, false
	}
	var envelope map[string]json.RawMessage
	if err := json.Unmarshal([]byte(frame), &envelope); err != nil {
		return nil, false
	}
	if _, hasID := envelope["id"]; !hasID {
		return nil, false
	}
	if _, hasResult := envelope["result"]; hasResult {
		return []byte(frame), true
	}
	_, hasError := envelope["error"]
	return []byte(frame), hasError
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
