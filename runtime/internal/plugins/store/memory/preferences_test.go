package memory

import (
	"reflect"
	"testing"

	"github.com/king-ly01/lyon-core/internal/seams"
)

func TestInvalidPreferenceImport(t *testing.T) {
	ctx := t.Context()
	s := New()
	valid := seams.DefaultAccountPreferences()
	bad := valid
	bad.Accent = "blue\x00invalid"
	for _, archive := range []seams.PreferenceArchive{
		{AccountPreferences: bad},
		{AccountPreferences: valid, Receipts: map[string]seams.PreferenceReceipt{"first": {Value: valid}, "bad": {Value: bad}}},
	} {
		if _, err := s.SaveAccountPreferences(ctx, "u", seams.PreferenceUpdate{Initial: &archive}); err != seams.ErrInvalidPreferences {
			t.Fatal("invalid import", err)
		}
		if _, err := s.GetAccountPreferences(ctx, "u"); err != seams.ErrNotFound {
			t.Fatal("partial import", err)
		}
	}
}

func TestAccountPreferencesCAS(t *testing.T) {
	ctx := t.Context()
	s := New()
	zero := 0
	req := seams.PreferenceUpdate{ExpectedSidebarRevision: &zero, Sidebar: &seams.SidebarUpdate{Sections: []seams.SidebarSection{{ID: "s", Name: "Team", BotIDs: []string{"b"}}}, PinnedBotIDs: []string{"b"}}}
	results := make(chan error, 8)
	for range cap(results) {
		go func() { _, err := s.SaveAccountPreferences(ctx, "u", req); results <- err }()
	}
	wins := 0
	for range cap(results) {
		switch err := <-results; err {
		case nil:
			wins++
		case seams.ErrStaleRevision:
		default:
			t.Fatal(err)
		}
	}
	if wins != 1 {
		t.Fatalf("%d winners", wins)
	}
	req.Sidebar.Sections[0].BotIDs[0] = "changed"
	rev := 1
	write := seams.PreferenceUpdate{RequestID: "id", Digest: "first", ExpectedSidebarRevision: &rev, Sidebar: &seams.SidebarUpdate{PinnedBotIDs: []string{}}}
	saved, err := s.SaveAccountPreferences(ctx, "u", write)
	if err != nil || saved.Sidebar.Revision != 2 || saved.Sidebar.Sections[0].BotIDs[0] != "b" {
		t.Fatal(saved, err)
	}
	saved.Sidebar.Sections[0].BotIDs[0] = "mutated"
	latest, err := s.GetAccountPreferences(ctx, "u")
	if err != nil || latest.Sidebar.Sections[0].BotIDs[0] != "b" {
		t.Fatal(latest, err)
	}
	if _, err := s.SaveAccountPreferences(ctx, "u", seams.PreferenceUpdate{Sidebar: &seams.SidebarUpdate{Sections: []seams.SidebarSection{}}}); err != nil {
		t.Fatal(err)
	}
	if p, err := s.SaveAccountPreferences(ctx, "u", write); err != nil || !reflect.DeepEqual(p, latest) {
		t.Fatal(p, err)
	}
	write.Digest = "second"
	if _, err := s.SaveAccountPreferences(ctx, "u", write); err != seams.ErrConflict {
		t.Fatal(err)
	}
	write.ExpectedSidebarRevision = &zero
	if p, err := s.SaveAccountPreferences(ctx, "other", write); err != nil || p.Sidebar.Revision != 1 || len(p.Sidebar.Sections) != 0 {
		t.Fatal(p, err)
	}
}
