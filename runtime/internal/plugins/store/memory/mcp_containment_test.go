package memory

import (
	"errors"
	"testing"

	"github.com/king-ly01/lyon-core/internal/plugins/store/mcpconfig"
	"github.com/king-ly01/lyon-core/internal/seams"
)

func TestMCPReplacementBoundaries(t *testing.T) {
	ctx := t.Context()
	s := New()
	old, err := s.UpsertMCPServer(ctx, seams.MCPServer{UserID: "a", Name: "docs", PackageID: "one", Transport: "HTTP_SSE", AuthEnc: "old", AuthHint: "hint", OAuthEnc: "old", HeadersJSON: []byte(`{"x":"old"}`)})
	if err != nil {
		t.Fatal(err)
	}
	for _, other := range []seams.MCPServer{{UserID: "b", Name: old.Name, ServerID: old.ServerID}, {UserID: "a", Name: "other", ServerID: old.ServerID}, {UserID: "a", Name: old.Name, PackageID: "two"}} {
		if _, err := s.UpsertMCPServer(ctx, other); !errors.Is(err, seams.ErrConflict) {
			t.Fatalf("collision: %v", err)
		}
	}
	if err := s.ReplaceMCPToolCache(ctx, "a", old.ServerID, []seams.MCPToolCacheEntry{{ToolName: "old"}}); err != nil {
		t.Fatal(err)
	}
	next := *old
	next.Transport = "STREAMABLE_HTTP"
	next.SecretRef = "new"
	got, err := s.UpsertMCPServer(ctx, next)
	if err != nil || got.SecretRef != "new" || got.AuthEnc != "" || got.AuthHint != "" || got.OAuthEnc != "" || len(got.HeadersJSON) > 2 {
		t.Fatal("unsafe transport change")
	}
	if err := mcpconfig.CacheProbe(ctx, s, *old, []seams.MCPToolCacheEntry{{ToolName: "late"}}); !errors.Is(err, seams.ErrConflict) {
		t.Fatal("late probe accepted")
	}
	if tools, err := s.ListMCPToolCache(ctx, "a", old.ServerID); err != nil || len(tools) != 0 {
		t.Fatal("old tools survived")
	}
}
