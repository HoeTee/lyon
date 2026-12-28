package core

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/king-ly01/lyon-core/api/proto/handsv1"
	"github.com/king-ly01/lyon-core/internal/middleware"
	"github.com/king-ly01/lyon-core/internal/seams"
)

func (b *Brain) execDesktop(ctx context.Context, req *middleware.ToolReq) (*middleware.ToolResp, error) {
	tc := getToolExecCtx(ctx)
	bot := tc.botID()
	if bot == "" {
		bot = "default"
	}
	if req.ExecutionKind != "CLOUD" || req.WorkspaceID == "" || tc == nil || tc.activeRun == nil {
		return workspaceOfflineNotDispatchedResponse(), nil
	}
	if _, ro := b.resolveThreadMount(ctx, req.WorkspaceID, req.ThreadID); ro {
		return &middleware.ToolResp{IsError: true, ErrorCode: "READ_ONLY_MOUNT", Output: "Desktop unavailable on read-only mounts"}, nil
	}
	r := &handsv1.DesktopReq{BotID: bot, Op: "screenshot"}
	if req.ToolName == "desktop_action" {
		var a struct{ Action, Reason string }
		if json.Unmarshal(req.ArgsJSON, &a) != nil {
			return nil, errors.New("invalid desktop action")
		}
		if a.Action == "request_takeover" {
			reason := strings.TrimSpace(a.Reason)
			if reason == "" || len(reason) > 512 {
				return &middleware.ToolResp{IsError: true, ErrorCode: "INVALID_ARGS", Output: "A short reason is required"}, nil
			}
			return b.parkProposal(ctx, req, "DESKTOP_TAKEOVER", "Take control: "+reason, map[string]any{"workspace_id": req.WorkspaceID, "bot_id": bot, "reason": reason})
		}
		r.Op = "action"
		r.Args = req.ArgsJSON
	}
	if b.ExecHost == nil {
		return workspaceOfflineNotDispatchedResponse(), nil
	}
	f := &handsv1.HostFrame{WorkspaceID: req.WorkspaceID, ThreadID: req.ThreadID, StepID: req.StepID, Priority: handsv1.PriorityNormal, Desktop: r}
	if req.LeaseGuard != nil {
		f.LeaseEpoch = req.LeaseGuard.LeaseEpoch
	}
	res, err := b.ExecHost.Call(ctx, req.WorkspaceID, f)
	if err != nil {
		if errors.Is(err, seams.ErrWorkspaceOfflinePreDispatch) {
			return workspaceOfflineNotDispatchedResponse(), nil
		}
		if !req.Idempotent && ambiguousHostFailure(ctx, err) {
			return nil, fmt.Errorf("%w: %v", middleware.ErrStepOutcomeUnknown, err)
		}
		return nil, err
	}
	if res == nil || res.Status != "COMPLETED" {
		return &middleware.ToolResp{IsError: true, ErrorCode: "DESKTOP_UNAVAILABLE", Output: "Desktop operation failed"}, nil
	}
	if r.Op == "screenshot" {
		var data []byte
		if json.Unmarshal(res.PayloadJSON, &data) != nil {
			return nil, errors.New("invalid screenshot")
		}
		mime := http.DetectContentType(data)
		if mime != "image/jpeg" && mime != "image/png" {
			return nil, errors.New("invalid screenshot type")
		}
		image := "data:" + mime + ";base64," + base64.StdEncoding.EncodeToString(data)
		tc.activeRun.screenshot.Store(&image)
	}
	return &middleware.ToolResp{Output: "Desktop operation completed"}, nil
}
