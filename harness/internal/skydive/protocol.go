package skydive

import (
	"bytes"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// DefaultMaxReply matches dsh-skydive-win's desktop.mjs MAX_REPLY limit.
const DefaultMaxReply = 4000

// PanelExecutableName is the upstream stock WPF floating panel executable name.
const PanelExecutableName = "HarnessPanel.exe"

// IntegrityManifestName is the SHA-256 verification file shipped alongside HarnessPanel.exe.
const IntegrityManifestName = "integrity.json"

// IncomingMsg represents any NDJSON line sent from HarnessPanel.exe --plugin (stdout) to the bridge.
// Covers all upstream kinds: visibility, send, steer, interrupt, stop, new, takeover, answer, guide, cancel-guide.
type IncomingMsg struct {
	Kind     string   `json:"kind"`
	SID      string   `json:"sid,omitempty"`
	Key      string   `json:"key,omitempty"`
	Text     string   `json:"text,omitempty"`
	App      string   `json:"app,omitempty"`
	Note     string   `json:"note,omitempty"`
	Fast     bool     `json:"fast,omitempty"`
	Visible  bool     `json:"visible,omitempty"`
	Token    string   `json:"token,omitempty"`
	Allow    bool     `json:"allow,omitempty"`
	Cancel   bool     `json:"cancel,omitempty"`
	Selected []string `json:"selected,omitempty"`
	Custom   string   `json:"custom,omitempty"`
	Labels   []string `json:"labels,omitempty"`
}

// Activity describes the currently executing tool step shown in the floating bar.
type Activity struct {
	Icon  string `json:"icon"` // "click" | "screen" | "tool"
	Label string `json:"label"`
	Step  int    `json:"step"`
	App   string `json:"app,omitempty"`
}

// StateMsg is the outgoing "state" frame rendered by panel.cs / Conversation.cs.
// Note: steps MUST always be present (no omitempty) because Conversation.cs checks
// `canTake = Get(m, "steps") != null` to enable the Takeover button.
type StateMsg struct {
	Kind     string    `json:"kind"`
	SID      string    `json:"sid"`
	Model    string    `json:"model"`
	Title    string    `json:"title"`
	Busy     bool      `json:"busy"`
	Status   string    `json:"status"`
	Reply    string    `json:"reply"`
	Steps    int       `json:"steps"`
	Activity *Activity `json:"activity,omitempty"`
	Finished bool      `json:"finished"`
}

// AckMsg acknowledges a panel request key ("send", "steer", "interrupt", "stop", "new").
type AckMsg struct {
	Kind  string `json:"kind"`
	Key   string `json:"key"`
	Error string `json:"error"`
}

// QuestionMsg renders an interactive approval or question card inside HarnessPanel.exe.
type QuestionMsg struct {
	Kind    string   `json:"kind"`
	Token   string   `json:"token"`
	Title   string   `json:"title"`
	Detail  string   `json:"detail"`
	Secure  bool     `json:"secure"`
	Options []string `json:"options"`
	Multi   bool     `json:"multi"`
	Yes     string   `json:"yes"`
	No      string   `json:"no"`
	AppName string   `json:"appName,omitempty"`
	Icon    string   `json:"icon,omitempty"`
}

// DismissMsg closes any currently displayed question/approval card in HarnessPanel.exe.
type DismissMsg struct {
	Kind string `json:"kind"`
}

// GuidedMsg replies to a read-only "guide" request (Modes.cs).
type GuidedMsg struct {
	Kind  string `json:"kind"`
	Key   string `json:"key"`
	Index *int   `json:"index,omitempty"`
	Hint  string `json:"hint,omitempty"`
	Error string `json:"error,omitempty"`
}

// ControlMsg instructs HarnessPanel.exe to show, hide, or exit cleanly.
type ControlMsg struct {
	Kind string `json:"kind"`
	Op   string `json:"op"` // "show" | "hide" | "exit"
}

// FoldReply truncates long replies while preserving the head and tail with an explicit
// Chinese fold marker, matching dsh-skydive-win's fold(text, max) behavior safely on runes.
func FoldReply(text string, max int) string {
	if max <= 0 {
		max = DefaultMaxReply
	}
	runes := []rune(text)
	if len(runes) <= max {
		return text
	}
	keep := max - 48
	if keep < 0 {
		keep = 0
	}
	end := keep / 3
	if end > 160 {
		end = 160
	}
	headLen := keep - end
	if headLen < 0 {
		headLen = 0
	}
	head := string(runes[:headLen])
	tail := string(runes[len(runes)-end:])
	folded := fmt.Sprintf("%s…（已折叠 %d 字，尾段如下）\n…%s", head, len(runes)-keep, tail)
	outRunes := []rune(folded)
	if len(outRunes) > max {
		return string(outRunes[:max])
	}
	return folded
}

var (
	sha256LowerHexRe = regexp.MustCompile(`^[a-f0-9]{64}$`)
	cuaMethodCallRe  = regexp.MustCompile(`\.(\w+)\s*\(`)
)

var cuaMethodLabels = map[string]string{
	"click":         "点击控件",
	"drag":          "拖动",
	"scroll":        "滚动",
	"pressKey":      "按键",
	"typeText":      "输入文本",
	"setValue":      "填写内容",
	"paste":         "粘贴",
	"getAXState":    "查看界面",
	"getScreenshot": "截取窗口",
	"getApp":        "定位应用",
	"getState":      "查看桌面",
}

var toolActionLabels = map[string]string{
	"ask_user_question": "等待回答",
	"read":              "读取文件",
	"read_file":         "读取文件",
	"write":             "写入文件",
	"write_file":        "写入文件",
	"edit":              "编辑文件",
	"edit_file":         "编辑文件",
	"bash":              "运行命令",
	"exec":              "运行命令",
	"apply_patch":       "修改文件",
	"search":            "搜索",
	"web_search":        "搜索网页",
	"grep":              "搜索代码",
	"glob":              "查找文件",
}

// ClassifyToolActivity maps a Lyon tool invocation to a privacy-safe Skydive Activity label
// without leaking raw code, file paths, or typed input to the floating overlay.
func ClassifyToolActivity(name string, rawArgs any, step int) Activity {
	name = strings.TrimSpace(name)
	if strings.HasPrefix(strings.ToLower(name), "cua") {
		code := extractCUACode(rawArgs)
		var steps []string
		seen := make(map[string]bool)
		hasClick := false
		for _, m := range cuaMethodCallRe.FindAllStringSubmatch(code, -1) {
			if len(m) < 2 {
				continue
			}
			if label, ok := cuaMethodLabels[m[1]]; ok && !seen[label] {
				seen[label] = true
				steps = append(steps, label)
				if label == "点击控件" {
					hasClick = true
				}
			}
		}
		if len(steps) > 3 {
			steps = steps[len(steps)-3:]
		}
		label := strings.Join(steps, " · ")
		if label == "" {
			label = "操作电脑"
		}
		icon := "screen"
		if hasClick {
			icon = "click"
		}
		return Activity{Icon: icon, Label: label, Step: step}
	}

	if label, ok := toolActionLabels[strings.ToLower(name)]; ok {
		return Activity{Icon: "tool", Label: label, Step: step}
	}
	short := name
	if runes := []rune(short); len(runes) > 34 {
		short = string(runes[:34])
	}
	if short == "" {
		short = "工具"
	}
	return Activity{Icon: "tool", Label: "调用 " + short, Step: step}
}

func extractCUACode(rawArgs any) string {
	switch v := rawArgs.(type) {
	case string:
		var parsed map[string]any
		if json.Unmarshal([]byte(v), &parsed) == nil {
			if c, ok := parsed["code"].(string); ok {
				return c
			}
		}
		return v
	case map[string]any:
		if c, ok := v["code"].(string); ok {
			return c
		}
	}
	return ""
}

// VerifyPanelIntegrity reads <panelDir>/integrity.json (stripping any UTF-8 BOM),
// validates that its "HarnessPanel.exe" entry is a 64-char lowercase hex SHA-256 digest,
// and verifies the digest against <panelDir>/HarnessPanel.exe. Returns an error on any
// missing file, invalid manifest, or SHA-256 mismatch so tampered panels are never launched.
func VerifyPanelIntegrity(panelDir string) error {
	if strings.TrimSpace(panelDir) == "" {
		return errors.New("panel directory is required")
	}
	manifestPath := filepath.Join(panelDir, IntegrityManifestName)
	raw, err := os.ReadFile(manifestPath)
	if err != nil {
		return fmt.Errorf("缺少有效的面板校验清单: %w", err)
	}
	// Strip UTF-8 BOM (0xEF 0xBB 0xBF) produced by Windows PowerShell Set-Content -Encoding UTF8.
	raw = bytes.TrimPrefix(raw, []byte{0xEF, 0xBB, 0xBF})

	var manifest map[string]any
	if err := json.Unmarshal(raw, &manifest); err != nil {
		return fmt.Errorf("缺少有效的面板校验清单: %w", err)
	}
	wantRaw, ok := manifest[PanelExecutableName]
	if !ok {
		return errors.New("缺少面板摘要")
	}
	want, ok := wantRaw.(string)
	if !ok || !sha256LowerHexRe.MatchString(want) {
		return errors.New("缺少面板摘要")
	}

	exePath := filepath.Join(panelDir, PanelExecutableName)
	f, err := os.Open(exePath)
	if err != nil {
		return fmt.Errorf("面板校验失败：%w", err)
	}
	defer f.Close()

	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return fmt.Errorf("面板校验失败：%w", err)
	}
	got := hex.EncodeToString(h.Sum(nil))
	if subtle.ConstantTimeCompare([]byte(got), []byte(want)) != 1 {
		return fmt.Errorf("面板校验失败：%s 与发布清单不符（%s… ≠ %s…），已拒绝启动", PanelExecutableName, got[:12], want[:12])
	}
	return nil
}
