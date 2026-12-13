package hub

import (
	"context"
	"strings"

	"agenthub/internal/registry"
)

// distributionKey carries the ability package of the agent a call is about to
// reach.
//
// It travels on the context rather than on MessageSendParams because params is
// decoded from the caller's JSON: anything a client can put there can be
// forged, and a forged package would let one caller feed arbitrary mcp servers
// to somebody else's agent. The handler resolves the package after authorizing
// the call and attaches it here, which is the same channel identity and the
// audit trace already use.
type distributionKey struct{}

// WithDistribution attaches the package the target agent should receive.
// A nil or empty package leaves the context untouched: the connector then sends
// exactly what it sent before this feature existed.
func WithDistribution(ctx context.Context, dist *registry.Distribution) context.Context {
	if dist == nil || dist.Empty() {
		return ctx
	}
	return context.WithValue(ctx, distributionKey{}, dist)
}

// distributionFrom reads the package attached by the HTTP boundary.
func distributionFrom(ctx context.Context) *registry.Distribution {
	dist, _ := ctx.Value(distributionKey{}).(*registry.Distribution)
	return dist
}

// MCPCall is one explicit tool call attached by the HTTP boundary. Like the
// ability package it travels on the context: the resource selector is resolved
// and authorized before a connector ever sees the requested tool.
type MCPCall struct {
	Tool string
	Args map[string]any
}

type mcpCallKey struct{}

// WithMCPCall attaches an explicit MCP tool call. An empty tool name leaves the
// context untouched, which preserves the legacy "first allowlisted tool" path.
func WithMCPCall(ctx context.Context, tool string, args map[string]any) context.Context {
	if strings.TrimSpace(tool) == "" {
		return ctx
	}
	return context.WithValue(ctx, mcpCallKey{}, &MCPCall{Tool: tool, Args: args})
}

// mcpCallFrom reads the call attached by the handler.
func mcpCallFrom(ctx context.Context) *MCPCall {
	call, _ := ctx.Value(mcpCallKey{}).(*MCPCall)
	return call
}
