// Package adapter turns every kind of registered resource into one uniform
// invocation surface.
//
// A connector is real as far as its resource says where to reach it: model talks
// to an OpenAI compatible endpoint (model_openai.go) and can stream frames, agent
// fetches an Agent Card and sends message/send or message/stream (agent.go),
// skill reads its local SKILL.md (skill.go), custom dispatches the call its schema
// declares (custom.go), speech talks to an OpenAI compatible audio endpoint
// (speech_openai.go), and cli / mcp run inside a leased sandbox environment rather
// than in the host process (cli.go, mcp.go). Every connector falls back to its
// deterministic mock when no sandbox, endpoint or manual is wired, so an instance
// with nothing configured stays offline and assertable.
package adapter

import (
	"context"
	"net/http"
	"strings"
	"time"

	"agenthub/internal/a2a"
	"agenthub/internal/httputil"
	"agenthub/internal/registry"
	"agenthub/internal/sandbox"
)

// Machine readable error codes produced by adapters.
const (
	CodeUnknownKind         = httputil.Code("unknown_kind")
	CodeCommandNotAllowed   = httputil.Code("cli_command_not_allowed")
	CodeAdapterTimeout      = httputil.Code("adapter_timeout")
	CodeResourceUnreachable = httputil.Code("resource_unreachable")
)

// Options are the limits every adapter must honour, mock or real.
type Options struct {
	CLITimeout     time.Duration
	CLIAllowlist   []string
	MaxOutputBytes int
	// ModelRouterMode is the instance wide provider mode (AGENTHUB_MODEL_ROUTER_MODE)
	// model entries inherit when they do not name one themselves.
	ModelRouterMode string
	// AgentTimeout bounds one Agent Card fetch plus one message/send.
	AgentTimeout time.Duration
	// Sandbox is the execution environment control plane. When it is nil the
	// adapters keep their original offline behaviour, which is what keeps the
	// pre-sandbox unit tests meaningful: two behaviours, one signature.
	Sandbox *sandbox.Service
	// ModelCredentials resolves a stored, encrypted provider key by resource id.
	// Nil keeps the pre-existing environment-variable-only behaviour.
	ModelCredentials ModelAPIKeyResolver
	// SkillRoot is the optional directory that bounds file:// skill endpoints
	// (AGENTHUB_SKILL_ROOT). Empty keeps the pre-existing trust boundary.
	SkillRoot string
}

// DefaultAgentTimeout applies when no timeout is configured, so a card fetch can
// never hang a task indefinitely. It has to be generous: one A2A call covers the
// card fetch plus a whole agent turn, and a harness that starts a fresh sandbox
// session pays its container spawn plus an initialise handshake (30s cap) before
// the first token. A shorter default turns a real answer into a timeout that
// looks exactly like an agent nobody deployed.
const DefaultAgentTimeout = 300 * time.Second

// StreamSink receives one incremental artifact while a connector is still
// working. A nil sink means "do not stream": the connector answers with a single
// aggregated result, exactly as it did before streaming existed.
type StreamSink func(a2a.Artifact) error

// PeerTask identifies a task this instance left parked on a remote A2A agent.
//
// It travels out with the result so the hub can answer or cancel that exact
// task later. Re-sending the prompt instead (what used to happen) leaves the
// peer's task parked forever, and with a sandboxed runtime a parked task keeps
// its container and its pool slot until someone ends it.
type PeerTask struct {
	ResourceID string `json:"resourceId"`
	Endpoint   string `json:"endpoint"`
	TaskID     string `json:"taskId"`
	ContextID  string `json:"contextId,omitempty"`
}

// PeerClient is the optional half of a Connector that can keep talking to a task
// it left on a remote peer. Only the agent connector implements it: the other
// kinds have no remote task to resume, so the hub type-asserts instead of asking
// every connector to write three empty methods.
type PeerClient interface {
	// ResumePeer answers the parked request and follows the task to its end.
	ResumePeer(ctx context.Context, peer PeerTask, answer string) (InvokeResult, error)
	// CancelPeer ends the peer's task. A task the peer already finished is not
	// an error: the desired end state is reached either way.
	CancelPeer(ctx context.Context, peer PeerTask) error
	// PollPeer reads the task once, for a caller that timed out waiting.
	PollPeer(ctx context.Context, peer PeerTask) (InvokeResult, string, error)
}

// InvokeRequest is one call to a registered resource.
type InvokeRequest struct {
	ResourceID string
	Entry      registry.Entry
	Prompt     string
	Parts      []a2a.Part
	Metadata   map[string]string
	Command    string
	Args       []string
	// Tool and ToolArgs name an explicit MCP call. Empty Tool keeps the legacy
	// shape ("first allowlisted tool with {"query": prompt}"). Only the MCP
	// connector reads these fields; other kinds ignore them.
	Tool     string
	ToolArgs map[string]any
	// OwnerID is who the execution is billed to and who may see the resulting
	// lease. Empty means anonymous, which deliberately never reuses a lease.
	OwnerID string
	// Scope is the lease reuse key: the router's ticket id when the call came
	// through a ticket, otherwise the conversation id.
	Scope string
	// Stream, when non-nil, asks the connector to deliver partial output as it
	// is produced. The final result still carries the aggregate, so a caller
	// that ignores the sink sees the pre-streaming behaviour unchanged.
	Stream StreamSink
	// PeerContext is the remote agent's contextId to send with this call. The
	// hub resolves it from the mapping it learned on an earlier turn; empty
	// means "start a new context", which is what the peer does with no id.
	PeerContext string
	// Distribution is what the target agent may use: the mcp servers and skill
	// manuals bound to it. Only the agent connector reads it, and only to put it
	// in the message metadata; every other kind ignores the field, so a nil value
	// keeps the behaviour of a call made before bindings existed.
	Distribution *registry.Distribution
}

// streamChunk builds one appendable artifact for a streamed answer. Every chunk
// shares an artifact id, so a consumer can concatenate them in index order, and
// LastChunk stays false: the aggregate artifact in InvokeResult is the one that
// closes the run and lands in the task record.
func streamChunk(name string, index int, part a2a.Part, kv ...string) a2a.Artifact {
	appendChunk, last := true, false
	return a2a.Artifact{
		ArtifactID: name + "-stream",
		Name:       name,
		Parts:      []a2a.Part{part},
		Index:      index,
		Append:     &appendChunk,
		LastChunk:  &last,
		Metadata:   meta(kv...),
	}
}

// InvokeResult is the structured outcome of one call.
type InvokeResult struct {
	Text          string
	Parts         []a2a.Part
	Artifacts     []a2a.Artifact
	RequiresInput bool
	Prompt        string
	// Peer is set when the answer came from a remote A2A task that parked: the
	// hub persists it so a resume answers that task instead of starting one.
	Peer *PeerTask
	// PeerContext is the conversation the peer assigned this turn. It is set on
	// every remote answer, parked or not, because the hub has to remember it to
	// continue that conversation on the next turn instead of paying a cold
	// start for a new one.
	PeerContext string
}

// Connector is implemented once per resource kind.
type Connector interface {
	Kind() registry.Kind
	Invoke(ctx context.Context, req InvokeRequest) (InvokeResult, error)
	Health(ctx context.Context, e *registry.Entry) (registry.Health, error)
}

// ToolLister is the optional half of a connector that can enumerate its tools.
// Only MCP implements it today; callers type-assert instead of forcing every
// kind to answer a question it cannot.
type ToolLister interface {
	ListTools(ctx context.Context, e *registry.Entry) ([]map[string]any, error)
}

// For resolves the connector matching an entry's kind.
func For(e *registry.Entry, opts Options) (Connector, error) {
	if e == nil {
		return nil, &httputil.Error{Code: CodeUnknownKind}
	}
	switch e.Kind {
	case registry.KindModel:
		// A model resource carries its own provider chain: offline mock by
		// default, a real router with fallbacks when configured that way.
		mode := defaultMode(opts)
		return &modelConnector{
			router:      newModelRouterFor(e, mode, opts.ModelCredentials),
			defaultMode: mode,
			credentials: opts.ModelCredentials,
			resourceID:  e.ID,
		}, nil
	case registry.KindAgent:
		// An entry that publishes an Agent Card is called for real; one that does
		// not has no endpoint to speak to and stays on the offline mock.
		timeout := opts.AgentTimeout
		if timeout <= 0 {
			timeout = DefaultAgentTimeout
		}
		cardURL, credentialEnv := "", ""
		var egress []string
		if e.KindConfig != nil && e.KindConfig.Agent != nil {
			cardURL = strings.TrimSpace(e.KindConfig.Agent.CardURL)
			credentialEnv = strings.TrimSpace(e.KindConfig.Agent.CredentialEnv)
			egress = e.KindConfig.Agent.EgressAllowlist
			// One agent may legitimately take far longer than another (a local
			// mock answers at once, a sandboxed harness pays a cold start), so
			// the resource can tighten or extend the instance default.
			if e.KindConfig.Agent.TimeoutMS > 0 {
				timeout = time.Duration(e.KindConfig.Agent.TimeoutMS) * time.Millisecond
			}
		}
		return &agentConnector{
			cardURL:       cardURL,
			client:        &http.Client{Timeout: timeout},
			timeout:       timeout,
			credentialEnv: credentialEnv,
			egress:        egress,
		}, nil
	case registry.KindMCP:
		return &mcpConnector{sandbox: opts.Sandbox}, nil
	case registry.KindSkill:
		conn := newSkillConnector()
		conn.root = opts.SkillRoot
		return conn, nil
	case registry.KindCLI:
		return &cliConnector{opts: opts}, nil
	case registry.KindCustom:
		return newCustomConnector(), nil
	default:
		return nil, &httputil.Error{Code: CodeUnknownKind}
	}
}
