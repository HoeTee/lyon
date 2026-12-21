package core

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/king-ly01/lyon-core/api/proto/handsv1"
	"github.com/king-ly01/lyon-core/internal/middleware"
	"github.com/king-ly01/lyon-core/internal/plugins/mcpclient"
	"github.com/king-ly01/lyon-core/internal/seams"
	"github.com/king-ly01/lyon-core/pkg/redact"
)

// --- M2: First-class `artifact_read` & `exec_pty` tools ---

func (b *Brain) execArtifactRead(ctx context.Context, req *middleware.ToolReq) (*middleware.ToolResp, error) {
	var a struct {
		ArtifactID string `json:"artifact_id"`
		OffsetLine int    `json:"offset_line"`
		LimitLines int    `json:"limit_lines"`
		Query      string `json:"query"`
	}
	if err := json.Unmarshal(req.ArgsJSON, &a); err != nil || strings.TrimSpace(a.ArtifactID) == "" {
		return &middleware.ToolResp{IsError: true, ErrorCode: "INVALID_ARGS", Output: "artifact_id is required"}, nil
	}
	if a.OffsetLine < 1 {
		a.OffsetLine = 1
	}
	if a.LimitLines <= 0 {
		a.LimitLines = 200
	}
	if a.LimitLines > 1000 {
		a.LimitLines = 1000
	}
	art, err := b.Repo.GetArtifact(ctx, req.UserID, strings.TrimSpace(a.ArtifactID))
	if err != nil {
		return &middleware.ToolResp{IsError: true, ErrorCode: "ARTIFACT_NOT_FOUND", Output: err.Error()}, nil
	}
	raw, err := getArtifactObject(ctx, b.Artifacts, req.UserID, art.OSSKey)
	if err != nil {
		return &middleware.ToolResp{IsError: true, ErrorCode: "ARTIFACT_READ_ERROR", Output: err.Error()}, nil
	}
	text := redact.Text(string(raw))
	allLines := strings.Split(text, "\n")
	totalLines := len(allLines)

	var selected []string
	hasMore := false
	q := strings.ToLower(strings.TrimSpace(a.Query))
	if q != "" {
		matched := 0
		for i, ln := range allLines {
			if strings.Contains(strings.ToLower(ln), q) {
				matched++
				if matched < a.OffsetLine {
					continue
				}
				if len(selected) >= a.LimitLines {
					hasMore = true
					break
				}
				selected = append(selected, fmt.Sprintf("L%d: %s", i+1, ln))
			}
		}
	} else {
		startIdx := a.OffsetLine - 1
		if startIdx < totalLines {
			endIdx := startIdx + a.LimitLines
			if endIdx > totalLines {
				endIdx = totalLines
			} else if endIdx < totalLines {
				hasMore = true
			}
			for i := startIdx; i < endIdx; i++ {
				selected = append(selected, fmt.Sprintf("L%d: %s", i+1, allLines[i]))
			}
		}
	}

	payload, _ := json.Marshal(map[string]any{
		"artifact_id":    art.ArtifactID,
		"filename":       art.Filename,
		"kind":           art.Kind,
		"total_bytes":    len(raw),
		"total_lines":    totalLines,
		"offset_line":    a.OffsetLine,
		"returned_lines": len(selected),
		"has_more":       hasMore,
		"content":        strings.Join(selected, "\n"),
	})
	return &middleware.ToolResp{Output: string(payload), Data: payload}, nil
}

func (b *Brain) execPtyTool(ctx context.Context, req *middleware.ToolReq) (*middleware.ToolResp, error) {
	if b.ExecHost == nil || req.WorkspaceID == "" {
		return &middleware.ToolResp{IsError: true, ErrorCode: "WORKSPACE_OFFLINE", Output: "workspace offline"}, nil
	}
	var a struct {
		Op           string `json:"op"` // poll | write | resize | kill
		Handle       string `json:"handle"`
		TerminalID   string `json:"terminal_id"`
		Input        string `json:"input"`
		OutputOffset uint64 `json:"output_offset"`
		Cols         uint32 `json:"cols"`
		Rows         uint32 `json:"rows"`
	}
	if err := json.Unmarshal(req.ArgsJSON, &a); err != nil {
		return &middleware.ToolResp{IsError: true, ErrorCode: "INVALID_ARGS", Output: "invalid JSON args"}, nil
	}
	handle := cmp.Or(strings.TrimSpace(a.Handle), strings.TrimSpace(a.TerminalID))
	if handle == "" {
		return &middleware.ToolResp{IsError: true, ErrorCode: "INVALID_ARGS", Output: "handle (or terminal_id) is required"}, nil
	}
	op := strings.ToLower(strings.TrimSpace(a.Op))
	if op == "" {
		op = "poll"
	}
	var epoch int64
	if req.LeaseGuard != nil {
		epoch = req.LeaseGuard.LeaseEpoch
	}
	frame := &handsv1.HostFrame{
		StepID:      req.StepID,
		ThreadID:    req.ThreadID,
		LeaseEpoch:  epoch,
		WorkspaceID: req.WorkspaceID,
	}
	switch op {
	case "poll", "attach":
		frame.Exec = &handsv1.ExecRequest{
			Op:           handsv1.ExecOpPtyAttach,
			TerminalID:   handle,
			OutputOffset: a.OutputOffset,
		}
	case "write":
		frame.Exec = &handsv1.ExecRequest{
			Op:         handsv1.ExecOpPtyWrite,
			TerminalID: handle,
			StdinData:  []byte(a.Input),
		}
	case "resize":
		frame.Exec = &handsv1.ExecRequest{
			Op:         handsv1.ExecOpPtyResize,
			TerminalID: handle,
			Cols:       a.Cols,
			Rows:       a.Rows,
		}
	case "kill":
		frame.Cancel = &handsv1.CancelRequest{
			TargetThreadID: req.ThreadID,
			TargetStepID:   handle,
			Reason:         "exec_pty kill",
		}
	default:
		return &middleware.ToolResp{IsError: true, ErrorCode: "INVALID_ARGS", Output: fmt.Sprintf("unsupported exec_pty op %q (use poll|write|resize|kill)", op)}, nil
	}
	res, err := b.ExecHost.Call(ctx, req.WorkspaceID, frame)
	if err != nil {
		return nil, err
	}
	if res == nil {
		return &middleware.ToolResp{Output: `{"status":"COMPLETED"}`}, nil
	}
	out := formatDaemonResult(res)
	if res.ErrorCode != "" || res.Status == "FAILED" {
		return &middleware.ToolResp{IsError: true, ErrorCode: res.ErrorCode, Output: out, Data: res.PayloadJSON}, nil
	}
	return &middleware.ToolResp{Output: out, Data: res.PayloadJSON, ArtifactID: res.ArtifactID}, nil
}

// --- M5: Three-Layer Effective Skills + `skill_load` / `skill_propose` ---

type EffectiveSkill struct {
	Skill seams.Skill
	Mode  string // ATTACHED | PINNED_ALWAYS
}

func skillAllowsEnv(envs []string, env string) bool {
	if len(envs) == 0 || env == "" {
		return true
	}
	upperEnv := strings.ToUpper(strings.TrimSpace(env))
	for _, e := range envs {
		ue := strings.ToUpper(strings.TrimSpace(e))
		if ue == upperEnv || ue == "ALL" || ue == "AUTO" || strings.Contains(upperEnv, ue) {
			return true
		}
	}
	return false
}

// EffectiveSkills computes the exact M5 formula:
// { s in ActiveSkills(user) | env in s.environments && ((s.default_global && binding != DISABLED) || binding in {ATTACHED, PINNED_ALWAYS}) }.
func (b *Brain) EffectiveSkills(ctx context.Context, userID, botID, env string) []EffectiveSkill {
	if b.Repo == nil {
		return nil
	}
	skills, err := b.Repo.ListSkills(ctx, userID)
	if err != nil || len(skills) == 0 {
		return nil
	}
	bindingBySkill := map[string]seams.BotSkillBinding{}
	if botID != "" {
		if bindings, bErr := b.Repo.ListBotSkillBindings(ctx, userID, botID); bErr == nil {
			for _, bind := range bindings {
				bindingBySkill[bind.SkillID] = bind
			}
		}
	}
	var out []EffectiveSkill
	for _, sk := range skills {
		if !sk.Enabled {
			continue
		}
		if sk.Status != "" && sk.Status != "ACTIVE" {
			continue
		}
		if sk.OwnerUserID != "" && sk.OwnerUserID != userID {
			continue
		}
		if !skillAllowsEnv(sk.Environments, env) {
			continue
		}
		bind, hasBind := bindingBySkill[sk.SkillID]
		if hasBind {
			mode := strings.ToUpper(strings.TrimSpace(bind.Mode))
			if mode == "DISABLED" {
				continue
			}
			if mode == "ATTACHED" || mode == "PINNED_ALWAYS" {
				out = append(out, EffectiveSkill{Skill: sk, Mode: mode})
				continue
			}
		}
		if sk.DefaultGlobal {
			out = append(out, EffectiveSkill{Skill: sk, Mode: "ATTACHED"})
		}
	}
	return out
}

func (b *Brain) execSkillLoad(ctx context.Context, req *middleware.ToolReq) (*middleware.ToolResp, error) {
	var a struct {
		SlugOrName string `json:"slug_or_name"`
		Slug       string `json:"slug"`
		Name       string `json:"name"`
		SkillID    string `json:"skill_id"`
	}
	if err := json.Unmarshal(req.ArgsJSON, &a); err != nil {
		return invalidBrainArgs("expected JSON object")
	}
	lookup := cmp.Or(strings.TrimSpace(a.SlugOrName), strings.TrimSpace(a.SkillID), strings.TrimSpace(a.Slug), strings.TrimSpace(a.Name))
	if lookup == "" {
		return invalidBrainArgs("slug_or_name (or skill_id / name) is required")
	}
	sk, err := b.Repo.GetSkill(ctx, req.UserID, lookup)
	if err != nil {
		return &middleware.ToolResp{IsError: true, ErrorCode: "SKILL_NOT_FOUND", Output: fmt.Sprintf("skill %q not found", lookup)}, nil
	}
	if !sk.Enabled || (sk.Status != "" && sk.Status != "ACTIVE") {
		return &middleware.ToolResp{IsError: true, ErrorCode: "SKILL_INACTIVE", Output: fmt.Sprintf("skill %q is not active (status=%s)", lookup, sk.Status)}, nil
	}
	// Check bot-level DISABLED override
	if botID := getToolExecCtx(ctx).botID(); botID != "" {
		if bindings, bErr := b.Repo.ListBotSkillBindings(ctx, req.UserID, botID); bErr == nil {
			for _, bind := range bindings {
				if bind.SkillID == sk.SkillID && strings.EqualFold(bind.Mode, "DISABLED") {
					return &middleware.ToolResp{IsError: true, ErrorCode: "SKILL_DISABLED", Output: fmt.Sprintf("skill %q is disabled for this bot", sk.Slug)}, nil
				}
			}
		}
	}
	content := sk.BodyMD
	if strings.TrimSpace(content) == "" {
		content = cmp.Or(sk.Description, sk.Summary)
		if sk.ArtifactURI != "" && !strings.HasPrefix(sk.ArtifactURI, "inline://") {
			if raw, rErr := getArtifactObject(ctx, b.Artifacts, req.UserID, sk.ArtifactURI); rErr == nil && len(raw) > 0 {
				content = string(raw)
			}
		}
	}
	res := map[string]any{
		"skill":    sk,
		"skill_id": sk.SkillID,
		"slug":     sk.Slug,
		"content":  content,
	}
	if sk.PackageID != "" {
		pkgDir := "$LYON_PKGS_DIR/" + sk.PackageID
		res["package_id"] = sk.PackageID
		res["package_dir"] = pkgDir
		if sk.LocalRelPath != "" {
			res["local_rel_path"] = sk.LocalRelPath
		}
		hint := fmt.Sprintf("\n\n<!-- package_context: package_id=%s dir=%s (fallback: /var/lib/ws-daemon/pkgs/%s)", sk.PackageID, pkgDir, sk.PackageID)
		if sk.LocalRelPath != "" {
			hint += fmt.Sprintf(" local_rel_path=%s", sk.LocalRelPath)
		}
		hint += " -->"
		res["content"] = content + hint
	}
	return brainResult(res, nil)
}

func (b *Brain) execSkillPropose(ctx context.Context, req *middleware.ToolReq) (*middleware.ToolResp, error) {
	var a struct {
		Name        string `json:"name"`
		Description string `json:"description"`
		BodyMD      string `json:"body_md"`
		Scope       string `json:"scope"` // GLOBAL | BOT
	}
	if err := json.Unmarshal(req.ArgsJSON, &a); err != nil {
		return invalidBrainArgs("expected JSON object")
	}
	if strings.TrimSpace(a.Name) == "" || strings.TrimSpace(a.BodyMD) == "" {
		return invalidBrainArgs("name and body_md are required")
	}
	botID := getToolExecCtx(ctx).botID()
	scope := strings.ToUpper(cmp.Or(strings.TrimSpace(a.Scope), "BOT"))
	saved, rev, err := b.Repo.UpsertSkill(ctx, seams.Skill{
		OwnerUserID:   req.UserID,
		Name:          strings.TrimSpace(a.Name),
		Description:   strings.TrimSpace(a.Description),
		Summary:       strings.TrimSpace(a.Description),
		BodyMD:        a.BodyMD,
		DefaultGlobal: scope == "GLOBAL",
		Source:        "BOT_DRAFT",
		Status:        "DRAFT",
		Enabled:       false,
	}, "BOT", botID)
	if err != nil {
		return nil, err
	}
	return b.parkProposal(ctx, req, "SKILL_CREATE_PROPOSAL", "Approve new skill: "+saved.Name, map[string]any{
		"skill_id":    saved.SkillID,
		"slug":        saved.Slug,
		"name":        saved.Name,
		"description": saved.Description,
		"scope":       scope,
		"bot_id":      botID,
		"revision":    rev,
	})
}

// --- M6: Three-Dimensional Effective MCP Servers & Placement Router ---

type EffectiveMCPServer struct {
	Server             seams.MCPServer
	EffectivePlacement string // CLOUD_GATEWAY | CLOUD_WORKSPACE | LOCAL_DAEMON
	DisabledTools      map[string]bool
	ToolPermissions    map[string]string // tool_name -> ALLOW | ASK | DENY
	Tools              []seams.MCPToolCacheEntry
}

func resolveCoreMCPPlacement(transport, placement, endpointURL string) string {
	t := strings.ToUpper(strings.TrimSpace(transport))
	p := strings.ToUpper(strings.TrimSpace(placement))
	if t == "STDIO" {
		if p == "CLOUD_WORKSPACE" {
			return "CLOUD_WORKSPACE"
		}
		return "LOCAL_DAEMON"
	}
	if mcpclient.IsLocalhostURL(endpointURL) {
		if p == "CLOUD_WORKSPACE" {
			return "CLOUD_WORKSPACE"
		}
		return "LOCAL_DAEMON"
	}
	if p != "" && p != "AUTO" {
		return p
	}
	return "CLOUD_GATEWAY"
}

func (b *Brain) EffectiveMCPServers(ctx context.Context, userID, botID string) []EffectiveMCPServer {
	if b.Repo == nil {
		return nil
	}
	servers, err := b.Repo.ListMCPServers(ctx, userID)
	if err != nil || len(servers) == 0 {
		return nil
	}
	bindingsByServer := map[string]seams.BotMCPBinding{}
	if botID != "" {
		if binds, bErr := b.Repo.ListBotMCPBindings(ctx, userID, botID); bErr == nil {
			for _, bind := range binds {
				bindingsByServer[bind.ServerID] = bind
			}
		}
	}
	cachedAll, _ := b.Repo.ListMCPToolCache(ctx, userID, "")
	cacheByServer := map[string][]seams.MCPToolCacheEntry{}
	for _, t := range cachedAll {
		cacheByServer[t.ServerID] = append(cacheByServer[t.ServerID], t)
	}

	var out []EffectiveMCPServer
	for _, srv := range servers {
		if !srv.Enabled {
			continue
		}
		bind, hasBind := bindingsByServer[srv.ServerID]
		if hasBind && !bind.Enabled {
			continue
		}
		if !hasBind && strings.EqualFold(srv.ScopeDefault, "OPT_IN") {
			continue
		}
		placement := srv.Placement
		if hasBind && strings.TrimSpace(bind.PlacementOverride) != "" {
			placement = bind.PlacementOverride
		}
		effPlacement := resolveCoreMCPPlacement(srv.Transport, placement, srv.EndpointURL)
		disabled := map[string]bool{}
		for _, dt := range bind.DisabledTools {
			disabled[dt] = true
		}
		perms := map[string]string{}
		if len(bind.ToolPermissionsJSON) > 0 {
			_ = json.Unmarshal(bind.ToolPermissionsJSON, &perms)
		}
		var visibleTools []seams.MCPToolCacheEntry
		for _, t := range cacheByServer[srv.ServerID] {
			if disabled[t.ToolName] {
				continue
			}
			visibleTools = append(visibleTools, t)
		}
		out = append(out, EffectiveMCPServer{
			Server:             srv,
			EffectivePlacement: effPlacement,
			DisabledTools:      disabled,
			ToolPermissions:    perms,
			Tools:              visibleTools,
		})
	}
	return out
}

// parseMCPToolName parses "mcp.<server>.<tool>" or legacy "<server>.<tool>".
func parseMCPToolName(name string) (serverName, toolName string) {
	trimmed := strings.TrimPrefix(name, "mcp.")
	if idx := strings.IndexAny(trimmed, ".:/"); idx > 0 {
		return trimmed[:idx], trimmed[idx+1:]
	}
	return "default", trimmed
}

func (b *Brain) execWebSearchV7(ctx context.Context, req *middleware.ToolReq) (*middleware.ToolResp, error) {
	if b.WebSearch == nil {
		return &middleware.ToolResp{IsError: true, ErrorCode: "WEBSEARCH_UNAVAILABLE", Output: "web_search provider not configured"}, nil
	}
	var a struct {
		Query      string `json:"query"`
		MaxResults int    `json:"max_results"`
		TimeRange  string `json:"time_range"`
		Topic      string `json:"topic"`
	}
	_ = json.Unmarshal(req.ArgsJSON, &a)
	if a.MaxResults <= 0 {
		a.MaxResults = 10
	}
	hits, err := b.WebSearch.SearchWithOptions(ctx, seams.WebSearchReq{
		Query:      a.Query,
		MaxResults: a.MaxResults,
		TimeRange:  a.TimeRange,
		Topic:      a.Topic,
	})
	if err != nil {
		return &middleware.ToolResp{IsError: true, ErrorCode: "WEBSEARCH_ERROR", Output: err.Error()}, nil
	}
	data, _ := json.Marshal(hits)
	return &middleware.ToolResp{Output: string(data), Data: data}, nil
}

func (b *Brain) execWebFetchV7(ctx context.Context, req *middleware.ToolReq) (*middleware.ToolResp, error) {
	if b.WebSearch == nil {
		return &middleware.ToolResp{IsError: true, ErrorCode: "WEBFETCH_UNAVAILABLE", Output: "web_fetch provider not configured"}, nil
	}
	var a struct {
		URL      string `json:"url"`
		MaxBytes int64  `json:"max_bytes"`
	}
	_ = json.Unmarshal(req.ArgsJSON, &a)
	page, err := b.WebSearch.FetchPage(ctx, a.URL, a.MaxBytes)
	if err != nil {
		return &middleware.ToolResp{IsError: true, ErrorCode: "WEBFETCH_ERROR", Output: err.Error()}, nil
	}
	data, _ := json.Marshal(page)
	return &middleware.ToolResp{Output: string(data), Data: data}, nil
}

func (b *Brain) execRemoteMCPViaGateway(ctx context.Context, srv seams.MCPServer, toolName string, argsJSON json.RawMessage) (*middleware.ToolResp, error) {
	if len(argsJSON) == 0 {
		argsJSON = json.RawMessage(`{}`)
	}
	// D6 Zero-Secret Brain: proxy remote MCP calls through Control Plane :8081/internal/v1/mcp/call
	// whenever InternalAIBaseURL is configured so Brain never decrypts or holds MCP credentials.
	if base := strings.TrimRight(strings.TrimSpace(b.cfg.InternalAIBaseURL), "/"); base != "" {
		callCtx, cancel := context.WithTimeout(ctx, 35*time.Second)
		defer cancel()
		payload, err := json.Marshal(map[string]any{
			"user_id":   srv.UserID,
			"server_id": cmp.Or(srv.ServerID, srv.Name),
			"tool_name": toolName,
			"args_json": json.RawMessage(argsJSON),
		})
		if err != nil {
			return &middleware.ToolResp{IsError: true, ErrorCode: "MCP_CALL_ERROR", Output: err.Error()}, nil
		}
		httpReq, err := http.NewRequestWithContext(callCtx, http.MethodPost, base+"/internal/v1/mcp/call", bytes.NewReader(payload))
		if err != nil {
			return &middleware.ToolResp{IsError: true, ErrorCode: "MCP_CALL_ERROR", Output: err.Error()}, nil
		}
		httpReq.Header.Set("Content-Type", "application/json")
		if tok := strings.TrimSpace(b.cfg.InternalAIToken); tok != "" {
			httpReq.Header.Set("X-Internal-Token", tok)
		}
		client := &http.Client{Timeout: 35 * time.Second}
		resp, err := client.Do(httpReq)
		if err != nil {
			return &middleware.ToolResp{IsError: true, ErrorCode: "MCP_CALL_ERROR", Output: err.Error()}, nil
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return &middleware.ToolResp{
				IsError:   true,
				ErrorCode: "MCP_CALL_ERROR",
				Output:    fmt.Sprintf("internal mcp proxy HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw))),
			}, nil
		}
		var out struct {
			Output  string `json:"output"`
			IsError bool   `json:"is_error"`
		}
		if err := json.Unmarshal(raw, &out); err != nil {
			return &middleware.ToolResp{IsError: true, ErrorCode: "MCP_CALL_ERROR", Output: fmt.Sprintf("decode internal mcp response: %v", err)}, nil
		}
		if out.IsError {
			return &middleware.ToolResp{IsError: true, ErrorCode: "MCP_TOOL_ERROR", Output: out.Output}, nil
		}
		return &middleware.ToolResp{Output: out.Output}, nil
	}

	// All-in-one / local test fallback (no InternalAIBaseURL configured).
	headers := map[string]string{}
	if len(srv.HeadersJSON) > 0 {
		_ = json.Unmarshal(srv.HeadersJSON, &headers)
	}
	callCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	cl := mcpclient.NewClient(mcpclient.ServerConfig{
		EndpointURL: srv.EndpointURL,
		Transport:   srv.Transport,
		Headers:     headers,
		Timeout:     30 * time.Second,
	})
	defer func() { _ = cl.Close() }()
	out, isErr, err := cl.CallTool(callCtx, toolName, argsJSON)
	if err != nil {
		return &middleware.ToolResp{IsError: true, ErrorCode: "MCP_CALL_ERROR", Output: err.Error()}, nil
	}
	if isErr {
		return &middleware.ToolResp{IsError: true, ErrorCode: "MCP_TOOL_ERROR", Output: out}, nil
	}
	return &middleware.ToolResp{Output: out}, nil
}
