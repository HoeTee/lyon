package core

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/king-ly01/lyon-core/api/proto/handsv1"
	"github.com/king-ly01/lyon-core/internal/middleware"
	"github.com/king-ly01/lyon-core/internal/plugins/mcpclient"
	"github.com/king-ly01/lyon-core/internal/seams"
	"github.com/king-ly01/lyon-core/pkg/redact"
)

// --- M2: First-class `artifact_read` & `exec_pty` tools ---

func artifactPrefix(text string, n int) string {
	if len(text) <= n {
		return text
	}
	for n > 0 && !utf8.RuneStart(text[n]) {
		n--
	}
	return text[:n]
}

func (b *Brain) execArtifactRead(ctx context.Context, req *middleware.ToolReq) (*middleware.ToolResp, error) {
	var a struct {
		ArtifactID  string `json:"artifact_id"`
		OffsetBytes int    `json:"offset_bytes"`
		MaxBytes    int    `json:"max_bytes"`
		OffsetLine  int    `json:"offset_line"`
		LimitLines  int    `json:"limit_lines"`
		Query       string `json:"query"`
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
	if err == nil && art.IsPointCapture() && (art.UserID != req.UserID || art.SessionID == "" || art.SessionID != req.SessionID) {
		err = seams.ErrNotFound
	}
	if err != nil {
		return &middleware.ToolResp{IsError: true, ErrorCode: "ARTIFACT_NOT_FOUND", Output: err.Error()}, nil
	}
	raw, err := getArtifactObject(ctx, b.Artifacts, req.UserID, art.OSSKey)
	if err != nil {
		return &middleware.ToolResp{IsError: true, ErrorCode: "ARTIFACT_READ_ERROR", Output: err.Error()}, nil
	}
	text := strings.ToValidUTF8(redact.Text(string(raw)), "�")
	allLines := strings.Split(text, "\n")
	totalLines := len(allLines)

	if a.OffsetBytes < 0 {
		return invalidBrainArgs("offset_bytes must be non-negative")
	}
	if a.MaxBytes <= 0 {
		a.MaxBytes = 24 << 10
	}
	a.MaxBytes = min(a.MaxBytes, 32<<10)
	// Byte cursors address the redacted artifact, before adding display labels.
	q := strings.ToLower(strings.TrimSpace(a.Query))
	var content strings.Builder
	matched, returned, pos, next := 0, 0, 0, 0
	hasMore := false
	// Account for JSON escaping too: e.g. '<' expands to six bytes.
	encodedLeft := middleware.DefaultMaxInlineBytes - 1024
	for i, line := range allLines {
		start := pos
		pos += len(line) + 1
		if q != "" && !strings.Contains(strings.ToLower(line), q) {
			continue
		}
		matched++
		if matched < a.OffsetLine || pos <= a.OffsetBytes {
			continue
		}
		if returned == a.LimitLines {
			hasMore = true
			break
		}
		offset := max(0, a.OffsetBytes-start)
		for offset < len(line) && !utf8.RuneStart(line[offset]) {
			offset++
		}
		label := fmt.Sprintf("L%d: ", i+1)
		if returned > 0 {
			label = "\n" + label
		}
		if len(label) >= a.MaxBytes-content.Len() {
			if returned > 0 {
				hasMore = true
				next = start
				break
			}
			label = ""
		}
		remaining := a.MaxBytes - content.Len() - len(label)
		part := artifactPrefix(line[offset:], remaining)
		if part == "" && returned == 0 && label != "" && offset < len(line) {
			label = ""
			part = artifactPrefix(line[offset:], a.MaxBytes)
		}
		encoded, _ := json.Marshal(label + part)
		for len(encoded) > encodedLeft && len(part) > 0 {
			part = artifactPrefix(part, len(part)/2)
			encoded, _ = json.Marshal(label + part)
		}
		if part == "" && offset < len(line) {
			if returned == 0 {
				return invalidBrainArgs("max_bytes too small for next character")
			}
			hasMore = true
			next = start
			break
		}
		encodedLeft -= len(encoded)
		content.WriteString(label)
		content.WriteString(part)
		returned++
		if offset+len(part) < len(line) {
			hasMore = true
			next = start + offset + len(part)
			break
		}
		next = pos
	}
	payload, _ := json.Marshal(map[string]any{
		"artifact_id": art.ArtifactID, "filename": art.Filename, "kind": art.Kind, "total_bytes": len(raw), "total_lines": totalLines,
		"offset_line": a.OffsetLine, "returned_lines": returned, "has_more": hasMore, "content": content.String(),
		"offset_bytes": a.OffsetBytes, "next_offset_bytes": min(next, len(text)), "max_bytes": a.MaxBytes,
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
	if errors.Is(err, seams.ErrWorkspaceOfflinePreDispatch) {
		return workspaceOfflineNotDispatchedResponse(), nil
	}
	if tc := getToolExecCtx(ctx); tc != nil {
		tc.dispatched = true
	}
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

func (b *Brain) EffectiveSkills(ctx context.Context, userID, botID, env string) []EffectiveSkill {
	var out []EffectiveSkill
	for _, v := range b.snapshot(ctx, userID, botID).skills {
		if v.Skill.PackageID != "" && !hasCloudEnvironment(env) {
			continue
		}
		if skillAllowsEnv(v.Skill.Environments, env) {
			out = append(out, v)
		}
	}
	return out
}

// Runtime context lists workspace kinds with optional status, e.g. "CLOUD (running)".
func hasCloudEnvironment(env string) bool {
	for _, entry := range strings.Split(env, ",") {
		kind, _, _ := strings.Cut(entry, "(")
		if strings.EqualFold(strings.TrimSpace(kind), "CLOUD") {
			return true
		}
	}
	return false
}

func (b *Brain) snapshotSkills(ctx context.Context, s *bundleSnapshot) []EffectiveSkill {
	skills, err := b.Repo.ListSkills(ctx, s.userID)
	if err != nil {
		return nil
	}
	var out []EffectiveSkill
	for _, sk := range skills {
		if !sk.Enabled || (sk.Status != "" && sk.Status != "ACTIVE") || (sk.OwnerUserID != "" && sk.OwnerUserID != s.userID) {
			continue
		}
		v := s.Binding("skill:"+sk.SkillID, sk.PackageID, sk.Slug)
		if s.botID == "" && sk.DefaultGlobal {
			v = BundleBinding{Enabled: true, Mode: "ATTACHED"}
		}
		if v.Enabled {
			sk.RestrictPackageEnv()
			out = append(out, EffectiveSkill{Skill: sk, Mode: v.Mode})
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
	var sk *seams.Skill
	if bid := getToolExecCtx(ctx).botID(); bid != "" {
		for _, eff := range b.snapshot(ctx, req.UserID, bid).skills {
			candidate := eff.Skill
			if candidate.SkillID == lookup {
				sk = &candidate
				break
			}
			if (candidate.Slug == lookup || strings.EqualFold(candidate.Name, lookup)) && (sk == nil || candidate.OwnerUserID == req.UserID) {
				sk = &candidate
			}
		}
		if sk == nil {
			return &middleware.ToolResp{IsError: true, ErrorCode: "SKILL_DISABLED", Output: "Skill is not mounted on this bot"}, nil
		}
	} else {
		var err error
		sk, err = b.Repo.GetSkill(ctx, req.UserID, lookup)
		if err != nil {
			return &middleware.ToolResp{IsError: true, ErrorCode: "SKILL_NOT_FOUND", Output: fmt.Sprintf("skill %q not found", lookup)}, nil
		}
	}
	if sk.PackageID != "" && !strings.EqualFold(req.ExecutionKind, "CLOUD") {
		return &middleware.ToolResp{IsError: true, ErrorCode: "SKILL_DISABLED", Output: "Package skills require a CLOUD workspace"}, nil
	}
	sk.RestrictPackageEnv()
	if !sk.Enabled || (sk.Status != "" && sk.Status != "ACTIVE") {
		return &middleware.ToolResp{IsError: true, ErrorCode: "SKILL_INACTIVE", Output: fmt.Sprintf("skill %q is not active (status=%s)", lookup, sk.Status)}, nil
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
		return "CLOUD_WORKSPACE"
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
	return b.snapshot(ctx, userID, botID).servers
}

func (b *Brain) snapshotServers(ctx context.Context, s *bundleSnapshot) []EffectiveMCPServer {
	userID := s.userID
	servers, err := b.Repo.ListMCPServers(ctx, userID)
	if err != nil {
		s.failed = true
		return nil
	}
	cachedAll, _ := b.Repo.ListMCPToolCache(ctx, userID, "")
	cacheByServer := map[string][]seams.MCPToolCacheEntry{}
	for _, t := range cachedAll {
		cacheByServer[t.ServerID] = append(cacheByServer[t.ServerID], t)
	}

	var out []EffectiveMCPServer
	for _, srv := range servers {
		s.registered[strings.ToLower(srv.Name)] = true
		s.registered[strings.ToLower(srv.ServerID)] = true
		v := s.Binding("mcp:"+srv.ServerID, srv.PackageID, srv.Name)
		if !srv.Enabled || (s.botID != "" && !v.Enabled) || (s.botID == "" && strings.EqualFold(srv.ScopeDefault, "OPT_IN")) {
			continue
		}
		bind, hasBind := s.Servers[srv.ServerID]
		placement := srv.Placement
		if hasBind && strings.TrimSpace(bind.PlacementOverride) != "" {
			placement = bind.PlacementOverride
		}
		effPlacement := srv.WithMarketPlacement(resolveCoreMCPPlacement(srv.Transport, placement, srv.EndpointURL))
		disabled := map[string]bool{}
		for _, dt := range v.DisabledTools {
			disabled[strings.TrimPrefix(dt, "mcp."+srv.Name+".")] = true
		}
		for name := range s.disabled {
			disabled[strings.TrimPrefix(name, "mcp."+srv.Name+".")] = true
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

// Resolve the same server/tool pair discovery advertised. Both names may
// contain dots. An ambiguous full name must never inherit either policy.
func (s *bundleSnapshot) resolveMCP(name string) (*EffectiveMCPServer, string, bool) {
	trimmed := strings.TrimPrefix(name, "mcp.")
	var match, fallback *EffectiveMCPServer
	ambiguous := false
	var tool, suffix string
	for i := range s.servers {
		eff := &s.servers[i]
		prefix := eff.Server.Name + "."
		if len(trimmed) <= len(prefix) || !strings.EqualFold(trimmed[:len(prefix)], prefix) {
			continue
		}
		candidate := trimmed[len(prefix):]
		if fallback == nil || len(candidate) < len(suffix) {
			fallback, suffix = eff, candidate
			ambiguous = false
		} else if len(candidate) == len(suffix) {
			ambiguous = true
		}
		for _, t := range eff.Tools {
			if t.ToolName != candidate {
				continue
			}
			if match != nil {
				return nil, "", false
			}
			match, tool = eff, candidate
		}
	}
	if match != nil {
		return match, tool, true
	}
	// Compatibility for servers without a populated tool cache.
	if fallback != nil {
		return fallback, suffix, !ambiguous && (len(fallback.Tools) == 0 || fallback.DisabledTools[suffix])
	}
	server, legacy := parseMCPToolName(name)
	for i := range s.servers {
		if strings.EqualFold(s.servers[i].Server.Name, server) {
			return &s.servers[i], legacy, true
		}
	}
	return nil, legacy, s.allowsLegacy(server)
}

// parseMCPToolName parses legacy workspace names without a server inventory.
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
