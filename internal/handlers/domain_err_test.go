package handlers

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"agenthub/internal/a2a"
)

// The hub folds a local failure into an RPC error, keeping the precise code in
// data.code. The console localises that value, so it has to be the one on the
// wire — otherwise every adapter failure reads as resource_unreachable and the
// operator has nothing to act on.
func TestWriteDomainErrPrefersTheCarriedCode(t *testing.T) {
	cases := []struct {
		name       string
		rpcCode    int
		message    string
		data       any
		wantCode   string
		wantStatus int
	}{
		{
			name:       "nothing parked is a 400 with its own code",
			rpcCode:    a2a.CodeTaskNotResumable,
			message:    "task_not_resumable",
			data:       map[string]string{"code": "task_not_resumable"},
			wantCode:   "task_not_resumable",
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "a peer refusal keeps its code and the unreachable status",
			rpcCode:    a2a.CodeResourceUnreachable,
			message:    "a2a_remote_error",
			data:       map[string]string{"code": "a2a_remote_error"},
			wantCode:   "a2a_remote_error",
			wantStatus: http.StatusInternalServerError,
		},
		{
			name:       "a decoded envelope carries map[string]any",
			rpcCode:    a2a.CodeTaskNotCancelable,
			message:    "task_not_cancelable",
			data:       map[string]any{"code": "task_not_cancelable"},
			wantCode:   "task_not_cancelable",
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "no carried code falls back to the message",
			rpcCode:    a2a.CodeTaskNotFound,
			message:    a2a.MsgTaskNotFound,
			data:       nil,
			wantCode:   a2a.MsgTaskNotFound,
			wantStatus: http.StatusNotFound,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rpc := a2a.NewError(tc.rpcCode, tc.message)
			rpc.Data = tc.data
			rec := httptest.NewRecorder()
			writeDomainErr(rec, rpc)
			if rec.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d", rec.Code, tc.wantStatus)
			}
			var body struct {
				Code string `json:"code"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatalf("decode body: %v", err)
			}
			if body.Code != tc.wantCode {
				t.Fatalf("code = %s, want %s", body.Code, tc.wantCode)
			}
		})
	}
}
