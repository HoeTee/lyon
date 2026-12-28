package bootstrap

import (
	"context"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/king-ly01/lyon-core/internal/gateway"
	"github.com/king-ly01/lyon-core/internal/seams"
)

func TestRemoteCloudWake(t *testing.T) {
	var calls atomic.Int32
	ai := gateway.NewInternalAIServer(gateway.InternalAIConfig{
		InternalToken: t.Name(),
		WakeCloud: func(_ context.Context, user, session string) (*seams.Workspace, error) {
			calls.Add(1)
			return &seams.Workspace{WorkspaceID: "cloud", UserID: user, SessionID: session, ExecutionKind: "CLOUD", Status: "RUNNING"}, nil
		},
	})
	defer ai.Close()
	srv := httptest.NewServer(ai.Handler())
	defer srv.Close()
	for _, tc := range []struct{ token, user, session, want string }{
		{"", "u", "s", "cloud wake: HTTP 401"},
		{"wrong", "u", "s", "cloud wake: HTTP 401"},
		{t.Name(), " ", "s", "cloud wake: HTTP 400"},
		{t.Name(), "u", "", "cloud wake: HTTP 400"},
	} {
		_, err := remoteCloudWaker(srv.URL, tc.token)(t.Context(), tc.user, tc.session)
		if err == nil || err.Error() != tc.want || calls.Load() != 0 {
			t.Fatalf("want %s without wake, got %v, calls=%d", tc.want, err, calls.Load())
		}
	}
	ws, err := remoteCloudWaker(srv.URL+"/", t.Name())(t.Context(), "u", "s")
	if err != nil || ws == nil || ws.WorkspaceID != "cloud" || ws.UserID != "u" || ws.SessionID != "s" || ws.Status != "RUNNING" || calls.Load() != 1 {
		t.Fatalf("workspace=%+v err=%v calls=%d", ws, err, calls.Load())
	}
}
