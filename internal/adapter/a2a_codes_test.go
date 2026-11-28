package adapter

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"agenthub/internal/a2a"
	"agenthub/internal/httputil"
	"agenthub/internal/registry"
)

func plannerEntry() registry.Entry {
	return registry.Entry{Kind: registry.KindAgent, Name: "planner"}
}

// The peer answers method-level failures with HTTP 200, so the numeric code is
// the only signal. These cases pin the mapping that replaced the single
// resource_unreachable answer: the distinction is what a caller acts on, and
// what keeps a healthy agent from being marked unhealthy.
func TestRemoteRPCErrorMapsEveryCodeThePeerUses(t *testing.T) {
	cases := []struct {
		name string
		code int
		msg  string
		want string
	}{
		{"task gone", a2a.CodeTaskNotFound, "task_not_found", "task_not_found"},
		{"already finished", a2a.CodeTaskNotCancelable, "task_not_cancelable", "task_not_cancelable"},
		{"push off", a2a.CodePushNotificationNotSupported, "push_notification_not_supported", "push_notification_not_supported"},
		// -32004 collides with agenthub's own unsupported_operation; the peer's
		// meaning is disambiguated by its message.
		{"peer agent missing", a2a.CodeUnsupportedOperation, "agent_not_found", "resource_not_found"},
		{"peer method unsupported", a2a.CodeUnsupportedOperation, "unsupported_operation", "a2a_remote_error"},
		{"context busy", a2a.CodeInvalidStateTransition, "invalid_state_transition", "invalid_state_transition"},
		{"resource unknown", a2a.CodeResourceNotFound, "resource_not_found", "resource_not_found"},
		{"peer says unreachable", a2a.CodeResourceUnreachable, "resource_unreachable", "resource_unreachable"},
		{"nothing parked", a2a.CodeTaskNotResumable, "task_not_resumable", "task_not_resumable"},
		{"no session", a2a.CodeUnauthenticated, "unauthenticated", "unauthenticated"},
		{"bad params", a2a.CodeInvalidParams, "invalid_params", "invalid_params"},
		{"method missing", a2a.CodeMethodNotFound, "method_not_found", "method_not_found"},
		{"protocol failure", a2a.CodeInternalError, "internal_error", "a2a_remote_error"},
		{"unmapped", -32000, "no", "a2a_remote_error"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := remoteRPCError(&a2a.Error{Code: tc.code, Message: tc.msg})
			if string(got) != tc.want {
				t.Fatalf("remoteRPCError(%d, %q) = %s, want %s", tc.code, tc.msg, got, tc.want)
			}
		})
	}
	if got := string(remoteRPCError(nil)); got != string(CodeResourceUnreachable) {
		t.Fatalf("nil error = %s, want unreachable", got)
	}
}

func TestRemoteHTTPStatusNamesTheRefusals(t *testing.T) {
	cases := []struct {
		status int
		want   string
	}{
		{http.StatusBadRequest, string(CodeProviderMalformed)},
		{http.StatusUnauthorized, string(CodeResourceUnreachable)},
		{http.StatusForbidden, string(CodeA2AInsufficientScope)},
		{http.StatusNotFound, "resource_not_found"},
		{http.StatusInternalServerError, string(CodeResourceUnreachable)},
		{http.StatusBadGateway, string(CodeResourceUnreachable)},
	}
	for _, tc := range cases {
		if got := string(remoteHTTPStatus(tc.status)); got != tc.want {
			t.Fatalf("remoteHTTPStatus(%d) = %s, want %s", tc.status, got, tc.want)
		}
	}
}

func TestAgentInvokeSurfacesThePeersOwnCode(t *testing.T) {
	server, _ := scriptedAgentServer(t, `{"jsonrpc":"2.0","id":"agenthub-1","error":{"code":-32005,"message":"invalid_state_transition"}}`)
	_, err := agentFor(t, server.URL+"/.well-known/agent-card.json").Invoke(context.Background(), InvokeRequest{Entry: plannerEntry()})
	if code := adapterCode(t, err); code != httputil.Code("invalid_state_transition") {
		t.Fatalf("code = %s, want the peer's own invalid_state_transition", code)
	}
}

func TestAgentCardScopeRefusalIsNotUnreachable(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"error":{"code":"insufficient_scope"}}`))
	}))
	t.Cleanup(server.Close)

	_, err := agentFor(t, server.URL+"/.well-known/agent-card.json").Invoke(context.Background(), InvokeRequest{Entry: plannerEntry()})
	if code := adapterCode(t, err); code != CodeA2AInsufficientScope {
		t.Fatalf("code = %s, want the key's missing scope", code)
	}
}
