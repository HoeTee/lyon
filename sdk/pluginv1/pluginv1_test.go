package pluginv1

import (
	"encoding/json"
	"testing"
	"time"
)

func TestPluginV1JSONRoundTrip(t *testing.T) {
	now := time.Date(2026, 4, 1, 12, 0, 0, 0, time.UTC)
	manifest := PluginManifest{
		ID:          "browser",
		Name:        "browser",
		DisplayName: "Headless Browser",
		Version:     "1.0.0",
		Kind:        PackageKindSkillPack,
		Description: "Playwright headless Chromium skill",
		SourceRef:   "builtin:browser",
		Skills:      []string{"SKILL.md"},
		MCPServers: []MCPServerSpec{
			{Name: "pw-helper", Transport: "stdio", Command: "node", Args: []string{"server.mjs"}, Enabled: true},
		},
		Hooks: []HookSpec{
			{ID: "audit-hook", Event: "tool.after", Endpoint: "https://hooks.internal/v1", Transport: "webhook", TimeoutMS: 2000, FailOpen: true},
		},
	}

	raw, err := json.Marshal(manifest)
	if err != nil {
		t.Fatalf("marshal manifest: %v", err)
	}
	var got PluginManifest
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("unmarshal manifest: %v", err)
	}
	if got.ID != manifest.ID || len(got.MCPServers) != 1 || got.MCPServers[0].Name != "pw-helper" || len(got.Hooks) != 1 {
		t.Fatalf("unexpected round-trip manifest: %+v", got)
	}

	idx := MarketIndex{
		Version: "1",
		Presets: []MarketPreset{
			{ID: "shipwright", Name: "shipwright", Kind: PackageKindSkillPack, SourceRef: "github:HoeTee/shipwright", Featured: true},
		},
	}
	idxRaw, err := json.Marshal(idx)
	if err != nil {
		t.Fatalf("marshal market index: %v", err)
	}
	var gotIdx MarketIndex
	if err := json.Unmarshal(idxRaw, &gotIdx); err != nil || len(gotIdx.Presets) != 1 || gotIdx.Presets[0].ID != "shipwright" {
		t.Fatalf("unexpected market index round-trip: %+v err=%v", gotIdx, err)
	}

	fm := SkillFrontmatter{Name: "grill-me", Description: "Deep spec grilling", AllowedTools: []string{"fs_read"}}
	fmRaw, err := json.Marshal(fm)
	if err != nil {
		t.Fatalf("marshal skill frontmatter: %v", err)
	}
	var gotFM SkillFrontmatter
	if err := json.Unmarshal(fmRaw, &gotFM); err != nil || gotFM.Name != "grill-me" {
		t.Fatalf("unexpected frontmatter round-trip: %+v err=%v", gotFM, err)
	}

	syncStatus := PackageSyncStatus{
		WorkspaceID: "ws-1",
		UserID:      "u-1",
		PackageID:   "browser",
		Status:      SyncStatusSynced,
		UpdatedAt:   now,
	}
	syncRaw, err := json.Marshal(syncStatus)
	if err != nil {
		t.Fatalf("marshal sync status: %v", err)
	}
	var gotSync PackageSyncStatus
	if err := json.Unmarshal(syncRaw, &gotSync); err != nil || gotSync.Status != SyncStatusSynced {
		t.Fatalf("unexpected sync status round-trip: %+v err=%v", gotSync, err)
	}

	hReq := HookRequest{
		HookID:    "audit-hook",
		Event:     "tool.before",
		TraceID:   "tr-1",
		Payload:   json.RawMessage(`{"tool":"exec"}`),
		Timestamp: now,
	}
	hResp := HookResponse{
		Allow:       true,
		Action:      "allow",
		Annotations: map[string]string{"policy": "ok"},
	}
	if _, err := json.Marshal(hReq); err != nil {
		t.Fatalf("marshal hook request: %v", err)
	}
	if _, err := json.Marshal(hResp); err != nil {
		t.Fatalf("marshal hook response: %v", err)
	}
}
