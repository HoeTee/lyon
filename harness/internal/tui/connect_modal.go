package tui

import (
	"cmp"
	"fmt"
	"strconv"
	"strings"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
)

type connectState struct {
	step        string // presets | form | pick_models
	presets     []ProviderPresetOption
	presetIdx   int
	fieldIdx    int
	nameIn      textinput.Model
	urlIn       textinput.Model
	keyIn       textinput.Model
	ctxIn       textinput.Model
	manualIn    textinput.Model
	scopeGlobal bool
	apiType     string
	presetID    string

	probeNote  string
	probeErr   string
	latencyMs  int64
	discovered []string
	picked     map[string]bool
	pickIdx    int
}

func newConnectState() connectState {
	n := textinput.New()
	n.Placeholder = "供应商名称（如 deepseek / my-gateway）"
	n.CharLimit = 40

	u := textinput.New()
	u.Placeholder = "Base URL（如 https://api.deepseek.com/v1）"
	u.CharLimit = 256

	k := textinput.New()
	k.Placeholder = "API Key（掩码显示，本地不落盘）"
	k.EchoMode = textinput.EchoPassword
	k.EchoCharacter = '•'
	k.CharLimit = 256

	c := textinput.New()
	c.Placeholder = "上下文窗口（默认 128000）"
	c.CharLimit = 12

	man := textinput.New()
	man.Placeholder = "逗号分隔模型 ID（如 gpt-4o,deepseek-chat）"
	man.CharLimit = 256

	return connectState{
		step:     "presets",
		nameIn:   n,
		urlIn:    u,
		keyIn:    k,
		ctxIn:    c,
		manualIn: man,
		apiType:  "chat",
		picked:   map[string]bool{},
	}
}

func (m *AppModel) openConnectModal() tea.Cmd {
	pb, ok := m.backend.(PlatformBackend)
	if !ok {
		m.notice = "当前后端不支持 /connect 模型接入"
		return nil
	}
	m.connect = newConnectState()
	m.modal = "connect"
	m.input.Blur()
	m.busy = true
	m.notice = "正在加载模型供应商预设…"
	ctx := m.ctx
	return func() tea.Msg {
		presets, err := pb.ListProviderPresets(ctx)
		return result(func(m *AppModel) tea.Cmd {
			m.busy = false
			if err != nil {
				m.notice = "加载预设失败: " + err.Error()
				m.modal = ""
				return m.setFocus(FocusInput)
			}
			m.notice = ""
			m.connect.presets = presets
			m.connect.presetIdx = 0
			return nil
		})
	}
}

func (m *AppModel) focusConnectField(idx int) {
	m.connect.fieldIdx = idx
	m.connect.nameIn.Blur()
	m.connect.urlIn.Blur()
	m.connect.keyIn.Blur()
	m.connect.ctxIn.Blur()
	switch idx {
	case 0:
		m.connect.nameIn.Focus()
	case 1:
		m.connect.urlIn.Focus()
	case 2:
		m.connect.keyIn.Focus()
	case 3:
		m.connect.ctxIn.Focus()
	}
}

func (m *AppModel) connectKey(k tea.KeyMsg) tea.Cmd {
	key := k.String()
	c := &m.connect
	if key == "esc" {
		if c.step == "pick_models" {
			c.step = "form"
			m.focusConnectField(0)
			return nil
		}
		if c.step == "form" {
			c.step = "presets"
			return nil
		}
		m.modal = ""
		return m.setFocus(FocusInput)
	}

	switch c.step {
	case "presets":
		switch key {
		case "up", "k":
			if c.presetIdx > 0 {
				c.presetIdx--
			}
		case "down", "j":
			if c.presetIdx+1 < len(c.presets) {
				c.presetIdx++
			}
		case "enter":
			if len(c.presets) == 0 {
				return nil
			}
			pr := c.presets[c.presetIdx]
			c.presetID = pr.ID
			c.apiType = cmp.Or(pr.APIType, "chat")
			if pr.ID == "custom" {
				c.nameIn.SetValue("")
			} else {
				c.nameIn.SetValue(pr.ID)
			}
			c.urlIn.SetValue(pr.BaseURL)
			c.keyIn.SetValue("")
			c.ctxIn.SetValue("128000")
			c.manualIn.SetValue(strings.Join(pr.DefaultModels, ","))
			c.scopeGlobal = strings.EqualFold(m.UserRole, "admin")
			c.probeErr = ""
			c.step = "form"
			if pr.ID == "custom" {
				m.focusConnectField(0)
			} else {
				m.focusConnectField(2)
			}
		}
		return nil

	case "form":
		maxFields := 4
		if strings.EqualFold(m.UserRole, "admin") {
			maxFields = 5 // field 4 = GLOBAL vs USER toggle
		}
		switch key {
		case "tab", "down":
			m.focusConnectField((c.fieldIdx + 1) % maxFields)
			return nil
		case "shift+tab", "up":
			m.focusConnectField((c.fieldIdx - 1 + maxFields) % maxFields)
			return nil
		case " ":
			if c.fieldIdx == 4 && strings.EqualFold(m.UserRole, "admin") {
				c.scopeGlobal = !c.scopeGlobal
				return nil
			}
		case "enter":
			if c.fieldIdx == 4 && strings.EqualFold(m.UserRole, "admin") {
				c.scopeGlobal = !c.scopeGlobal
				return nil
			}
			if c.fieldIdx < 2 {
				m.focusConnectField(c.fieldIdx + 1)
				return nil
			}
			return m.runConnectProbe()
		}
		var cmd tea.Cmd
		switch c.fieldIdx {
		case 0:
			c.nameIn, cmd = c.nameIn.Update(k)
		case 1:
			c.urlIn, cmd = c.urlIn.Update(k)
		case 2:
			c.keyIn, cmd = c.keyIn.Update(k)
		case 3:
			c.ctxIn, cmd = c.ctxIn.Update(k)
		}
		return cmd

	case "pick_models":
		if len(c.discovered) == 0 {
			if key == "enter" {
				return m.saveConnectedProvider()
			}
			var cmd tea.Cmd
			c.manualIn, cmd = c.manualIn.Update(k)
			return cmd
		}
		switch key {
		case "up", "k":
			if c.pickIdx > 0 {
				c.pickIdx--
			}
		case "down", "j":
			if c.pickIdx+1 < len(c.discovered) {
				c.pickIdx++
			}
		case " ":
			id := c.discovered[c.pickIdx]
			c.picked[id] = !c.picked[id]
		case "enter":
			// If nothing explicitly toggled, pick current highlighted item
			hasAny := false
			for _, v := range c.picked {
				if v {
					hasAny = true
					break
				}
			}
			if !hasAny && c.pickIdx < len(c.discovered) {
				c.picked[c.discovered[c.pickIdx]] = true
			}
			return m.saveConnectedProvider()
		}
	}
	return nil
}

func (m *AppModel) runConnectProbe() tea.Cmd {
	if m.busy {
		return nil
	}
	pb, ok := m.backend.(PlatformBackend)
	if !ok {
		return nil
	}
	name := strings.TrimSpace(m.connect.nameIn.Value())
	baseURL := strings.TrimSpace(m.connect.urlIn.Value())
	apiKey := strings.TrimSpace(m.connect.keyIn.Value())
	if name == "" || baseURL == "" {
		m.connect.probeErr = "请填写供应商名称和 Base URL"
		return nil
	}
	m.busy = true
	m.connect.probeErr = ""
	m.notice = "正在测试连通性并发现模型…"
	ctx := m.ctx
	apiType := m.connect.apiType
	firstManual := ""
	if parts := strings.Split(m.connect.manualIn.Value(), ","); len(parts) > 0 {
		firstManual = strings.TrimSpace(parts[0])
	}
	return func() tea.Msg {
		pr, err := pb.ProbeProvider(ctx, baseURL, apiKey, apiType, firstManual)
		return result(func(m *AppModel) tea.Cmd {
			m.busy = false
			m.notice = ""
			if err != nil {
				m.connect.probeErr = err.Error()
				return nil
			}
			m.connect.latencyMs = pr.LatencyMs
			m.connect.probeNote = pr.Note
			m.connect.discovered = pr.DiscoveredModels
			m.connect.picked = map[string]bool{}
			m.connect.pickIdx = 0
			if !pr.OK {
				m.connect.probeErr = cmp.Or(pr.Error, "连通性测试失败，可修改地址/Key 重试，或手动输入模型 ID")
				// Still allow manual entry if upstream blocks /v1/models
				m.connect.step = "pick_models"
				m.connect.manualIn.Focus()
				return nil
			}
			if len(pr.DiscoveredModels) > 0 {
				m.connect.picked[pr.DiscoveredModels[0]] = true
			} else {
				m.connect.manualIn.Focus()
			}
			m.connect.step = "pick_models"
			return nil
		})
	}
}

func (m *AppModel) saveConnectedProvider() tea.Cmd {
	if m.busy {
		return nil
	}
	pb, ok := m.backend.(PlatformBackend)
	if !ok {
		return nil
	}
	var ids []string
	if len(m.connect.discovered) > 0 {
		for _, id := range m.connect.discovered {
			if m.connect.picked[id] {
				ids = append(ids, id)
			}
		}
	} else {
		for _, raw := range strings.Split(m.connect.manualIn.Value(), ",") {
			if s := strings.TrimSpace(raw); s != "" {
				ids = append(ids, s)
			}
		}
	}
	if len(ids) == 0 {
		m.connect.probeErr = "请至少选择或输入 1 个模型 ID"
		return nil
	}
	cw, _ := strconv.Atoi(strings.TrimSpace(m.connect.ctxIn.Value()))
	if cw <= 0 {
		cw = 128000
	}
	scope := "USER"
	if m.connect.scopeGlobal && strings.EqualFold(m.UserRole, "admin") {
		scope = "GLOBAL"
	}
	req := ConnectProviderReq{
		Name:            strings.TrimSpace(m.connect.nameIn.Value()),
		Preset:          m.connect.presetID,
		Scope:           scope,
		BaseURL:         strings.TrimSpace(m.connect.urlIn.Value()),
		APIType:         m.connect.apiType,
		APIKey:          strings.TrimSpace(m.connect.keyIn.Value()),
		ModelIDs:        ids,
		SetDefaultModel: ids[0],
		ContextWindow:   cw,
	}
	m.busy = true
	m.notice = "正在加密保存并热重载模型…"
	ctx := m.ctx
	return func() tea.Msg {
		savedIDs, err := pb.UpsertProvider(ctx, req)
		return result(func(m *AppModel) tea.Cmd {
			m.busy = false
			if err != nil {
				m.connect.probeErr = err.Error()
				m.notice = ""
				return nil
			}
			m.modal = ""
			m.setFocus(FocusInput)
			if len(savedIDs) > 0 {
				m.Model = savedIDs[0]
				m.notice = fmt.Sprintf("✓ 已接入 %d 个模型并热生效（默认: %s）", len(savedIDs), savedIDs[0])
			} else {
				m.notice = "✓ 供应商已保存并热生效"
			}
			return nil
		})
	}
}

func (m *AppModel) renderConnectBody(w int) (string, []string, string) {
	s := m.styles
	c := &m.connect
	var body []string
	switch c.step {
	case "presets":
		title := "/connect · 接入模型供应商 (OpenAI 兼容)"
		body = append(body, s.Muted.Render("所有 API Key 均在 Control Plane 加密存库并热生效，本机不落盘密钥："), "")
		for i, pr := range c.presets {
			line := fmt.Sprintf("%-26s  %s", pr.Name, pr.Description)
			line = clip(line, max(12, w-6))
			if i == c.presetIdx {
				body = append(body, s.Selected.Render("› "+line))
			} else {
				body = append(body, "  "+line)
			}
		}
		if len(c.presets) == 0 {
			body = append(body, s.Wait.Render(m.spin.View()+" 正在加载供应商预设…"))
		}
		return title, body, "↑↓ 选择 · Enter 下一步 · Esc 关闭"

	case "form":
		title := "/connect · 配置供应商地址与密钥"
		c.nameIn.Width = max(12, w-12)
		c.urlIn.Width = max(12, w-12)
		c.keyIn.Width = max(12, w-12)
		c.ctxIn.Width = max(12, w-12)
		body = append(body,
			s.Muted.Render("名称："), "  "+c.nameIn.View(),
			s.Muted.Render("Base URL："), "  "+c.urlIn.View(),
			s.Muted.Render("API Key："), "  "+c.keyIn.View(),
			s.Muted.Render("上下文窗口："), "  "+c.ctxIn.View(),
		)
		if strings.EqualFold(m.UserRole, "admin") {
			box := "[ ] 仅个人可见 (USER)"
			if c.scopeGlobal {
				box = "[✓] 团队全局共享 (GLOBAL)"
			}
			if c.fieldIdx == 4 {
				box = s.Selected.Render("› " + box)
			} else {
				box = "  " + box
			}
			body = append(body, "", s.Muted.Render("可见范围（Space 切换）："), box)
		}
		if m.busy {
			body = append(body, "", s.Wait.Render(m.spin.View()+" 正在测试连通性与自动发现模型…"))
		}
		if c.probeErr != "" {
			body = append(body, "", s.Bad.Render("× "+c.probeErr))
		}
		return title, body, "Tab 切换 · Enter 测试连通并发现模型 · Esc 返回"

	default: // pick_models
		title := "/connect · 选择要启用的模型"
		if c.probeErr == "" {
			body = append(body, s.Good.Render(fmt.Sprintf("✓ 连通成功 · %dms · 发现 %d 个模型", c.latencyMs, len(c.discovered))))
		} else {
			body = append(body, s.Wait.Render("! "+c.probeErr))
		}
		if c.probeNote != "" {
			body = append(body, s.Muted.Render(c.probeNote))
		}
		body = append(body, "")
		if len(c.discovered) > 0 {
			start := max(0, c.pickIdx-4)
			for i := start; i < min(len(c.discovered), start+9); i++ {
				id := c.discovered[i]
				mark := "[ ]"
				if c.picked[id] {
					mark = "[✓]"
				}
				row := clip(mark+" "+id, max(12, w-6))
				if i == c.pickIdx {
					row = s.Selected.Render("› " + row)
				} else {
					row = "  " + row
				}
				body = append(body, row)
			}
			return title, body, "↑↓ 移动 · Space 勾选/取消 · Enter 保存并热生效 · Esc 返回"
		}
		c.manualIn.Width = max(12, w-10)
		body = append(body, s.Muted.Render("手动输入模型 ID（逗号分隔）："), "  "+c.manualIn.View())
		return title, body, "Enter 保存并热生效 · Esc 返回"
	}
}
