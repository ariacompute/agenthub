package adapter

import (
	"net/http"
	"strings"

	"agenthub/internal/a2a"
	"agenthub/internal/httputil"
)

// Remote A2A errors.
//
// The peer answers a method-level failure with HTTP 200 and a JSON-RPC error
// object, so the status line says nothing: the numeric code is the only thing
// that separates "the task is gone" from "another task still owns that
// context". This client used to collapse every one of them into
// resource_unreachable, which both hid the one case a caller can act on and
// marked a perfectly healthy agent as unhealthy for a refusal that proves it
// answered.
const (
	// CodeA2ARemoteError is a peer error this client has no specific local code
	// for. It is not unreachability: the peer replied, it just refused.
	CodeA2ARemoteError = httputil.Code("a2a_remote_error")
	// CodeA2AInsufficientScope is the peer's 403: the credential this instance
	// holds does not carry the scope the call needs. Naming it separately keeps
	// the operator from reading it as "the resource is down".
	CodeA2AInsufficientScope = httputil.Code("a2a_insufficient_scope")
)

// remoteRPCError maps one A2A JSON-RPC error onto the code agenthub reports.
//
// The numbers follow aria-agent-cloud's contract (docs/adr/0028). -32004 is the
// one collision with agenthub's own vocabulary (unsupported_operation there,
// agent_not_found here), so it is disambiguated by the peer's message rather
// than guessed: a wrong guess would tell an operator a resource is missing when
// the method simply is not supported.
func remoteRPCError(e *a2a.Error) httputil.Code {
	if e == nil {
		return CodeResourceUnreachable
	}
	switch e.Code {
	case a2a.CodeTaskNotFound:
		return httputil.Code("task_not_found")
	case a2a.CodeTaskNotCancelable:
		return httputil.Code("task_not_cancelable")
	case a2a.CodePushNotificationNotSupported:
		return httputil.Code("push_notification_not_supported")
	case a2a.CodeUnsupportedOperation:
		if strings.Contains(strings.ToLower(e.Message), "agent_not_found") {
			return httputil.Code("resource_not_found")
		}
		return CodeA2ARemoteError
	case a2a.CodeInvalidStateTransition:
		return httputil.Code("invalid_state_transition")
	case a2a.CodeResourceNotFound:
		return httputil.Code("resource_not_found")
	case a2a.CodeResourceUnreachable:
		return CodeResourceUnreachable
	case a2a.CodeTaskNotResumable:
		return httputil.Code("task_not_resumable")
	case a2a.CodeUnauthenticated:
		return httputil.Code("unauthenticated")
	case a2a.CodeInvalidParams:
		return httputil.Code("invalid_params")
	case a2a.CodeMethodNotFound:
		return httputil.Code("method_not_found")
	case a2a.CodeParseError, a2a.CodeInvalidRequest, a2a.CodeInternalError:
		return CodeA2ARemoteError
	default:
		return CodeA2ARemoteError
	}
}

// remoteHTTPStatus maps a non-2xx response onto a local code. 401 stays
// unreachable because a session agenthub cannot present is indistinguishable
// from an agent it cannot talk to; 403 is the one status that names a problem
// the operator can fix.
func remoteHTTPStatus(status int) httputil.Code {
	switch status {
	case http.StatusBadRequest:
		// The peer refused the envelope itself: this client built something it
		// could not read, which is a malformed exchange, not an outage.
		return CodeProviderMalformed
	case http.StatusForbidden:
		return CodeA2AInsufficientScope
	case http.StatusNotFound:
		return httputil.Code("resource_not_found")
	default:
		return CodeResourceUnreachable
	}
}
