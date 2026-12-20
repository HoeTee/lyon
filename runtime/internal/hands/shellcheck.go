package hands

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"mvdan.cc/sh/v3/syntax"
)

const (
	RiskAllow = "ALLOW"
	RiskAsk   = "ASK"
	RiskDeny  = "DENY"

	AuthByApproval = "authorized_by_approval"
	AuthByStanding = "authorized_by_standing"
)

// ShellCheckResult is the AST risk classification for an exec command.
type ShellCheckResult struct {
	Decision string
	Reason   string
	Commands []string
}

// ComputeActionSHA computes a canonical SHA-256 digest binding argv and cwd_rel.
func ComputeActionSHA(argv []string, cwdRel string) string {
	b, _ := json.Marshal(struct {
		Argv   []string `json:"argv"`
		CwdRel string   `json:"cwd_rel"`
	}{
		Argv:   argv,
		CwdRel: cwdRel,
	})
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// CheckCommand parses argv via mvdan.cc/sh/v3/syntax and classifies risk for LOCAL vs CLOUD mode.
func CheckCommand(mode string, argv []string) ShellCheckResult {
	mode = NormalizeMode(mode)
	if len(argv) == 0 {
		return ShellCheckResult{Decision: RiskDeny, Reason: "empty argv"}
	}

	if script, isWinShell := extractWindowsShellScript(argv); isWinShell {
		return checkWindowsScript(mode, script)
	}

	script, isShell := extractShellScript(argv)
	if !isShell {
		// Direct argv execution: evaluate directly and also inspect Windows/PowerShell patterns.
		if winRes := checkWindowsDirectArgv(mode, argv); winRes.Decision != RiskAllow {
			return winRes
		}
		return classifyDirectArgv(mode, argv)
	}

	// Also check for Windows/PowerShell dangerous patterns embedded in a shell script.
	winRes := checkWindowsScript(mode, script)
	if winRes.Decision == RiskDeny {
		return winRes
	}

	parser := syntax.NewParser(syntax.Variant(syntax.LangBash))
	prog, err := parser.Parse(strings.NewReader(script), "")
	if err != nil {
		// Unparseable shell script: deny if contains known fork-bomb signature, else fail-safe ASK.
		if looksLikeForkBombText(script) {
			return ShellCheckResult{Decision: RiskDeny, Reason: "fork bomb detected"}
		}
		return ShellCheckResult{Decision: RiskAsk, Reason: fmt.Sprintf("unparseable shell syntax: %v", err)}
	}

	res := ShellCheckResult{Decision: RiskAllow}
	elevate := func(dec, reason string) {
		if dec == RiskDeny {
			res.Decision = RiskDeny
			res.Reason = reason
			return
		}
		if dec == RiskAsk && res.Decision != RiskDeny {
			res.Decision = RiskAsk
			if res.Reason == "" {
				res.Reason = reason
			}
		}
	}

	syntax.Walk(prog, func(node syntax.Node) bool {
		if node == nil || res.Decision == RiskDeny {
			return false
		}
		switch n := node.(type) {
		case *syntax.FuncDecl:
			if isForkBombFunc(n) {
				elevate(RiskDeny, "fork bomb function detected")
				return false
			}

		case *syntax.BinaryCmd:
			// Detect curl/wget piped into a shell interpreter (curl ... | sh).
			if n.Op == syntax.Pipe || n.Op == syntax.PipeAll {
				leftCmds := collectCallNames(n.X)
				rightCmds := collectCallNames(n.Y)
				if containsAny(leftCmds, "curl", "wget", "fetch") &&
					containsAny(rightCmds, "sh", "bash", "zsh", "dash", "ash", "ksh", "python", "python3", "perl", "ruby") {
					elevate(RiskAsk, "piping remote download directly into interpreter")
				}
				if mode == ModeLocal && containsAny(rightCmds, "sh", "bash", "zsh", "xargs", "sudo") {
					elevate(RiskAsk, "pipe into shell or privileged command in LOCAL mode")
				}
			}

		case *syntax.Redirect:
			if n.Word != nil {
				target := wordString(n.Word)
				if isWriteRedirect(n.Op) {
					if isBlockDevicePath(target) {
						elevate(RiskDeny, fmt.Sprintf("raw device overwrite redirection to %q", target))
						return false
					}
					if mode == ModeLocal && isExternalDangerousPath(target) {
						elevate(RiskAsk, fmt.Sprintf("dangerous redirection outside workspace to %q in LOCAL mode", target))
					}
				}
			}

		case *syntax.CallExpr:
			args := make([]string, 0, len(n.Args))
			for _, w := range n.Args {
				args = append(args, wordString(w))
			}
			if len(args) == 0 {
				return true
			}
			// Strip leading env/command wrappers.
			args = unwrapCommandPrefix(args)
			if len(args) == 0 {
				return true
			}
			cmdName := path.Base(args[0])
			res.Commands = append(res.Commands, cmdName)

			sub := classifySingleCommand(mode, cmdName, args[1:])
			if sub.Decision != RiskAllow {
				elevate(sub.Decision, sub.Reason)
			}
		}
		return true
	})

	if winRes.Decision == RiskAsk && res.Decision == RiskAllow {
		res.Decision = RiskAsk
		res.Reason = winRes.Reason
		res.Commands = append(res.Commands, winRes.Commands...)
	}

	return res
}

func extractWindowsShellScript(argv []string) (string, bool) {
	if len(argv) < 2 {
		return "", false
	}
	base := strings.ToLower(path.Base(strings.ReplaceAll(argv[0], "\\", "/")))
	switch base {
	case "pwsh", "pwsh.exe", "powershell", "powershell.exe":
		for i := 1; i < len(argv)-1; i++ {
			f := strings.ToLower(strings.TrimSpace(argv[i]))
			if f == "-c" || f == "-command" || f == "/c" || f == "/command" ||
				f == "-enc" || f == "-encodedcommand" {
				if f == "-enc" || f == "-encodedcommand" {
					// Encoded PowerShell commands cannot be inspected cleanly -> always ASK.
					return "Invoke-Expression " + argv[i+1], true
				}
				return strings.Join(argv[i+1:], " "), true
			}
		}
	case "cmd", "cmd.exe":
		for i := 1; i < len(argv)-1; i++ {
			f := strings.ToLower(strings.TrimSpace(argv[i]))
			if f == "/c" || f == "/k" {
				return strings.Join(argv[i+1:], " "), true
			}
		}
	}
	return "", false
}

var (
	reWinFormatVolume = regexp.MustCompile(`(?i)(^|[;&|\s(])format-volume(\s|$|[;&|)])`)
	reWinClearDisk    = regexp.MustCompile(`(?i)(^|[;&|\s(])clear-disk(\s|$|[;&|)])`)
	reWinPipeIEX      = regexp.MustCompile(`(?i)(invoke-webrequest|iwr|invoke-restmethod|irm|curl|wget)[^;&\n]*\|\s*(invoke-expression|iex)(\s|$|[;&|)])`)
	reWinIEX          = regexp.MustCompile(`(?i)(^|[;&|\s(])(invoke-expression|iex)(\s|$|[;&|()\"'])`)
)

func checkWindowsDirectArgv(mode string, argv []string) ShellCheckResult {
	if len(argv) == 0 {
		return ShellCheckResult{Decision: RiskAllow}
	}
	joined := strings.Join(argv, " ")
	return checkWindowsScript(mode, joined)
}

func checkWindowsScript(mode, script string) ShellCheckResult {
	res := ShellCheckResult{Decision: RiskAllow}
	elevate := func(dec, reason, cmd string) {
		if cmd != "" {
			res.Commands = append(res.Commands, cmd)
		}
		if dec == RiskDeny {
			res.Decision = RiskDeny
			res.Reason = reason
			return
		}
		if dec == RiskAsk && res.Decision != RiskDeny {
			res.Decision = RiskAsk
			if res.Reason == "" {
				res.Reason = reason
			}
		}
	}

	if reWinFormatVolume.MatchString(script) {
		elevate(RiskDeny, "disk destructive PowerShell command Format-Volume", "Format-Volume")
		return res
	}
	if reWinClearDisk.MatchString(script) {
		elevate(RiskDeny, "disk destructive PowerShell command Clear-Disk", "Clear-Disk")
		return res
	}
	if reWinPipeIEX.MatchString(script) {
		elevate(RiskAsk, "piping remote download directly into PowerShell Invoke-Expression", "iex")
	} else if reWinIEX.MatchString(script) {
		elevate(RiskAsk, "dynamic PowerShell execution via Invoke-Expression/iex", "iex")
	}

	// Split chained statements on ';', '&&', '||', '|', newline for token-level inspection.
	segments := splitWindowsStatements(script)
	for _, seg := range segments {
		toks := tokenizeWindowsCommand(seg)
		if len(toks) == 0 {
			continue
		}
		cmdLower := strings.ToLower(path.Base(strings.ReplaceAll(toks[0], "\\", "/")))
		args := toks[1:]

		switch cmdLower {
		case "format-volume":
			elevate(RiskDeny, "disk destructive PowerShell command Format-Volume", "Format-Volume")
			return res
		case "clear-disk":
			elevate(RiskDeny, "disk destructive PowerShell command Clear-Disk", "Clear-Disk")
			return res
		case "remove-item", "ri":
			if hasPSFlag(args, "-recurse", "-r") && hasPSFlag(args, "-force", "-fo") {
				if hasWindowsCriticalPath(args) {
					elevate(RiskDeny, "catastrophic Remove-Item -Recurse -Force targeting critical path", "Remove-Item")
					return res
				}
				elevate(RiskAsk, "destructive PowerShell Remove-Item -Recurse -Force", "Remove-Item")
			}
		case "del", "erase":
			if hasCmdFlags(args, "/f", "/s", "/q") {
				if hasWindowsCriticalPath(args) {
					elevate(RiskDeny, "catastrophic del /f /s /q targeting critical path", "del")
					return res
				}
				elevate(RiskAsk, "destructive Windows del /f /s /q", "del")
			}
		case "rd", "rmdir":
			if hasCmdFlags(args, "/s", "/q") {
				if hasWindowsCriticalPath(args) {
					elevate(RiskDeny, "catastrophic rd /s /q targeting critical path", "rd")
					return res
				}
				elevate(RiskAsk, "destructive Windows rd /s /q", "rd")
			}
		case "invoke-expression", "iex":
			elevate(RiskAsk, "dynamic PowerShell execution via Invoke-Expression/iex", cmdLower)
		default:
			// Also apply Unix-level checks when cmd/pwsh invokes common commands like git push, rm -rf, etc.
			sub := classifySingleCommand(mode, cmdLower, args)
			if sub.Decision != RiskAllow {
				elevate(sub.Decision, sub.Reason, cmdLower)
			}
		}
	}

	return res
}

func splitWindowsStatements(s string) []string {
	var out []string
	var cur strings.Builder
	var quote rune
	runes := []rune(s)
	for i := 0; i < len(runes); i++ {
		r := runes[i]
		if quote != 0 {
			cur.WriteRune(r)
			if r == quote {
				quote = 0
			}
			continue
		}
		if r == '\'' || r == '"' {
			quote = r
			cur.WriteRune(r)
			continue
		}
		if r == ';' || r == '\n' || r == '\r' || r == '|' {
			out = append(out, cur.String())
			cur.Reset()
			continue
		}
		if r == '&' {
			out = append(out, cur.String())
			cur.Reset()
			continue
		}
		cur.WriteRune(r)
	}
	if cur.Len() > 0 {
		out = append(out, cur.String())
	}
	return out
}

func tokenizeWindowsCommand(seg string) []string {
	var toks []string
	var cur strings.Builder
	var quote rune
	for _, r := range seg {
		if quote != 0 {
			if r == quote {
				quote = 0
			} else {
				cur.WriteRune(r)
			}
			continue
		}
		if r == '\'' || r == '"' {
			quote = r
			continue
		}
		if r == ' ' || r == '\t' {
			if cur.Len() > 0 {
				toks = append(toks, cur.String())
				cur.Reset()
			}
			continue
		}
		cur.WriteRune(r)
	}
	if cur.Len() > 0 {
		toks = append(toks, cur.String())
	}
	return toks
}

func hasPSFlag(args []string, names ...string) bool {
	for _, a := range args {
		low := strings.ToLower(strings.TrimSpace(a))
		for _, n := range names {
			if low == n || strings.HasPrefix(low, n+":") {
				return true
			}
		}
	}
	return false
}

func hasCmdFlags(args []string, required ...string) bool {
	found := make(map[string]bool, len(required))
	for _, a := range args {
		low := strings.ToLower(strings.TrimSpace(a))
		for _, req := range required {
			if low == req {
				found[req] = true
			}
		}
	}
	for _, req := range required {
		if !found[req] {
			return false
		}
	}
	return true
}

func hasWindowsCriticalPath(args []string) bool {
	for _, a := range args {
		trimmed := strings.Trim(strings.TrimSpace(a), `"'`)
		if trimmed == "" || strings.HasPrefix(trimmed, "-") || (strings.HasPrefix(trimmed, "/") && len(trimmed) == 2) {
			continue
		}
		low := strings.ToLower(strings.ReplaceAll(trimmed, "/", `\`))
		switch low {
		case `\`, `\*`, `*`, `*.*`, `c:`, `c:\`, `c:\*`, `c:\windows`, `c:\windows\*`,
			`c:\users`, `c:\program files`, `c:\program files (x86)`,
			`~`, `~\`, `$home`, `${home}`, `$env:userprofile`, `%userprofile%`, `%systemroot%`, `..`, `..\`:
			return true
		}
		if strings.HasPrefix(low, `c:\windows\`) || strings.HasPrefix(low, `c:\program files\`) {
			return true
		}
	}
	return false
}

func extractShellScript(argv []string) (string, bool) {
	if len(argv) < 2 {
		return "", false
	}
	base := path.Base(argv[0])
	switch base {
	case "sh", "bash", "zsh", "dash", "ash", "ksh":
		for i := 1; i < len(argv)-1; i++ {
			flag := argv[i]
			if strings.HasPrefix(flag, "-") && !strings.HasPrefix(flag, "--") && strings.ContainsRune(flag, 'c') {
				return argv[i+1], true
			}
		}
	}
	return "", false
}

// commandStringForStanding extracts the canonical command string for StandingRule prefix matching.
func commandStringForStanding(argv []string) string {
	if s, ok := extractWindowsShellScript(argv); ok {
		return strings.TrimSpace(s)
	}
	if s, ok := extractShellScript(argv); ok {
		return strings.TrimSpace(s)
	}
	return strings.TrimSpace(strings.Join(argv, " "))
}

func classifyDirectArgv(mode string, argv []string) ShellCheckResult {
	args := unwrapCommandPrefix(argv)
	if len(args) == 0 {
		return ShellCheckResult{Decision: RiskAllow}
	}
	cmdName := path.Base(args[0])
	res := classifySingleCommand(mode, cmdName, args[1:])
	res.Commands = []string{cmdName}
	return res
}

func unwrapCommandPrefix(args []string) []string {
	for len(args) > 0 {
		base := path.Base(args[0])
		if base == "command" || base == "builtin" || base == "nohup" || base == "time" {
			args = args[1:]
			continue
		}
		if base == "env" {
			args = args[1:]
			for len(args) > 0 && (strings.Contains(args[0], "=") || strings.HasPrefix(args[0], "-")) {
				args = args[1:]
			}
			continue
		}
		break
	}
	return args
}

func classifySingleCommand(mode, cmdName string, args []string) ShellCheckResult {
	// Always DENY catastrophic commands in both LOCAL and CLOUD modes.
	switch {
	case cmdName == "rm":
		if isCatastrophicRM(args) {
			return ShellCheckResult{Decision: RiskDeny, Reason: "catastrophic rm targeting critical path"}
		}
		if mode == ModeLocal && hasRecursiveFlag(args) {
			return ShellCheckResult{Decision: RiskAsk, Reason: "recursive rm in LOCAL mode"}
		}
	case cmdName == "mkfs" || strings.HasPrefix(cmdName, "mkfs.") ||
		cmdName == "wipefs" || cmdName == "blkdiscard" || cmdName == "fdisk" || cmdName == "parted":
		return ShellCheckResult{Decision: RiskDeny, Reason: fmt.Sprintf("disk destructive command %q", cmdName)}
	case cmdName == "dd":
		for _, a := range args {
			if strings.HasPrefix(a, "of=/dev/") && !strings.HasPrefix(a, "of=/dev/null") {
				return ShellCheckResult{Decision: RiskDeny, Reason: fmt.Sprintf("disk overwrite via dd %q", a)}
			}
		}
		if mode == ModeLocal {
			return ShellCheckResult{Decision: RiskAsk, Reason: "dd in LOCAL mode"}
		}
	case cmdName == "shred":
		for _, a := range args {
			if isBlockDevicePath(a) {
				return ShellCheckResult{Decision: RiskDeny, Reason: "shred on block device"}
			}
		}
		if mode == ModeLocal {
			return ShellCheckResult{Decision: RiskAsk, Reason: "shred in LOCAL mode"}
		}
	case cmdName == "shutdown" || cmdName == "reboot" || cmdName == "poweroff" || cmdName == "halt":
		return ShellCheckResult{Decision: RiskDeny, Reason: fmt.Sprintf("system power command %q", cmdName)}
	case cmdName == "chmod" || cmdName == "chown":
		if hasRecursiveFlag(args) && targetsSystemRoot(args) {
			return ShellCheckResult{Decision: RiskDeny, Reason: fmt.Sprintf("recursive %s on system root", cmdName)}
		}
		if mode == ModeLocal {
			return ShellCheckResult{Decision: RiskAsk, Reason: fmt.Sprintf("%s in LOCAL mode", cmdName)}
		}
	case cmdName == "sudo" || cmdName == "su" || cmdName == "doas" || cmdName == "pkexec":
		return ShellCheckResult{Decision: RiskAsk, Reason: fmt.Sprintf("privilege escalation via %q", cmdName)}
	case cmdName == "git":
		sub := gitSubcommand(args)
		switch sub {
		case "push":
			return ShellCheckResult{Decision: RiskAsk, Reason: "git push requires approval"}
		case "reset":
			if containsArg(args, "--hard") && mode == ModeLocal {
				return ShellCheckResult{Decision: RiskAsk, Reason: "git reset --hard in LOCAL mode"}
			}
		case "clean":
			if mode == ModeLocal {
				return ShellCheckResult{Decision: RiskAsk, Reason: "git clean in LOCAL mode"}
			}
		}
	case cmdName == "curl" || cmdName == "wget" || cmdName == "ssh" || cmdName == "scp" || cmdName == "rsync":
		if mode == ModeLocal {
			return ShellCheckResult{Decision: RiskAsk, Reason: fmt.Sprintf("network command %q in LOCAL mode", cmdName)}
		}
	case cmdName == "docker" || cmdName == "kubectl" || cmdName == "helm" || cmdName == "terraform":
		if mode == ModeLocal {
			return ShellCheckResult{Decision: RiskAsk, Reason: fmt.Sprintf("infrastructure command %q in LOCAL mode", cmdName)}
		}
	case cmdName == "kill" || cmdName == "pkill" || cmdName == "killall":
		if mode == ModeLocal {
			return ShellCheckResult{Decision: RiskAsk, Reason: fmt.Sprintf("process kill command %q in LOCAL mode", cmdName)}
		}
	case cmdName == "eval":
		if mode == ModeLocal {
			return ShellCheckResult{Decision: RiskAsk, Reason: "eval in LOCAL mode"}
		}
	}

	return ShellCheckResult{Decision: RiskAllow}
}

func isCatastrophicRM(args []string) bool {
	if !hasRecursiveFlag(args) {
		return false
	}
	for _, a := range args {
		if strings.HasPrefix(a, "-") {
			continue
		}
		cleaned := strings.TrimSpace(a)
		switch cleaned {
		case "/", "/*", "~", "~/", "$HOME", "${HOME}", "..", "../", "/etc", "/usr", "/bin", "/sbin", "/lib", "/var", "/boot", "/dev", "/proc", "/sys", "/root":
			return true
		}
		if strings.HasPrefix(cleaned, "/etc/") || strings.HasPrefix(cleaned, "/usr/") ||
			strings.HasPrefix(cleaned, "/bin/") || strings.HasPrefix(cleaned, "/boot/") ||
			strings.HasPrefix(cleaned, "/dev/") {
			return true
		}
	}
	return false
}

func hasRecursiveFlag(args []string) bool {
	for _, a := range args {
		if a == "--" {
			break
		}
		if a == "--recursive" {
			return true
		}
		if strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "--") {
			if strings.ContainsAny(a[1:], "rR") {
				return true
			}
		}
	}
	return false
}

func targetsSystemRoot(args []string) bool {
	for _, a := range args {
		if a == "/" || a == "/*" {
			return true
		}
	}
	return false
}

func gitSubcommand(args []string) string {
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "-C" || a == "-c" || a == "--git-dir" || a == "--work-tree" {
			i++
			continue
		}
		if strings.HasPrefix(a, "-") {
			continue
		}
		return a
	}
	return ""
}

func containsArg(args []string, target string) bool {
	for _, a := range args {
		if a == target {
			return true
		}
	}
	return false
}

func isWriteRedirect(op syntax.RedirOperator) bool {
	switch op {
	case syntax.RdrOut, syntax.AppOut, syntax.RdrAll, syntax.AppAll, syntax.ClbOut, syntax.RdrInOut:
		return true
	}
	return false
}

func isBlockDevicePath(p string) bool {
	return strings.HasPrefix(p, "/dev/sd") ||
		strings.HasPrefix(p, "/dev/hd") ||
		strings.HasPrefix(p, "/dev/nvme") ||
		strings.HasPrefix(p, "/dev/vd") ||
		strings.HasPrefix(p, "/dev/xvd") ||
		strings.HasPrefix(p, "/dev/disk") ||
		strings.HasPrefix(p, "/dev/loop")
}

func isExternalDangerousPath(p string) bool {
	if p == "/dev/null" {
		return false
	}
	return strings.HasPrefix(p, "/etc/") ||
		strings.HasPrefix(p, "/usr/") ||
		strings.HasPrefix(p, "/bin/") ||
		strings.HasPrefix(p, "/sbin/") ||
		strings.HasPrefix(p, "/boot/") ||
		strings.HasPrefix(p, "/root/") ||
		strings.HasPrefix(p, "~/") ||
		strings.HasPrefix(p, "$HOME/") ||
		strings.HasPrefix(p, "${HOME}/")
}

func isForkBombFunc(fn *syntax.FuncDecl) bool {
	if fn == nil || fn.Name == nil || fn.Body == nil {
		return false
	}
	name := fn.Name.Value
	selfCalls := 0
	hasBackground := false
	syntax.Walk(fn.Body, func(node syntax.Node) bool {
		switch n := node.(type) {
		case *syntax.Stmt:
			if n.Background {
				hasBackground = true
			}
		case *syntax.CallExpr:
			if len(n.Args) > 0 && wordString(n.Args[0]) == name {
				selfCalls++
			}
		}
		return true
	})
	return selfCalls >= 2 && hasBackground
}

func looksLikeForkBombText(s string) bool {
	compact := strings.ReplaceAll(strings.ReplaceAll(s, " ", ""), "\t", "")
	return strings.Contains(compact, ":(){:|:&};:")
}

func collectCallNames(node syntax.Node) []string {
	var names []string
	syntax.Walk(node, func(n syntax.Node) bool {
		if ce, ok := n.(*syntax.CallExpr); ok && len(ce.Args) > 0 {
			args := make([]string, 0, len(ce.Args))
			for _, w := range ce.Args {
				args = append(args, wordString(w))
			}
			args = unwrapCommandPrefix(args)
			if len(args) > 0 {
				names = append(names, path.Base(args[0]))
			}
		}
		return true
	})
	return names
}

func containsAny(list []string, targets ...string) bool {
	for _, item := range list {
		for _, t := range targets {
			if item == t {
				return true
			}
		}
	}
	return false
}

func wordString(w *syntax.Word) string {
	if w == nil {
		return ""
	}
	var b strings.Builder
	for _, part := range w.Parts {
		switch p := part.(type) {
		case *syntax.Lit:
			b.WriteString(p.Value)
		case *syntax.SglQuoted:
			b.WriteString(p.Value)
		case *syntax.DblQuoted:
			for _, dp := range p.Parts {
				switch d := dp.(type) {
				case *syntax.Lit:
					b.WriteString(d.Value)
				case *syntax.ParamExp:
					if d.Param != nil {
						b.WriteString("$" + d.Param.Value)
					}
				}
			}
		case *syntax.ParamExp:
			if p.Param != nil {
				b.WriteString("$" + p.Param.Value)
			}
		}
	}
	return b.String()
}

// ApprovalLedger enforces one-shot approval_id consumption bound to action_sha,
// supports persistent atomic storage, approval retirement, and standing authorization rules.
type ApprovalLedger struct {
	mu            sync.Mutex
	entries       map[string]approvalRecord
	retired       map[string]retiredRecord
	standingRules map[string]StandingRule
	stateFile     string
	now           func() time.Time
}

type approvalRecord struct {
	ActionSHA string    `json:"action_sha"`
	Consumed  bool      `json:"consumed"`
	UpdatedAt time.Time `json:"updated_at"`
}

type retiredRecord struct {
	ApprovalID string    `json:"approval_id"`
	Reason     string    `json:"reason,omitempty"`
	RetiredAt  time.Time `json:"retired_at"`
}

// StandingRule grants scoped, time-bounded authorization for a command prefix (and optional cwd prefix).
type StandingRule struct {
	ID            string    `json:"id"`
	CommandPrefix string    `json:"command_prefix"`
	PathPrefix    string    `json:"path_prefix,omitempty"`
	ExpiresAt     time.Time `json:"expires_at,omitempty"`
}

type approvalLedgerSnapshot struct {
	Entries       map[string]approvalRecord `json:"entries"`
	Retired       map[string]retiredRecord  `json:"retired"`
	StandingRules map[string]StandingRule   `json:"standing_rules"`
}

// NewApprovalLedger creates an in-memory ApprovalLedger (preserved for backward compatibility).
func NewApprovalLedger() *ApprovalLedger {
	return NewPersistentApprovalLedger("")
}

// NewPersistentApprovalLedger creates an ApprovalLedger backed by filepath.Join(stateDir, "approvals.json")
// when stateDir is non-empty, reloading any previously persisted approvals, retirements, and standing rules.
func NewPersistentApprovalLedger(stateDir string) *ApprovalLedger {
	l := &ApprovalLedger{
		entries:       make(map[string]approvalRecord),
		retired:       make(map[string]retiredRecord),
		standingRules: make(map[string]StandingRule),
		now:           func() time.Time { return time.Now().UTC() },
	}
	if strings.TrimSpace(stateDir) != "" {
		l.stateFile = filepath.Join(stateDir, "approvals.json")
		l.load()
	}
	return l
}

func (l *ApprovalLedger) load() {
	if l.stateFile == "" {
		return
	}
	data, err := os.ReadFile(l.stateFile)
	if err != nil {
		return
	}
	var snap approvalLedgerSnapshot
	if err := json.Unmarshal(data, &snap); err != nil {
		return
	}
	if snap.Entries != nil {
		l.entries = snap.Entries
	}
	if snap.Retired != nil {
		l.retired = snap.Retired
	}
	if snap.StandingRules != nil {
		l.standingRules = snap.StandingRules
	}
}

// persistLocked atomically persists ledger state to approvals.json via temp-file + Sync() + Rename().
func (l *ApprovalLedger) persistLocked() error {
	if l.stateFile == "" {
		return nil
	}
	dir := filepath.Dir(l.stateFile)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	snap := approvalLedgerSnapshot{
		Entries:       l.entries,
		Retired:       l.retired,
		StandingRules: l.standingRules,
	}
	data, err := json.MarshalIndent(snap, "", "  ")
	if err != nil {
		return err
	}
	tmp := fmt.Sprintf("%s.tmp.%s", l.stateFile, randomHex(6))
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, l.stateFile); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// Register optionally pre-binds an approval_id to a specific action_sha before execution.
func (l *ApprovalLedger) Register(approvalID, actionSHA string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if _, isRetired := l.retired[approvalID]; isRetired {
		return
	}
	if _, exists := l.entries[approvalID]; exists {
		return
	}
	l.entries[approvalID] = approvalRecord{
		ActionSHA: actionSHA,
		Consumed:  false,
		UpdatedAt: l.now(),
	}
	_ = l.persistLocked()
}

// Retire permanently revokes an approval_id or standing rule ID and persists the retirement.
func (l *ApprovalLedger) Retire(approvalID string) error {
	return l.RetireWithReason(approvalID, "")
}

// RetireWithReason revokes an approval_id or standing rule ID with an optional audit reason.
func (l *ApprovalLedger) RetireWithReason(approvalID, reason string) error {
	id := strings.TrimSpace(approvalID)
	if id == "" {
		return newHandsError(CodeInvalidArg, "approval_id is required for retirement", nil)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.retired[id] = retiredRecord{
		ApprovalID: id,
		Reason:     reason,
		RetiredAt:  l.now(),
	}
	delete(l.standingRules, id)
	return l.persistLocked()
}

// IsRetired reports whether approvalID has been retired.
func (l *ApprovalLedger) IsRetired(approvalID string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	_, ok := l.retired[approvalID]
	return ok
}

// AddStandingRule persists a scoped standing authorization rule.
func (l *ApprovalLedger) AddStandingRule(rule StandingRule) error {
	rule.ID = strings.TrimSpace(rule.ID)
	rule.CommandPrefix = strings.TrimSpace(rule.CommandPrefix)
	rule.PathPrefix = strings.TrimSpace(rule.PathPrefix)
	if rule.ID == "" {
		return newHandsError(CodeInvalidArg, "standing rule id is required", nil)
	}
	if rule.CommandPrefix == "" {
		return newHandsError(CodeInvalidArg, "standing rule command_prefix is required", nil)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if _, isRetired := l.retired[rule.ID]; isRetired {
		return newHandsError(CodeEACCES, fmt.Sprintf("standing rule %q has been retired", rule.ID), nil)
	}
	l.standingRules[rule.ID] = rule
	return l.persistLocked()
}

// ListStandingRules returns currently active (non-expired, non-retired) standing rules.
func (l *ApprovalLedger) ListStandingRules() []StandingRule {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	out := make([]StandingRule, 0, len(l.standingRules))
	for _, r := range l.standingRules {
		if _, isRetired := l.retired[r.ID]; isRetired {
			continue
		}
		if !r.ExpiresAt.IsZero() && now.After(r.ExpiresAt) {
			continue
		}
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// AuthorizeStanding checks whether (cmd, cwd) is authorized by an active StandingRule.
// Returns (AuthByStanding, true) when matched, or ("", false) otherwise.
func (l *ApprovalLedger) AuthorizeStanding(cmd, cwd string) (string, bool) {
	cmdTrim := strings.TrimSpace(cmd)
	if cmdTrim == "" {
		return "", false
	}
	cwdNorm := normalizeStandingPath(cwd)

	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	for _, rule := range l.standingRules {
		if _, isRetired := l.retired[rule.ID]; isRetired {
			continue
		}
		if !rule.ExpiresAt.IsZero() && now.After(rule.ExpiresAt) {
			continue
		}
		if !matchesCommandPrefix(cmdTrim, rule.CommandPrefix) {
			continue
		}
		if !matchesPathPrefix(cwdNorm, rule.PathPrefix) {
			continue
		}
		return AuthByStanding, true
	}
	return "", false
}

func matchesCommandPrefix(cmd, prefix string) bool {
	pref := strings.TrimSpace(prefix)
	if pref == "" {
		return false
	}
	if cmd == pref {
		return true
	}
	if strings.HasPrefix(cmd, pref) {
		next := cmd[len(pref)]
		if next == ' ' || next == '\t' {
			return true
		}
		if (next == '/' || next == '\\') && strings.ContainsAny(pref, "/\\") {
			return true
		}
	}
	return false
}

func normalizeStandingPath(p string) string {
	s := strings.TrimSpace(strings.ReplaceAll(p, "\\", "/"))
	if s == "" {
		return "."
	}
	return path.Clean(s)
}

func matchesPathPrefix(cwdNorm, pathPrefix string) bool {
	if strings.TrimSpace(pathPrefix) == "" {
		return true
	}
	prefNorm := normalizeStandingPath(pathPrefix)
	if prefNorm == "." {
		return true
	}
	return cwdNorm == prefNorm || strings.HasPrefix(cwdNorm, prefNorm+"/")
}

// VerifyAndConsume verifies approval_id and action_sha, consuming the one-shot approval atomically.
// Returns HandsError{Code: CodeEACCES} on missing approval, retirement, action_sha mismatch, or replay.
func (l *ApprovalLedger) VerifyAndConsume(approvalID, providedActionSHA, expectedActionSHA string) error {
	if strings.TrimSpace(approvalID) == "" {
		return newHandsError(CodeEACCES, "command requires approval_id", nil)
	}
	if providedActionSHA != "" && providedActionSHA != expectedActionSHA {
		return newHandsError(CodeEACCES, fmt.Sprintf("approval action_sha mismatch for %q", approvalID), nil)
	}

	l.mu.Lock()
	defer l.mu.Unlock()

	if _, isRetired := l.retired[approvalID]; isRetired {
		return newHandsError(CodeEACCES, fmt.Sprintf("approval_id %q has been retired", approvalID), nil)
	}

	if rec, exists := l.entries[approvalID]; exists {
		if rec.Consumed {
			if rec.ActionSHA != expectedActionSHA {
				return newHandsError(CodeEACCES, fmt.Sprintf("approval_id %q already consumed for a different action_sha", approvalID), nil)
			}
			return newHandsError(CodeEACCES, fmt.Sprintf("approval_id %q replay rejected", approvalID), nil)
		}
		if rec.ActionSHA != "" && rec.ActionSHA != expectedActionSHA {
			return newHandsError(CodeEACCES, fmt.Sprintf("approval_id %q bound to different action_sha", approvalID), nil)
		}
	}

	l.entries[approvalID] = approvalRecord{
		ActionSHA: expectedActionSHA,
		Consumed:  true,
		UpdatedAt: l.now(),
	}
	_ = l.persistLocked()
	return nil
}
