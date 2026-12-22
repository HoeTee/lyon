package core

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/king-ly01/lyon-core/internal/seams"
)

func TestPolicyEvalExecSafeLocalCompoundCommands(t *testing.T) {
	pe := NewPolicyEngine(nil, nil)
	ctx := context.Background()

	cases := []struct {
		name string
		cmd  string
		want seams.PolicyDecision
	}{
		{
			name: "single go test",
			cmd:  "go test -race ./...",
			want: seams.PolicyAllow,
		},
		{
			name: "compound gofmt vet test",
			cmd:  "gofmt -l . && go vet ./... && go test -race -v ./...",
			want: seams.PolicyAllow,
		},
		{
			name: "piped git status",
			cmd:  "git status --short | head -n 20",
			want: seams.PolicyAllow,
		},
		{
			name: "compound with git push asks",
			cmd:  "go test ./... && git push origin main",
			want: seams.PolicyAsk,
		},
		{
			name: "output redirection asks",
			cmd:  "echo hello > out.txt",
			want: seams.PolicyAsk,
		},
		{
			name: "subshell asks",
			cmd:  "go test $(whoami)",
			want: seams.PolicyAsk,
		},
		{
			name: "backtick asks",
			cmd:  "echo `id`",
			want: seams.PolicyAsk,
		},
		{
			name: "sed in-place edit asks",
			cmd:  "sed -i 's/a/b/g' main.go",
			want: seams.PolicyAsk,
		},
		{
			name: "background operator asks",
			cmd:  "go test ./... & rm -f foo",
			want: seams.PolicyAsk,
		},
		{
			name: "catastrophic denied",
			cmd:  "rm -rf /",
			want: seams.PolicyDeny,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rawArgs, _ := json.Marshal(map[string]string{"command": tc.cmd})
			got, err := pe.Evaluate(ctx, seams.PolicyEvalReq{
				ToolName:      "exec",
				ArgsJSON:      rawArgs,
				ExecutionKind: "LOCAL",
				ThreadKind:    "BOT_PRIMARY",
			})
			if err != nil {
				t.Fatalf("Evaluate error: %v", err)
			}
			if got != tc.want {
				t.Fatalf("cmd=%q: got %s, want %s", tc.cmd, got, tc.want)
			}
		})
	}
}

type fakePolicyRepo struct {
	seams.Repository
	resolved     []seams.UserInboxItem
	interactions map[string]*seams.Interaction
}

func (f *fakePolicyRepo) ListUserInboxItems(ctx context.Context, userID, status string) ([]seams.UserInboxItem, error) {
	if status == "RESOLVED" {
		return f.resolved, nil
	}
	return nil, nil
}

func (f *fakePolicyRepo) GetInteraction(ctx context.Context, interactionID string) (*seams.Interaction, error) {
	if it, ok := f.interactions[interactionID]; ok {
		return it, nil
	}
	return nil, seams.ErrNotFound
}

func (f *fakePolicyRepo) HasSessionAlwaysAllow(ctx context.Context, userID, sessionID, botID, workspaceID, toolName string) (bool, error) {
	for _, it := range f.resolved {
		if it.UserID != userID || it.SessionID != sessionID || it.Kind != "APPROVAL" || it.Status != "RESOLVED" {
			continue
		}
		var payload struct {
			InteractionID string `json:"interaction_id"`
			ToolName      string `json:"tool_name"`
			BotID         string `json:"bot_id"`
			WorkspaceID   string `json:"workspace_id"`
		}
		if json.Unmarshal(it.PayloadJSON, &payload) != nil {
			continue
		}
		if !strings.EqualFold(payload.ToolName, toolName) || payload.InteractionID == "" {
			continue
		}
		inter, ok := f.interactions[payload.InteractionID]
		if !ok || inter == nil {
			continue
		}
		effBot := payload.BotID
		if effBot == "" {
			effBot = it.BotID
		}
		if effBot != botID || payload.WorkspaceID != workspaceID {
			continue
		}
		var res struct {
			Decision string `json:"decision"`
		}
		if json.Unmarshal(inter.DecisionJSON, &res) == nil &&
			strings.EqualFold(strings.TrimSpace(res.Decision), "ALWAYS_ALLOW_IN_SESSION") {
			return true, nil
		}
	}
	return false, nil
}

func TestPolicyAlwaysAllowInSession(t *testing.T) {
	repo := &fakePolicyRepo{
		resolved: []seams.UserInboxItem{
			{
				ItemID:      "inb_1",
				UserID:      "u_1",
				SessionID:   "s_1",
				Kind:        "APPROVAL",
				Status:      "RESOLVED",
				PayloadJSON: json.RawMessage(`{"interaction_id":"int_1","tool_name":"exec"}`),
			},
		},
		interactions: map[string]*seams.Interaction{
			"int_1": {
				InteractionID: "int_1",
				DecisionJSON:  json.RawMessage(`{"decision":"ALWAYS_ALLOW_IN_SESSION"}`),
			},
		},
	}
	pe := NewPolicyEngine(repo, nil)
	ctx := context.Background()

	// Same session: non-safe exec is now allowed
	rawArgs, _ := json.Marshal(map[string]string{"command": "git commit -m test"})
	dec, err := pe.Evaluate(ctx, seams.PolicyEvalReq{
		UserID: "u_1", SessionID: "s_1", ToolName: "exec",
		ArgsJSON: rawArgs, ExecutionKind: "LOCAL", ThreadKind: "BOT_MAIN",
	})
	if err != nil || dec != seams.PolicyAllow {
		t.Fatalf("expected PolicyAllow with ALWAYS_ALLOW_IN_SESSION, got %s (err=%v)", dec, err)
	}

	// Different session: still asks
	dec, err = pe.Evaluate(ctx, seams.PolicyEvalReq{
		UserID: "u_1", SessionID: "s_other", ToolName: "exec",
		ArgsJSON: rawArgs, ExecutionKind: "LOCAL", ThreadKind: "BOT_MAIN",
	})
	if err != nil || dec != seams.PolicyAsk {
		t.Fatalf("expected PolicyAsk in other session, got %s (err=%v)", dec, err)
	}

	// Catastrophic command: STILL denied even with ALWAYS_ALLOW_IN_SESSION!
	catArgs, _ := json.Marshal(map[string]string{"command": "rm -rf /"})
	dec, err = pe.Evaluate(ctx, seams.PolicyEvalReq{
		UserID: "u_1", SessionID: "s_1", ToolName: "exec",
		ArgsJSON: catArgs, ExecutionKind: "LOCAL", ThreadKind: "BOT_MAIN",
	})
	if err != nil || dec != seams.PolicyDeny {
		t.Fatalf("expected PolicyDeny for catastrophic cmd even with ALWAYS_ALLOW_IN_SESSION, got %s (err=%v)", dec, err)
	}
}
