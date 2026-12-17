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

func TestToolLimitAndModelCacheStringsAreDirect(t *testing.T) {
	keys := []struct {
		key   string
		verbs int
	}{
		{"max_tool_calls_reached", 1},
		{"models_cache_refreshed", 2},
		{"models_cache_refresh_label", 0},
	}
	for _, l := range AllLanguages() {
		direct := catalog[l.Code]
		if len(direct) == 0 {
			t.Errorf("%s has no direct catalog", l.Code)
			continue
		}
		for _, k := range keys {
			tmpl, ok := direct[k.key]
			if !ok || strings.TrimSpace(tmpl) == "" {
				t.Errorf("%s: %s missing from the direct catalog", l.Code, k.key)
				continue
			}
			if l.Code != "en" && tmpl == catalog["en"][k.key] {
				t.Errorf("%s: %s is the English string: %q", l.Code, k.key, tmpl)
			}
			if strings.Count(tmpl, "%") != k.verbs || strings.Count(tmpl, "%d") != k.verbs {
				t.Errorf("%s: %s must contain exactly %d %%d verbs: %q", l.Code, k.key, k.verbs, tmpl)
				continue
			}
			if k.verbs == 0 {
				if got := T(l.Code, k.key); got != tmpl {
					t.Errorf("%s: T(%s) = %q, want the direct string %q", l.Code, k.key, got, tmpl)
				}
				continue
			}
			args, wants := []any{12, 345}, []string{"12", "345"}
			got := T(l.Code, k.key, args[:k.verbs]...)
			for _, want := range wants[:k.verbs] {
				if !strings.Contains(got, want) {
					t.Errorf("%s: %s did not format cleanly: %q", l.Code, k.key, got)
				}
			}
			if strings.Contains(got, "%") {
				t.Errorf("%s: %s left a format verb behind: %q", l.Code, k.key, got)
			}
		}
	}
}
