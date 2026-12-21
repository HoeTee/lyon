package redact

import (
	"math"
	"regexp"
	"strings"
)

const Placeholder = "[REDACTED]"

type rule struct {
	re   *regexp.Regexp
	repl string
}

var rules = []rule{
	// PEM private keys (multiline)
	{
		re:   regexp.MustCompile(`(?s)-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----.*?-----END [A-Z0-9 ]*PRIVATE KEY-----`),
		repl: Placeholder,
	},
	// Authorization: Bearer / Basic headers
	{
		re:   regexp.MustCompile(`(?i)(authorization\s*[:=]\s*(?:bearer|basic)\s+)[^\s"',;]+`),
		repl: `${1}` + Placeholder,
	},
	// OpenAI / xAI / Anthropic / Stripe / GitHub / Slack / AWS / Lyon well-known prefixes
	{
		re:   regexp.MustCompile(`\b(?:sk-(?:proj-|ant-|live-|test-)?[A-Za-z0-9_\-]{16,}|xai-[A-Za-z0-9_\-]{16,}|gh[pousr]_[A-Za-z0-9_]{20,}|github_pat_[A-Za-z0-9_]{20,}|xox[baprs]-[A-Za-z0-9\-]{16,}|AKIA[0-9A-Z]{16}|ASIA[0-9A-Z]{16}|AIza[0-9A-Za-z\-_]{35}|whsec_[A-Za-z0-9+/=_\-]{16,}|lyon_u_[A-Za-z0-9_-]{12,}|pair_[A-Za-z0-9_-]{12,})\b`),
		repl: Placeholder,
	},
	// JWT (3 base64url segments)
	{
		re:   regexp.MustCompile(`\beyJ[A-Za-z0-9_\-]{10,}\.eyJ[A-Za-z0-9_\-]{10,}\.[A-Za-z0-9_\-]{10,}\b`),
		repl: Placeholder,
	},
	// Database URL credentials user:pass@host
	{
		re:   regexp.MustCompile(`(?i)\b((?:postgres(?:ql)?|mysql|redis|rediss|mongodb(?:\+srv)?|amqp|https?)://[^/\s:@]+:)[^/\s@]+(@)`),
		repl: `${1}` + Placeholder + `${2}`,
	},
	// Key=value / JSON secret assignments
	{
		re:   regexp.MustCompile(`(?i)((?:api[_-]?key|secret[_-]?key|access[_-]?token|refresh[_-]?token|auth[_-]?token|client[_-]?secret|password|passwd|private[_-]?key|bearer[_-]?token)\s*["']?\s*[:=]\s*["']?)([^\s"',;}{]{8,})`),
		repl: `${1}` + Placeholder,
	},
}

var tokenCandidateRe = regexp.MustCompile(`\b[A-Za-z0-9+/_=-]{32,}\b`)

// Text redacts known secret formats and high-entropy credential-like tokens.
func Text(in string) string {
	if in == "" {
		return in
	}
	out := in
	for _, r := range rules {
		out = r.re.ReplaceAllString(out, r.repl)
	}
	out = tokenCandidateRe.ReplaceAllStringFunc(out, func(tok string) string {
		if tok == Placeholder || looksLikeSafeHashOrPath(tok) {
			return tok
		}
		if shannonEntropy(tok) >= 4.5 && hasMixedClasses(tok) {
			return Placeholder
		}
		return tok
	})
	return out
}

// Bytes redacts a byte slice and returns a new redacted copy.
func Bytes(in []byte) []byte {
	if len(in) == 0 {
		return nil
	}
	return []byte(Text(string(in)))
}

func looksLikeSafeHashOrPath(s string) bool {
	if strings.Contains(s, "/") && !strings.ContainsAny(s, "+=") {
		return true
	}
	// Pure lowercase hex (git commit SHA / sha256 digest) is commonly needed in logs.
	if len(s) == 40 || len(s) == 64 {
		allHex := true
		for i := 0; i < len(s); i++ {
			c := s[i]
			if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
				allHex = false
				break
			}
		}
		if allHex {
			return true
		}
	}
	return false
}

func hasMixedClasses(s string) bool {
	var lower, upper, digit bool
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'a' && c <= 'z':
			lower = true
		case c >= 'A' && c <= 'Z':
			upper = true
		case c >= '0' && c <= '9':
			digit = true
		}
	}
	return lower && upper && digit
}

func shannonEntropy(s string) float64 {
	if len(s) == 0 {
		return 0
	}
	var counts [256]int
	for i := 0; i < len(s); i++ {
		counts[s[i]]++
	}
	n := float64(len(s))
	var ent float64
	for _, c := range counts {
		if c == 0 {
			continue
		}
		p := float64(c) / n
		ent -= p * math.Log2(p)
	}
	return ent
}
