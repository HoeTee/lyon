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
