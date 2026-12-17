package i18n

import (
	"strings"
	"testing"
)

func TestAllLanguagesAndNormalization(t *testing.T) {
	langs := AllLanguages()
	if len(langs) != 12 {
		t.Fatalf("expected 12 languages, got %d", len(langs))
	}

	cases := map[string]string{
		"":        "zh-CN",
		"zh":      "zh-CN",
		"zh_CN":   "zh-CN",
		"zh-TW":   "zh-TW",
		"en-US":   "en",
		"ja_JP":   "ja",
		"ko":      "ko",
		"es-MX":   "es",
		"fr":      "fr",
		"de-DE":   "de",
		"pt-BR":   "pt",
		"ru":      "ru",
		"ar":      "ar",
		"hi":      "hi",
		"unknown": "zh-CN",
	}
	for in, want := range cases {
		if got := NormalizeLang(in); got != want {
			t.Errorf("NormalizeLang(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestTranslationsAndPromptHint(t *testing.T) {
	if hint := SystemPromptHint("zh-CN"); hint != "" {
		t.Errorf("expected empty prompt hint for default lang zh-CN, got %q", hint)
	}
	for _, l := range AllLanguages() {
		advice := T(l.Code, "quota_error_advice", "quota_exhausted")
		if !strings.Contains(advice, "/models") {
			t.Errorf("quota_error_advice for %s should mention /models, got %q", l.Code, advice)
		}
		if l.Code != DefaultLang && SystemPromptHint(l.Code) == "" {
			t.Errorf("expected non-empty SystemPromptHint for %s", l.Code)
		}
	}
}

func TestTrustStringsAreDirectAndFormatCleanly(t *testing.T) {
	plain := []string{"cmd_trust", "trust_action_allow", "trust_action_revoke"}
	withWorkspace := []string{"trust_status_trusted", "trust_status_untrusted", "trust_allowed", "trust_revoked"}

	if len(catalog) != len(languages) {
		t.Fatalf("catalog has %d languages, want %d", len(catalog), len(languages))
	}
	for _, l := range AllLanguages() {
		direct, ok := catalog[l.Code]
		if !ok {
			t.Errorf("%s has no direct catalog", l.Code)
			continue
		}
		for _, key := range plain {
			tmpl, ok := direct[key]
			if !ok || strings.TrimSpace(tmpl) == "" {
				t.Errorf("%s: %s missing from the direct catalog", l.Code, key)
				continue
			}
			if strings.Contains(tmpl, "%") {
				t.Errorf("%s: %s must not contain format verbs: %q", l.Code, key, tmpl)
			}
			if got := T(l.Code, key); got != tmpl {
				t.Errorf("%s: T(%s) = %q, want the direct string %q", l.Code, key, got, tmpl)
			}
		}
		for _, key := range withWorkspace {
			tmpl, ok := direct[key]
			if !ok || strings.TrimSpace(tmpl) == "" {
				t.Errorf("%s: %s missing from the direct catalog", l.Code, key)
				continue
			}
			if n := strings.Count(tmpl, "%"); n != 1 || !strings.Contains(tmpl, "%s") {
				t.Errorf("%s: %s must contain exactly one %%s verb: %q", l.Code, key, tmpl)
				continue
			}
			got := T(l.Code, key, "/ws/demo")
			if !strings.Contains(got, "/ws/demo") || strings.Contains(got, "%!") {
				t.Errorf("%s: %s did not format cleanly: %q", l.Code, key, got)
			}
		}
		for _, pair := range [][2]string{
			{"trust_status_trusted", "trust_status_untrusted"},
			{"trust_allowed", "trust_revoked"},
			{"trust_action_allow", "trust_action_revoke"},
		} {
			if direct[pair[0]] == direct[pair[1]] {
				t.Errorf("%s: %s and %s are identical", l.Code, pair[0], pair[1])
			}
		}
	}

	if got := T("en", "trust_status_untrusted", "/ws"); !strings.Contains(got, "tighten") || !strings.Contains(got, "/trust") {
		t.Errorf("English trust_status_untrusted must explain tighten-only and point at /trust: %q", got)
	}
}
