package pg

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/king-ly01/lyon-core/internal/seams"
)

const selectPreferences = `SELECT timezone,accent,language,spell_check,sidebar_json,sidebar_revision,updated_at
 FROM account_preferences WHERE user_id=$1`

func scanPreferences(row pgx.Row) (*seams.AccountPreferences, error) {
	var p seams.AccountPreferences
	var updated time.Time
	if err := row.Scan(&p.Timezone, &p.Accent, &p.Language, &p.SpellCheck, &p.Sidebar, &p.Sidebar.Revision, &updated); err != nil {
		return nil, mapPGErr(err)
	}
	p.UpdatedAt = updated.UTC().Format(time.RFC3339Nano)
	return &p, nil
}

func (s *Store) GetAccountPreferences(ctx context.Context, u string) (*seams.AccountPreferences, error) {
	var p *seams.AccountPreferences
	err := s.account(u)(ctx, func(tx pgx.Tx) error {
		var err error
		p, err = scanPreferences(tx.QueryRow(ctx, selectPreferences, u))
		return err
	})
	return p, err
}

func preferenceJSON(value any) ([]byte, error) {
	raw, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	if !validateJSONBBytes(raw) {
		return nil, seams.ErrInvalidPreferences
	}
	return raw, nil
}

func writePreferenceReceipt(ctx context.Context, tx pgx.Tx, u, id, digest string, value seams.AccountPreferences) error {
	raw, err := preferenceJSON(value)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO account_preference_receipts(user_id,request_id,digest,response_json)
 VALUES($1,$2,$3,$4)`, u, id, digest, raw)
	return mapPGErr(err)
}

func (s *Store) SaveAccountPreferences(ctx context.Context, u string, req seams.PreferenceUpdate) (*seams.AccountPreferences, error) {
	var p *seams.AccountPreferences
	err := s.account(u)(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `INSERT INTO account_preferences(user_id) VALUES($1) ON CONFLICT DO NOTHING`, u)
		if err != nil {
			return mapPGErr(err)
		}
		p, err = scanPreferences(tx.QueryRow(ctx, selectPreferences+` FOR UPDATE`, u))
		if err != nil {
			return err
		}

		var importedAt *time.Time
		if req.Initial != nil {
			if tag.RowsAffected() == 0 {
				return nil
			}
			archive, err := req.Initial.Normalized()
			if err != nil {
				return err
			}
			req.Initial = &archive
			*p = archive.AccountPreferences
			if p.UpdatedAt != "" {
				at, err := time.Parse(time.RFC3339Nano, p.UpdatedAt)
				if err != nil {
					return err
				}
				importedAt = &at
			}
		} else {
			if req.RequestID != "" {
				var r seams.PreferenceReceipt
				err := tx.QueryRow(ctx, `SELECT digest,response_json FROM account_preference_receipts
 WHERE user_id=$1 AND request_id=$2`, u, req.RequestID).Scan(&r.Digest, &r.Value)
				if err == nil {
					if r.Digest != req.Digest {
						return seams.ErrConflict
					}
					p = &r.Value
					return nil
				}
				if !errors.Is(err, pgx.ErrNoRows) {
					return mapPGErr(err)
				}
			}
			if err := p.Apply(req); err != nil {
				return err
			}
		}

		var sidebar []byte
		if req.Initial != nil || req.Sidebar != nil {
			sidebar, err = preferenceJSON(seams.SidebarUpdate{Sections: p.Sidebar.Sections, PinnedBotIDs: p.Sidebar.PinnedBotIDs})
			if err != nil {
				return err
			}
		}
		var updated time.Time
		err = tx.QueryRow(ctx, `UPDATE account_preferences SET timezone=$2,accent=$3,language=$4,spell_check=$5,
 sidebar_json=coalesce($6::jsonb,sidebar_json),sidebar_revision=$7,updated_at=coalesce($8::timestamptz,clock_timestamp())
 WHERE user_id=$1 RETURNING updated_at`, u, p.Timezone, p.Accent, p.Language, p.SpellCheck, sidebar, p.Sidebar.Revision, importedAt).Scan(&updated)
		if err != nil {
			return mapPGErr(err)
		}
		p.UpdatedAt = updated.UTC().Format(time.RFC3339Nano)
		if req.Initial != nil {
			for id, r := range req.Initial.Receipts {
				if err := writePreferenceReceipt(ctx, tx, u, id, r.Digest, r.Value); err != nil {
					return err
				}
			}
		} else if req.RequestID != "" {
			return writePreferenceReceipt(ctx, tx, u, req.RequestID, req.Digest, *p)
		}
		return nil
	})
	if err != nil && !errors.Is(err, seams.ErrStaleRevision) {
		return nil, err
	}
	return p, err
}
