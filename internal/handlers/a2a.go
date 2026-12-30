package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"

	"agenthub/internal/a2a"
	"agenthub/internal/audit"
	"agenthub/internal/config"
	"agenthub/internal/httputil"
	"agenthub/internal/hub"
	"agenthub/internal/registry"
)

// canonicalMethod is a2a.Canonical behind a variable only so a test can drive
// the dispatcher's fallback for a method the protocol layer knows but this
// switch does not — the state a future method name passes through before its
// case is added. Production never replaces it.
var canonicalMethod = a2a.Canonical

// a2aMaxBodyBytes is the JSON-RPC wire cap shared with inline attachment
// limits and the console's sendBody guard.
const a2aMaxBodyBytes = 1 << 20

// errMissingParams marks a request with no params object.
var errMissingParams = errors.New("missing_params")

// handleAgentCard serves A2A discovery at the well-known path. Discovery stays
// open to anonymous peers, but it advertises only the resources the caller may
// read: a resource granted to one group is not published to the world.
func (d Deps) handleAgentCard(w http.ResponseWriter, r *http.Request) {
	entries := d.visibleEntries(r, d.Reg.Snapshot())
	byKind, _ := countsOf(entries)
	card := registry.AgentCardOf(entries, byKind, len(entries), baseURL(r), config.Version, config.ProtocolVersion)
	httputil.WriteJSON(w, http.StatusOK, card)
}

// handleJSONRPC is the single A2A entry point.
func (d Deps) handleJSONRPC(w http.ResponseWriter, r *http.Request) {
	var req a2a.Request
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, a2aMaxBodyBytes))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			// A body over the wire cap is a size error, not a syntax error:
			// answer 413 file_too_large so direct API callers get the same
			// machine code the console produces before sending (v31-N2).
			rpcErr := a2a.NewError(a2a.CodeInvalidParams, string(httputil.CodeFileTooLarge))
			rpcErr.Data = map[string]string{"code": string(httputil.CodeFileTooLarge)}
			httputil.WriteJSON(w, http.StatusRequestEntityTooLarge, a2a.NewErrorResponse(nil, rpcErr))
			return
		}
		a2a.WriteRPCError(w, nil, a2a.NewError(a2a.CodeParseError, a2a.MsgParseError))
		return
	}
	if req.JSONRPC != a2a.JSONRPCVersion {
		a2a.WriteRPCError(w, req.ID, a2a.NewError(a2a.CodeInvalidRequest, a2a.MsgInvalidRequest))
		return
	}
	method, ok := canonicalMethod(req.Method, d.Cfg.LegacyMethods)
	if !ok {
		if tr := audit.FromContext(r.Context()); tr != nil {
			tr.NoteAction(req.Method)
			tr.NoteError(a2a.MsgMethodNotFound)
		}
		a2a.WriteRPCError(w, req.ID, a2a.NewError(a2a.CodeMethodNotFound, a2a.MsgMethodNotFound))
		return
	}
	// The audit action of a data plane call is the A2A method, not the HTTP
	// path: every call arrives as POST /a2a, so the path alone says nothing
	// about what was asked.
	if tr := audit.FromContext(r.Context()); tr != nil {
		tr.NoteAction(method)
		tr.NoteReadOnly(method == a2a.MethodTasksGet || method == a2a.MethodPushGet)
	}

	switch method {
	case a2a.MethodMessageSend:
		var params a2a.MessageSendParams
		if err := decodeParams(req.Params, &params); err != nil {
			a2a.WriteRPCError(w, req.ID, a2a.NewError(a2a.CodeInvalidParams, a2a.MsgInvalidParams))
			return
		}
		if !d.mayInvoke(r, &params) {
			a2a.WriteRPCError(w, req.ID, a2a.NewError(a2a.CodeResourceNotFound, a2a.MsgResourceNotFound))
			return
		}
		d.enrichA2AMessage(r.Context(), &params)
		base, err := d.attachmentContext(r.Context(), r, params.Message.Parts)
		if err != nil {
			a2a.WriteRPCErr(w, req.ID, attachmentRPCError(err))
			return
		}
		// The row is filed under the task Send returns, never under
		// message.taskId. That field is the caller's own string and nothing
		// validates who owns the number: a peer that declared somebody else's
		// task and then failed before a task was minted would file its call on
		// that task's row, and the operations service joins session events on
		// exactly this key. Send hands the task back on the failure path too, so
		// a refused call is still filed under the task it created.
		task, err := d.Hub.Send(d.abilitiesFrom(base, r, params), params)
		noteTask(r, task)
		if err != nil {
			a2a.WriteRPCErr(w, req.ID, err)
			return
		}
		a2a.WriteResult(w, req.ID, task)

	case a2a.MethodMessageStream:
		var params a2a.MessageSendParams
		if err := decodeParams(req.Params, &params); err != nil {
			a2a.WriteRPCError(w, req.ID, a2a.NewError(a2a.CodeInvalidParams, a2a.MsgInvalidParams))
			return
		}
		if !d.mayInvoke(r, &params) {
			streamRPCError(w, req.ID, a2a.NewError(a2a.CodeResourceNotFound, a2a.MsgResourceNotFound))
			return
		}
		d.enrichA2AMessage(r.Context(), &params)
		// Same rule as message/send: the number comes from the task the hub
		// resolved, never from the caller's message.taskId.
		d.streamTask(w, r, req.ID, params)

	case a2a.MethodTasksGet:
		var params a2a.TaskQueryParams
		if err := decodeParams(req.Params, &params); err != nil {
			a2a.WriteRPCError(w, req.ID, a2a.NewError(a2a.CodeInvalidParams, a2a.MsgInvalidParams))
			return
		}
		if !d.requireCaller(w, req.ID, r) {
			return
		}
		// Stamped before the call: a task that is already gone still gets its
		// number on the row, so "asked for task X and was refused" stays usable.
		taskID := params.ResolveTaskID()
		noteTaskID(r, taskID)
		task, err := d.Hub.Get(r.Context(), taskID, params.HistoryLength)
		if err != nil {
			a2a.WriteRPCErr(w, req.ID, err)
			return
		}
		a2a.WriteResult(w, req.ID, task)

	case a2a.MethodTasksCancel:
		var params a2a.TaskQueryParams
		if err := decodeParams(req.Params, &params); err != nil {
			a2a.WriteRPCError(w, req.ID, a2a.NewError(a2a.CodeInvalidParams, a2a.MsgInvalidParams))
			return
		}
		if !d.requireCaller(w, req.ID, r) {
			return
		}
		taskID := params.ResolveTaskID()
		noteTaskID(r, taskID)
		task, err := d.Hub.Cancel(r.Context(), taskID)
		if err != nil {
			a2a.WriteRPCErr(w, req.ID, err)
			return
		}
		a2a.WriteResult(w, req.ID, task)

	case a2a.MethodTasksResume:
		var params a2a.TaskResumeParams
		if err := decodeParams(req.Params, &params); err != nil {
			a2a.WriteRPCError(w, req.ID, a2a.NewError(a2a.CodeInvalidParams, a2a.MsgInvalidParams))
			return
		}
		if !d.requireCaller(w, req.ID, r) {
			return
		}
		params.ID = params.ResolveTaskID()
		noteTaskID(r, params.ID)
		base, err := d.attachmentContext(r.Context(), r, params.Message.Parts)
		if err != nil {
			a2a.WriteRPCErr(w, req.ID, attachmentRPCError(err))
			return
		}
		task, err := d.Hub.Resume(base, params)
		if err != nil {
			a2a.WriteRPCErr(w, req.ID, err)
			return
		}
		a2a.WriteResult(w, req.ID, task)

	case a2a.MethodPushSet:
		var params a2a.TaskPushNotificationConfigParams
		if err := decodeParams(req.Params, &params); err != nil {
			a2a.WriteRPCError(w, req.ID, a2a.NewError(a2a.CodeInvalidParams, a2a.MsgInvalidParams))
			return
		}
		if !d.requireCaller(w, req.ID, r) {
			return
		}
		noteTaskID(r, params.ResolveTaskID())
		cfg, err := d.Hub.SetPush(r.Context(), params)
		if err != nil {
			a2a.WriteRPCErr(w, req.ID, err)
			return
		}
		a2a.WriteResult(w, req.ID, cfg)

	case a2a.MethodPushGet:
		// Same params shape as pushNotification/set, so `id` and `taskId` are
		// both accepted here too (evaluation 6.4).
		var params a2a.TaskPushNotificationConfigParams
		if err := decodeParams(req.Params, &params); err != nil {
			a2a.WriteRPCError(w, req.ID, a2a.NewError(a2a.CodeInvalidParams, a2a.MsgInvalidParams))
			return
		}
		if !d.requireCaller(w, req.ID, r) {
			return
		}
		noteTaskID(r, params.ResolveTaskID())
		cfg, err := d.Hub.GetPush(r.Context(), params.ResolveTaskID())
		if err != nil {
			a2a.WriteRPCErr(w, req.ID, err)
			return
		}
		a2a.WriteResult(w, req.ID, cfg)

	default:
		a2a.WriteRPCError(w, req.ID, a2a.NewError(a2a.CodeUnsupportedOperation, a2a.MsgUnsupportedOperation))
	}
}

// abilities resolves the agent this message will reach and attaches the package
// it is entitled to read.
//
// Order matters: this runs after mayInvoke, so the target has already been
// authorized, and the package itself is filtered by visibleEntries — an agent
// never learns about a record its caller could not see. Failures are swallowed
// on purpose: a conversation that would otherwise succeed must not fail because
// one bound skill could not be rendered, and the agent simply keeps the
// abilities it already had.
// mcpCallContext carries an explicit MCP tool name and arguments from the
// caller's metadata to the connector. Only correctly shaped values are used;
// a malformed call falls back to the legacy prompt-shaped invocation and is
// never allowed to override the resource chosen by mayInvoke.
func mcpCallContext(ctx context.Context, meta map[string]any) context.Context {
	tool, _ := meta["mcpTool"].(string)
	if strings.TrimSpace(tool) == "" {
		return ctx
	}
	args, _ := meta["mcpArgs"].(map[string]any)
	return hub.WithMCPCall(ctx, tool, args)
}

func (d Deps) abilities(r *http.Request, params a2a.MessageSendParams) context.Context {
	return d.abilitiesFrom(r.Context(), r, params)
}

func (d Deps) abilitiesFrom(base context.Context, r *http.Request, params a2a.MessageSendParams) context.Context {
	ctx := mcpCallContext(base, params.Metadata)
	if d.Hub == nil || d.Reg == nil {
		return ctx
	}
	entry, err := d.Hub.ResolveResource(params)
	if err != nil || entry == nil {
		return ctx
	}
	// A target that cannot carry bindings is refused by the renderer, and that
	// refusal is the whole answer: a model, mcp or cli record simply has no
	// package to attach. Rendering is also where the visibility filter runs, so
	// the package never names a record this caller could not see.
	dist, err := d.distributionOf(r, entry)
	if err != nil {
		if d.Log != nil {
			d.Log.Debug("handler: ability package unavailable", "resource", entry.ID, "error", err)
		}
		return ctx
	}
	// WithDistribution ignores an empty package, so a reference-free agent sends
	// exactly the message it sent before this feature existed.
	return hub.WithDistribution(ctx, dist)
}

// mayInvoke decides whether the caller may run the resource this message will
// reach.
//
// The A2A data plane stays reachable without a session — a peer agent must be
// able to send its first task — but only a published record is invocable by an
// anonymous peer, and a restricted one needs a grant. The resource is always
// resolved, even when the request names none: the hub's kind fallback used to
// pick an entry the caller never selected, which is how an unnamed request could
// land on somebody else's private agent. Resolving first and refusing when
// nothing resolves closes that path.
func (d Deps) mayInvoke(r *http.Request, params *a2a.MessageSendParams) bool {
	id := resourceIDOf(params.Metadata)
	kind := ""
	if id == "" {
		entry, err := d.Hub.ResolveResource(*params)
		if err != nil || entry == nil {
			noteRefusal(r, a2a.MsgResourceNotFound)
			return false
		}
		id, kind = entry.ID, string(entry.Kind)
	} else if d.Reg != nil {
		if entry, ok := d.Reg.Get(id); ok {
			kind = string(entry.Kind)
		}
	}
	if tr := audit.FromContext(r.Context()); tr != nil {
		tr.NoteResource(id, kind)
	}
	if !d.canAccess(r, id, false) {
		noteRefusal(r, "forbidden")
		return false
	}
	return true
}

// noteRefusal marks the audit event as a refusal, so the console can separate
// "somebody tried and was turned away" from "the call failed".
func noteRefusal(r *http.Request, code string) {
	if tr := audit.FromContext(r.Context()); tr != nil {
		tr.NoteError(code)
	}
}

// requireCaller rejects an anonymous caller for a method that acts on one
// existing task. message/send stays open; anything that reads, cancels, resumes
// or repoints a task belongs to somebody.
func (d Deps) requireCaller(w http.ResponseWriter, id any, r *http.Request) bool {
	if PrincipalFrom(r) != nil {
		return true
	}
	a2a.WriteRPCError(w, id, a2a.NewError(a2a.CodeUnauthenticated, a2a.MsgUnauthenticated))
	return false
}

// resourceIDOf reads the resource selector out of message metadata, accepting
// the same three spellings the hub resolves.
func resourceIDOf(metadata map[string]any) string {
	for _, key := range []string{"resourceId", "resource_id", "resource"} {
		if v, ok := metadata[key].(string); ok && strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// enrichA2AMessage prepends the target agent's bound persona corpus to the text
// a peer sent.
//
// Only a message with exactly one text part is rewritten: a file part or a
// multi-part message stays untouched, because dropping or duplicating a part
// would change what the peer actually sent. The message id, context id and
// metadata are preserved; the corpus is context for this run only.
func (d Deps) enrichA2AMessage(ctx context.Context, params *a2a.MessageSendParams) {
	id := resourceIDOf(params.Metadata)
	if id == "" {
		return
	}
	idx := -1
	for i := range params.Message.Parts {
		if params.Message.Parts[i].Type != a2a.PartTypeText {
			continue
		}
		if idx >= 0 {
			return
		}
		idx = i
	}
	if idx < 0 {
		return
	}
	text := strings.TrimSpace(params.Message.Parts[idx].Text)
	if text == "" {
		return
	}
	enriched := d.personaKnowledge(ctx, []string{id}, text)
	if enriched == text {
		return
	}
	params.Message.Parts[idx].Text = enriched
}

// streamTask answers message/stream with an SSE body where every frame is a
// JSON-RPC response carrying one A2A event. There is no sentinel frame: the run
// ends with the terminal (or input-required) status update.
func (d Deps) streamTask(w http.ResponseWriter, r *http.Request, id any, params a2a.MessageSendParams) {
	flusher, ok := httputil.Stream(w)
	if !ok {
		httputil.WriteError(w, http.StatusInternalServerError, httputil.CodeInternal)
		return
	}
	emit := func(event string, payload any) error {
		return httputil.WriteSSE(w, flusher, event, a2a.NewResponse(id, payload))
	}
	base, err := d.attachmentContext(r.Context(), r, params.Message.Parts)
	if err != nil {
		if writeErr := httputil.WriteSSE(w, flusher, "error", a2a.NewErrorResponse(id, attachmentRPCError(err))); writeErr != nil {
			slog.Debug("handlers: write stream error frame", "error", writeErr)
		}
		return
	}
	// Stream returns the task on the failure path too, so a run that dies
	// mid-stream is still filed under the number of the task it was running.
	task, err := d.Hub.Stream(d.abilitiesFrom(base, r, params), params, emit)
	noteTask(r, task)
	if err != nil {
		rpcErr, isRPC := err.(*a2a.Error)
		if !isRPC {
			rpcErr = a2a.NewError(a2a.CodeInternalError, a2a.MsgInternalError)
		}
		if writeErr := httputil.WriteSSE(w, flusher, "error", a2a.NewErrorResponse(id, rpcErr)); writeErr != nil {
			slog.Debug("handlers: write stream error frame", "error", writeErr)
		}
	}
}

// streamRPCError answers a streaming request that is refused before the run
// starts — an unauthorized resource, for instance. It writes the same `error`
// frame streamTask writes for a failure mid-run, so a client only has to
// understand one shape no matter when the refusal happened.
func streamRPCError(w http.ResponseWriter, id any, rpcErr *a2a.Error) {
	flusher, ok := httputil.Stream(w)
	if !ok {
		httputil.WriteError(w, http.StatusInternalServerError, httputil.CodeInternal)
		return
	}
	if err := httputil.WriteSSE(w, flusher, "error", a2a.NewErrorResponse(id, rpcErr)); err != nil {
		slog.Debug("handlers: write stream error frame", "error", err)
	}
}

// handleA2AStream is a console helper: it replays the broker events of an
// existing task as plain SSE frames (no JSON-RPC envelope).
func (d Deps) handleA2AStream(w http.ResponseWriter, r *http.Request) {
	d.streamTaskEvents(w, r)
}

func decodeParams(raw json.RawMessage, dst any) error {
	if len(raw) == 0 {
		return errMissingParams
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	return nil
}

// noteTask files the audit row under the task the call created or reached.
// The operations service joins the Agent's session events on that number, so
// it has to be on the same row as the call itself.
func noteTask(r *http.Request, task *a2a.Task) {
	if task == nil {
		return
	}
	noteTaskID(r, task.ID)
}

// noteTaskID is the string form, used by the task-scoped methods: their params
// name the task outright and the id is stamped before the hub call so even a
// refused follow-up leaves the requested number on the row. An empty id is a
// no-op rather than an erase. message/send and message/stream deliberately do
// not use it — their number must be one the hub resolved, because an
// unvalidated caller-supplied id is a join key anybody could point at somebody
// else's task.
func noteTaskID(r *http.Request, taskID string) {
	if taskID == "" {
		return
	}
	if tr := audit.FromContext(r.Context()); tr != nil {
		tr.NoteTask(taskID)
	}
}
