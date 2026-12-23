package tui

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/king-ly01/lyon-harness/internal/i18n"
)

const settingsRowCount = 5

func (m *AppModel) openSettingsModal() tea.Cmd {
	m.modal = "settings"
	m.settingsIdx = 0
	m.Theme = cmp.Or(m.Theme, ThemeEdge)
	m.Density = cmp.Or(m.Density, "rich")
	m.Lang = i18n.NormalizeLang(cmp.Or(m.Lang, i18n.DefaultLang))
	m.Effort = cmp.Or(m.Effort, "none")
	m.input.Blur()
	return nil
}

func cycleOption(options []string, current string, delta int) string {
	if len(options) == 0 {
		return current
	}
	idx := slices.Index(options, current)
	if idx < 0 {
		idx = 0
	}
	next := (idx + delta + len(options)) % len(options)
	return options[next]
}

func (m *AppModel) settingsKey(k tea.KeyMsg) tea.Cmd {
	key := k.String()
	switch key {
	case "esc":
		m.modal = ""
		if strings.Contains(m.notice, "config.json") {
			m.notice = ""
		}
		return m.setFocus(FocusInput)
	case "up", "k":
		m.settingsIdx = (m.settingsIdx + settingsRowCount - 1) % settingsRowCount
		return nil
	case "down", "j":
		m.settingsIdx = (m.settingsIdx + 1) % settingsRowCount
		return nil
	case "left", "h":
		return m.stepSetting(-1)
	case "right", "l", " ", "enter":
		return m.stepSetting(1)
	}
	return nil
}

func (m *AppModel) stepSetting(delta int) tea.Cmd {
	switch m.settingsIdx {
	case 0:
		m.Theme = cycleOption([]string{ThemeEdge, ThemeSigil}, cmp.Or(m.Theme, ThemeEdge), delta)
		m.styles = NewStyles(m.Theme)
	case 1:
		m.Density = cycleOption([]string{"rich", "compact", "plain"}, cmp.Or(m.Density, "rich"), delta)
	case 2:
		langs := i18n.AllLanguages()
		codes := make([]string, 0, len(langs))
		for _, l := range langs {
			codes = append(codes, l.Code)
		}
		m.Lang = cycleOption(codes, i18n.NormalizeLang(cmp.Or(m.Lang, i18n.DefaultLang)), delta)
		m.syncInputPlaceholder()
	case 3:
		m.ShowThinking = !m.ShowThinking
	case 4:
		m.Effort = cycleOption([]string{"none", "low", "medium", "high"}, cmp.Or(m.Effort, "none"), delta)
	}
	return m.saveSettings()
}

func (m *AppModel) applySettingsArgs(args []string) tea.Cmd {
	if len(args) < 2 {
		return m.openSettingsModal()
	}
	key := strings.ToLower(strings.TrimSpace(args[0]))
	val := strings.TrimSpace(args[1])
	switch key {
	case "theme":
		if val != ThemeEdge && val != ThemeSigil {
			m.notice = "用法: /settings theme edge|sigil"
			return nil
		}
		m.Theme = val
		m.styles = NewStyles(m.Theme)
	case "density":
		if val != "rich" && val != "compact" && val != "plain" {
			m.notice = "用法: /settings density rich|compact|plain"
			return nil
		}
		m.Density = val
	case "lang":
		m.Lang = i18n.NormalizeLang(val)
		m.syncInputPlaceholder()
	case "thinking", "show_thinking":
		switch strings.ToLower(val) {
		case "on", "true", "1":
			m.ShowThinking = true
		case "off", "false", "0":
			m.ShowThinking = false
		default:
			m.notice = "用法: /settings thinking on|off"
			return nil
		}
	case "effort":
		if val != "none" && val != "low" && val != "medium" && val != "high" {
			m.notice = "用法: /settings effort none|low|medium|high"
			return nil
		}
		m.Effort = val
	default:
		m.notice = "用法: /settings [theme|density|lang|thinking|effort <value>]"
		return nil
	}
	return m.saveSettings()
}

func (m *AppModel) saveSettings() tea.Cmd {
	upd := SettingsUpdate{
		Theme:        cmp.Or(m.Theme, ThemeEdge),
		Density:      cmp.Or(m.Density, "rich"),
		Lang:         i18n.NormalizeLang(cmp.Or(m.Lang, i18n.DefaultLang)),
		ShowThinking: m.ShowThinking,
		Effort:       cmp.Or(m.Effort, "none"),
	}
	sb, ok := m.backend.(SettingsBackend)
	if !ok {
		m.notice = m.t(
			"✓ 已自动保存至 ~/.config/lyonbruv/config.json · Esc 关闭",
			"✓ Auto-saved to ~/.config/lyonbruv/config.json · Esc close",
		)
		return nil
	}
	ctx := m.ctx
	return func() tea.Msg {
		err := sb.SaveSettings(ctx, upd)
		return result(func(m *AppModel) tea.Cmd {
			if err != nil {
				m.notice = m.t("保存设置失败: ", "Failed to save settings: ") + err.Error()
			} else {
				m.notice = m.t(
					"✓ 已自动保存至 ~/.config/lyonbruv/config.json · Esc 关闭",
					"✓ Auto-saved to ~/.config/lyonbruv/config.json · Esc close",
				)
			}
			return nil
		})
	}
}

func (m *AppModel) renderSettingsBody(w int) (string, []string, string) {
	s := m.styles
	thinkingVal := "off"
	if m.ShowThinking {
		thinkingVal = "on"
	}
	langCode := i18n.NormalizeLang(cmp.Or(m.Lang, i18n.DefaultLang))
	langLabel := fmt.Sprintf("%s (%s)", i18n.Lookup(langCode).NativeName, langCode)

	rows := []struct {
		label string
		value string
		hint  string
	}{
		{m.t("主题 (theme)", "Theme (theme)"), cmp.Or(m.Theme, ThemeEdge), "edge | sigil"},
		{m.t("排版密度 (density)", "Density (density)"), cmp.Or(m.Density, "rich"), "rich | compact | plain"},
		{m.t("界面语言 (lang)", "Language (lang)"), langLabel, m.t("切换界面语言", "Switch UI language")},
		{m.t("显示思考 (thinking)", "Thinking (thinking)"), thinkingVal, "on | off"},
		{m.t("推理强度 (effort)", "Effort (effort)"), cmp.Or(m.Effort, "none"), "none | low | medium | high"},
	}

	body := []string{
		s.Muted.Render(m.t(
			"所有偏好设置将自动持久化至 ~/.config/lyonbruv/config.json：",
			"All preferences auto-save to ~/.config/lyonbruv/config.json:",
		)),
		"",
	}
	for i, r := range rows {
		val := fmt.Sprintf("◀ %s ▶", r.value)
		line := fmt.Sprintf("%-20s  %-22s  %s", r.label, val, r.hint)
		line = clip(line, max(12, w-6))
		if i == m.settingsIdx {
			body = append(body, s.Selected.Render("› "+line))
		} else {
			body = append(body, "  "+line)
		}
	}
	if m.notice != "" {
		body = append(body, "", s.Good.Render(clip(clean(m.notice), w-4)))
	}
	return m.t("设置 (/settings)", "Settings (/settings)"),
		body,
		m.t("↑↓ 选择 · ←→/Space/Enter 切换并自动保存 · Esc 关闭", "↑↓ select · ←→/Space/Enter change & auto-save · Esc close")
}
