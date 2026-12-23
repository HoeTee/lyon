package tui

import (
	"cmp"
	"strings"

	"github.com/king-ly01/lyon-harness/internal/i18n"
)

// isZh reports whether the active TUI language is Chinese (zh-CN / zh-TW).
// Non-Chinese languages (en, ja, ko, es, ...) render English UI chrome so switching
// /settings lang to "en" (or other non-zh locales) immediately translates all chrome.
func (m *AppModel) isZh() bool {
	norm := i18n.NormalizeLang(cmp.Or(m.Lang, i18n.DefaultLang))
	return strings.HasPrefix(norm, "zh")
}

// t returns zh when the active language is Chinese, or en otherwise.
func (m *AppModel) t(zh, en string) string {
	if m.isZh() {
		return zh
	}
	return en
}

// inputPlaceholder builds the localized composer placeholder for the currently active Bot.
func (m *AppModel) inputPlaceholder() string {
	return "Message " + m.activeBotLabel() + "  ·  / commands  ·  " + m.t("Shift+Enter 换行", "Shift+Enter newline")
}

// syncInputPlaceholder refreshes the composer placeholder immediately (e.g. after switching Bot or language).
func (m *AppModel) syncInputPlaceholder() {
	m.input.SetPlaceholder(m.inputPlaceholder())
}
