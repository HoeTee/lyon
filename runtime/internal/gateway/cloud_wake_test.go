package gateway_test

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/king-ly01/lyon-core/api/proto/handsv1"
	"github.com/king-ly01/lyon-core/internal/seams"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
)

type cloudRecorder struct {
	seams.WorkspaceProvisioner
	calls chan seams.WorkspaceSpec
}

func (*cloudRecorder) Kind() string { return "k8s-pod" }
func (c *cloudRecorder) EnsureRunning(_ context.Context, spec seams.WorkspaceSpec) (seams.WorkspaceEndpoint, error) {
	c.calls <- spec
	return seams.WorkspaceEndpoint{WorkspaceID: spec.WorkspaceID, Status: "CREATING"}, nil
}

func TestCloudAutoWakeAndOnlineStatus(t *testing.T) {
	ctx := context.Background()
	cloud := &cloudRecorder{calls: make(chan seams.WorkspaceSpec, 8)}
	env := newTestEnvWithCloud(t, cloud)
	tokens := map[string]bool{}
	checkWake := func(sid, wid string) string {
		t.Helper()
		select {
		case spec := <-cloud.calls:
			if spec.UserID != "u_alice" || spec.SessionID != sid || spec.WorkspaceID != wid || spec.PairToken == "" || tokens[spec.PairToken] {
				t.Fatal("wrong cloud binding or missing/reused token")
			}
			tokens[spec.PairToken] = true
			return spec.PairToken
		default:
			t.Fatal("no provisioning call")
		}
		return ""
	}
	create := func(kind string, wake bool) seams.Session {
		t.Helper()
		resp, raw := doJSON(t, http.MethodPost, env.pubURL+"/v1/sessions", env.humanToken, map[string]any{"execution_kind": kind, "wake_cloud": wake})
		var got struct {
			Session   seams.Session   `json:"session"`
			Workspace seams.Workspace `json:"workspace"`
		}
		if resp.StatusCode != 201 || json.Unmarshal(raw, &got) != nil || got.Workspace.ExecutionKind != kind || got.Session.DefaultWorkspaceID != got.Workspace.WorkspaceID {
			t.Fatalf("create: %d %s", resp.StatusCode, raw)
		}
		stored, err := env.repo.GetSession(ctx, "u_alice", got.Session.SessionID)
		if err != nil || stored.CloudWorkspaceID == "" || stored.CloudWorkspaceID != got.Session.CloudWorkspaceID || stored.DefaultWorkspaceID != got.Session.DefaultWorkspaceID {
			t.Fatalf("session links: %+v %v", stored, err)
		}
		return *stored
	}
	first := create("CLOUD", false)
	wid := first.CloudWorkspaceID
	token := checkWake(first.SessionID, wid)
	computer, err := env.repo.GetUserComputer(ctx, "u_alice")
	if err != nil || computer.CloudWorkspaceID != wid || first.DefaultWorkspaceID != wid {
		t.Fatalf("account binding: %+v %v", computer, err)
	}
	local := create("LOCAL", false)
	if local.CloudWorkspaceID != wid || local.DefaultWorkspaceID == wid || len(cloud.calls) != 0 {
		t.Fatal("local session should link without waking")
	}
	dual := create("LOCAL", true)
	checkWake(dual.SessionID, wid)
	if dual.CloudWorkspaceID != wid || dual.DefaultWorkspaceID == wid {
		t.Fatal("wake replaced local default")
	}
	events, err := env.repo.ListSessionFeed(ctx, "u_alice", dual.SessionID, 0, 10)
	if err != nil || len(events) != 2 || events[1].Kind != "workspace.status" {
		t.Fatalf("wake feed: %+v %v", events, err)
	}
	again := create("CLOUD", false)
	checkWake(again.SessionID, wid)
	if again.DefaultWorkspaceID != wid || again.CloudWorkspaceID != wid {
		t.Fatal("cloud session created another workspace")
	}

	conn, err := grpc.NewClient(env.cp.TunnelGRPCAddr(), grpc.WithTransportCredentials(insecure.NewCredentials()), grpc.WithDefaultCallOptions(handsv1.CallOptionForceCodec()))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	stream, err := handsv1.NewWorkspaceTunnelClient(conn).Connect(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := stream.Send(&handsv1.DaemonFrame{Hello: &handsv1.Hello{WorkspaceID: wid, Mode: "CLOUD", PairToken: token}}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		ws, err := env.repo.GetWorkspace(ctx, "u_alice", wid)
		if err == nil && ws.Status == "RUNNING" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("cloud tunnel did not connect")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := env.repo.UpdateWorkspaceStatus(ctx, wid, "OFFLINE"); err != nil {
		t.Fatal(err)
	}
	resp, raw := doJSON(t, http.MethodGet, env.pubURL+"/v1/workspaces/"+wid, env.humanToken, nil)
	var ws seams.Workspace
	if resp.StatusCode != 200 || json.Unmarshal(raw, &ws) != nil || ws.Status != "RUNNING" || ws.WorkspaceID != wid {
		t.Fatalf("online GET: %d %s", resp.StatusCode, raw)
	}
	persisted, err := env.repo.GetWorkspace(ctx, "u_alice", wid)
	if err != nil || persisted.Status != "RUNNING" {
		t.Fatalf("GET failed to repair status: %+v %v", persisted, err)
	}
	resp, raw = doJSON(t, http.MethodPost, env.pubURL+"/v1/me/computer/wake", env.humanToken, map[string]string{"session_id": local.SessionID})
	ws = seams.Workspace{}
	if resp.StatusCode != 200 || json.Unmarshal(raw, &ws) != nil || ws.Status != "RUNNING" || ws.WorkspaceID != wid {
		t.Fatalf("online wake: %d %s", resp.StatusCode, raw)
	}
	checkWake(local.SessionID, wid)
}
