package seams

import (
	"cmp"
	"errors"
	"math"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

var (
	ErrStaleRevision      = errors.New("sidebar revision conflict")
	ErrInvalidPreferences = errors.New("invalid preferences")
	validAccent           = regexp.MustCompile(`^(bot_color|blue|purple|green|orange|pink|red|#[0-9a-fA-F]{6})$`)
)

func DefaultAccountPreferences() AccountPreferences {
	return AccountPreferences{Timezone: "auto", Accent: "bot_color", Language: "auto", SpellCheck: true,
		Sidebar: SidebarPreferences{Sections: []SidebarSection{}, PinnedBotIDs: []string{}}}
}

func (p AccountPreferences) Clone() AccountPreferences {
	p.Sidebar.Sections = slices.Clone(p.Sidebar.Sections)
	for i := range p.Sidebar.Sections {
		s := &p.Sidebar.Sections[i]
		s.BotIDs = slices.Clone(s.BotIDs)
	}
	p.Sidebar.PinnedBotIDs = slices.Clone(p.Sidebar.PinnedBotIDs)
	return p
}

func validPreferenceText(s string, limit int) bool {
	return s != "" && !strings.ContainsRune(s, 0) && utf8.ValidString(s) && utf8.RuneCountInString(s) <= limit
}

func preferenceIDs(ids []string, limit int) ([]string, error) {
	if len(ids) > limit {
		return nil, ErrInvalidPreferences
	}
	out := make([]string, 0, len(ids))
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		id = strings.TrimSpace(id)
		if !validPreferenceText(id, 128) {
			return nil, ErrInvalidPreferences
		}
		if !seen[id] {
			out = append(out, id)
			seen[id] = true
		}
	}
	return out, nil
}

func (s *SidebarPreferences) apply(update SidebarUpdate) error {
	if len(update.Sections) > 100 {
		return ErrInvalidPreferences
	}
	if update.Sections != nil {
		sections := slices.Clone(update.Sections)
		seen := make(map[string]bool, len(sections))
		for i := range sections {
			item := &sections[i]
			item.ID = strings.TrimSpace(item.ID)
			item.Name = strings.TrimSpace(item.Name)
			if !validPreferenceText(item.ID, 128) || seen[item.ID] || !validPreferenceText(item.Name, 80) || item.BotIDs == nil {
				return ErrInvalidPreferences
			}
			seen[item.ID] = true
			ids, err := preferenceIDs(item.BotIDs, 500)
			if err != nil {
				return err
			}
			item.BotIDs = ids
		}
		s.Sections = sections
	}
	if update.PinnedBotIDs != nil {
		ids, err := preferenceIDs(update.PinnedBotIDs, 100)
		if err != nil {
			return err
		}
		s.PinnedBotIDs = ids
	}
	return nil
}

func (p AccountPreferences) normalized() (AccountPreferences, error) {
	if p.Sidebar.Revision < 0 || p.Sidebar.Revision > math.MaxInt32 {
		return AccountPreferences{}, ErrInvalidPreferences
	}
	if p.UpdatedAt != "" {
		if _, err := time.Parse(time.RFC3339Nano, p.UpdatedAt); err != nil {
			return AccountPreferences{}, ErrInvalidPreferences
		}
	}
	next := DefaultAccountPreferences()
	if err := next.Apply(PreferenceUpdate{
		Timezone: &p.Timezone, Accent: &p.Accent, Language: &p.Language, SpellCheck: &p.SpellCheck,
		Sidebar: &SidebarUpdate{Sections: p.Sidebar.Sections, PinnedBotIDs: p.Sidebar.PinnedBotIDs},
	}); err != nil {
		return AccountPreferences{}, err
	}
	next.Sidebar.Revision = p.Sidebar.Revision
	next.UpdatedAt = p.UpdatedAt
	return next, nil
}

// Normalized validates the entire import and returns independent snapshots.
func (a PreferenceArchive) Normalized() (PreferenceArchive, error) {
	p, err := a.AccountPreferences.normalized()
	if err != nil {
		return PreferenceArchive{}, err
	}
	receipts := make(map[string]PreferenceReceipt, len(a.Receipts))
	for id, r := range a.Receipts {
		if strings.ContainsRune(id, 0) || strings.ContainsRune(r.Digest, 0) || !utf8.ValidString(id) || !utf8.ValidString(r.Digest) {
			return PreferenceArchive{}, ErrInvalidPreferences
		}
		r.Value, err = r.Value.normalized()
		if err != nil {
			return PreferenceArchive{}, err
		}
		receipts[id] = r
	}
	return PreferenceArchive{AccountPreferences: p, Receipts: receipts}, nil
}

// Apply merges a partial write into the locked row, after receipt lookup.
func (p *AccountPreferences) Apply(req PreferenceUpdate) error {
	next := *p
	if req.Timezone != nil {
		next.Timezone = cmp.Or(*req.Timezone, "auto")
		if next.Timezone != "auto" {
			if _, err := time.LoadLocation(next.Timezone); err != nil || next.Timezone == "Local" {
				return ErrInvalidPreferences
			}
		}
	}
	if req.Accent != nil {
		next.Accent = *req.Accent
	}
	if req.Language != nil {
		next.Language = *req.Language
	}
	if !validAccent.MatchString(next.Accent) || !slices.Contains([]string{"auto", "zh-CN", "en-US"}, next.Language) {
		return ErrInvalidPreferences
	}
	if req.SpellCheck != nil {
		next.SpellCheck = *req.SpellCheck
	}
	if patch := req.Sidebar; patch != nil && (patch.Sections != nil || patch.PinnedBotIDs != nil) {
		if err := next.Sidebar.apply(*patch); err != nil {
			return err
		}
		next.Sidebar.Revision++
	}
	if rev := req.ExpectedSidebarRevision; rev != nil {
		if *rev < 0 {
			return ErrInvalidPreferences
		}
		if *rev != p.Sidebar.Revision {
			return ErrStaleRevision
		}
	}
	*p = next
	return nil
}
