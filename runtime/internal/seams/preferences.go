package seams

import (
	"cmp"
	"errors"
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
	s.Revision++
	return nil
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
	if req.Sidebar != nil {
		if err := next.Sidebar.apply(*req.Sidebar); err != nil {
			return err
		}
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
