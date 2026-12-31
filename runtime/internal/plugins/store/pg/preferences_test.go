package pg

import (
	"os"
	"reflect"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/king-ly01/lyon-core/internal/seams"
)

func TestAccountPreferencesPostgres(t *testing.T) {
	dsn := os.Getenv("LYON_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("requires disposable LYON_TEST_PG_DSN")
	}
	ctx := t.Context()
	admin, err := NewPool(dsn, 2)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	if err = Migrate(ctx, admin, "../../../../migrations"); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile("../../../../migrations/0013_account_preferences.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = admin.Exec(ctx, string(raw)); err != nil {
		t.Fatal("repeat 0013", err)
	}
	var tables int
	if err = admin.QueryRow(ctx, `SELECT count(*) FROM pg_class WHERE oid IN ('account_preferences'::regclass,'account_preference_receipts'::regclass)
 AND relrowsecurity AND relforcerowsecurity`).Scan(&tables); err != nil || tables != 2 {
		t.Fatal("forced RLS", tables, err)
	}
	app, err := NewPool(dsn, 4)
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	app.cfg.RuntimeParams["role"] = "app_user"
	s := New(app, admin)
	u := uuid.NewString()
	if p, err := s.GetAccountPreferences(ctx, u); err != seams.ErrNotFound || p != nil {
		t.Fatal("missing", p, err)
	}
	zero := 0
	req := seams.PreferenceUpdate{RequestID: "first", Digest: "digest", ExpectedSidebarRevision: &zero,
		Sidebar: &seams.SidebarUpdate{PinnedBotIDs: []string{"bot"}}}
	first, err := s.SaveAccountPreferences(ctx, u, req)
	if err != nil || first.Timezone != "auto" || first.Accent != "bot_color" || first.Language != "auto" || !first.SpellCheck || first.Sidebar.Revision != 1 {
		t.Fatal("defaults", first, err)
	}
	if _, err = time.Parse(time.RFC3339Nano, first.UpdatedAt); err != nil {
		t.Fatal(err)
	}
	off := false
	changed, err := s.SaveAccountPreferences(ctx, u, seams.PreferenceUpdate{SpellCheck: &off})
	if err != nil || changed.SpellCheck || !reflect.DeepEqual(changed.Sidebar, first.Sidebar) {
		t.Fatal("scalar update", changed, err)
	}
	if got, err := s.GetAccountPreferences(ctx, u); err != nil || !reflect.DeepEqual(got, changed) {
		t.Fatal("round trip", got, err)
	}

	type result struct {
		p   *seams.AccountPreferences
		err error
	}
	results := make(chan result, 2)
	one := 1
	for _, id := range []string{"a", "b"} {
		go func() {
			p, err := s.SaveAccountPreferences(ctx, u, seams.PreferenceUpdate{RequestID: id, Digest: id, ExpectedSidebarRevision: &one,
				Sidebar: &seams.SidebarUpdate{PinnedBotIDs: []string{id}}})
			results <- result{p, err}
		}()
	}
	winner, stale := <-results, <-results
	if winner.err != nil {
		winner, stale = stale, winner
	}
	if winner.err != nil || stale.err != seams.ErrStaleRevision || winner.p.Sidebar.Revision != 2 || !reflect.DeepEqual(winner.p, stale.p) {
		t.Fatal("concurrent CAS", winner.p, winner.err, stale.p, stale.err)
	}
	if got, err := s.SaveAccountPreferences(ctx, u, req); err != nil || !reflect.DeepEqual(first, got) {
		t.Fatal("receipt before CAS", got, err)
	}
	req.Digest = "different"
	if _, err := s.SaveAccountPreferences(ctx, u, req); err != seams.ErrConflict {
		t.Fatal("receipt mismatch", err)
	}

	other := uuid.NewString()
	// Query the known owner directly so a repository WHERE clause cannot mask broken RLS.
	if err := s.account(other)(ctx, func(tx pgx.Tx) error {
		var prefs, receipts int
		err := tx.QueryRow(ctx, `SELECT (SELECT count(*) FROM account_preferences WHERE user_id=$1),
 (SELECT count(*) FROM account_preference_receipts WHERE user_id=$1)`, u).Scan(&prefs, &receipts)
		if prefs != 0 || receipts != 0 {
			t.Errorf("cross-account rows: preferences=%d receipts=%d", prefs, receipts)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	archive := seams.PreferenceArchive{AccountPreferences: *winner.p, Receipts: map[string]seams.PreferenceReceipt{
		"first": {Digest: "legacy", Value: *first},
	}}
	initial := seams.PreferenceUpdate{Initial: &archive}
	if got, err := s.SaveAccountPreferences(ctx, other, initial); err != nil || !reflect.DeepEqual(got, winner.p) {
		t.Fatal("import", got, err)
	}
	archive.AccountPreferences = *first
	archive.Receipts["first"] = seams.PreferenceReceipt{Digest: "replacement", Value: *changed}
	if got, err := s.SaveAccountPreferences(ctx, other, initial); err != nil || !reflect.DeepEqual(got, winner.p) {
		t.Fatal("insert only", got, err)
	}
	req.Digest = "legacy"
	if got, err := s.SaveAccountPreferences(ctx, other, req); err != nil || !reflect.DeepEqual(got, first) {
		t.Fatal("imported receipt", got, err)
	}
	bad := uuid.NewString()
	invalid := *first
	invalid.Accent = "blue\x00invalid"
	for _, malformed := range []seams.PreferenceArchive{
		{AccountPreferences: invalid},
		{AccountPreferences: *first, Receipts: map[string]seams.PreferenceReceipt{"first": {Value: *first}, "bad": {Value: invalid}}},
	} {
		if _, err := s.SaveAccountPreferences(ctx, bad, seams.PreferenceUpdate{Initial: &malformed}); err != seams.ErrInvalidPreferences {
			t.Fatal("invalid import", err)
		}
		if _, err := s.GetAccountPreferences(ctx, bad); err != seams.ErrNotFound {
			t.Fatal("partial import", err)
		}
		var count int
		if err := admin.QueryRow(ctx, `SELECT count(*) FROM account_preference_receipts WHERE user_id=$1`, bad).Scan(&count); err != nil || count != 0 {
			t.Fatal("partial receipts", count, err)
		}
	}
}
