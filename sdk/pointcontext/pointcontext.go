// Package pointcontext sanitizes desktop Point and Chat attachment metadata.
package pointcontext

import (
	"errors"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/king-ly01/lyon-sdk/redact"
)

// PointContext is the complete wire allowlist. Decode into a fresh value and
// forward only the sanitized result, never the original JSON or extra fields.
type PointContext struct {
	SelectionMode  string `json:"selection_mode"`
	AppName        string `json:"app_name"`
	WindowTitle    string `json:"window_title,omitempty"`
	ControlType    string `json:"control_type,omitempty"`
	ControlName    string `json:"control_name,omitempty"`
	AccessibleText string `json:"accessible_text,omitempty"`
}

// Screen text can contain standalone bearer tokens and short or quoted
// passwords that don't meet the general log redactor's length thresholds.
var credential = regexp.MustCompile(`(?i)\b(?:bearer\s+|(?:[a-z0-9_-]*[_-])?(?:api[ _-]?key|private[_-]key|secret[_-]key|password|passwd|pwd|token|secret)["']?\s*[:=]\s*(?:bearer\s+)?)(?:"[^"]*"?|'[^']*'?|[^\s,;]+)`)
var location = regexp.MustCompile(`(?i)(?:[a-z][a-z0-9+.-]*://|[a-z]:[\\/]|\\\\|(?:^|[\s"'=(])(?:~|\.\.?)?/)[^\s]*`)

// SanitizePointContext rejects invalid modes, malformed UTF-8 and inputs too
// large to scan. Each output limit applies to both bytes and Unicode runes.
func SanitizePointContext(in PointContext) (PointContext, error) {
	if in.SelectionMode != "snap" && in.SelectionMode != "rectangle" {
		return PointContext{}, errors.New("pointcontext: invalid selection_mode")
	}
	for _, field := range []struct {
		value *string
		limit int
	}{
		{&in.AppName, 128}, {&in.WindowTitle, 256}, {&in.ControlType, 64},
		{&in.ControlName, 128}, {&in.AccessibleText, 4096},
	} {
		s := *field.value
		if len(s) > field.limit*utf8.UTFMax || !utf8.ValidString(s) {
			return PointContext{}, errors.New("pointcontext: oversized or invalid UTF-8 field")
		}
		s = strings.Map(cleanRune, s)
		// Scan complete credentials before clipping, including tokens that
		// straddle the output boundary.
		s = credential.ReplaceAllString(s, redact.Placeholder)
		s = redact.Text(s)
		s = location.ReplaceAllString(s, redact.Placeholder)
		if len(s) > field.limit {
			end := field.limit
			for !utf8.RuneStart(s[end]) {
				end--
			}
			s = s[:end]
		}
		*field.value = strings.TrimSpace(s)
	}
	if in.AppName == "" {
		return PointContext{}, errors.New("pointcontext: missing app_name")
	}
	return in, nil
}

func cleanRune(r rune) rune {
	switch {
	case unicode.IsSpace(r):
		return ' '
	case unicode.IsControl(r), unicode.Is(unicode.Cf, r):
		return -1
	default:
		return r
	}
}
