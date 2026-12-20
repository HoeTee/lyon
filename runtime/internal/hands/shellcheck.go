package hands

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"path"
	"strings"
	"sync"
	"time"

	"mvdan.cc/sh/v3/syntax"
)

const (
	RiskAllow = "ALLOW"
	RiskAsk   = "ASK"
	RiskDeny  = "DENY"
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

	script, isShell := extractShellScript(argv)
	if !isShell {
		// Direct argv execution: evaluate directly and also inspect via AST if shell-like.
		return classifyDirectArgv(mode, argv)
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

	return res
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

// ApprovalLedger enforces one-shot approval_id consumption bound to action_sha.
// Rejects replay of an already consumed approval_id and rejects reuse with a different action_sha.
type ApprovalLedger struct {
	mu      sync.Mutex
	entries map[string]approvalRecord
}

type approvalRecord struct {
	ActionSHA string
	Consumed  bool
	UpdatedAt time.Time
}

func NewApprovalLedger() *ApprovalLedger {
	return &ApprovalLedger{
		entries: make(map[string]approvalRecord),
	}
}

// Register optionally pre-binds an approval_id to a specific action_sha before execution.
func (l *ApprovalLedger) Register(approvalID, actionSHA string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if _, exists := l.entries[approvalID]; exists {
		return
	}
	l.entries[approvalID] = approvalRecord{
		ActionSHA: actionSHA,
		Consumed:  false,
		UpdatedAt: time.Now().UTC(),
	}
}

// VerifyAndConsume verifies approval_id and action_sha, consuming the one-shot approval atomically.
// Returns HandsError{Code: CodeEACCES} on missing approval, action_sha mismatch, or replay.
func (l *ApprovalLedger) VerifyAndConsume(approvalID, providedActionSHA, expectedActionSHA string) error {
	if strings.TrimSpace(approvalID) == "" {
		return newHandsError(CodeEACCES, "command requires approval_id", nil)
	}
	if providedActionSHA != "" && providedActionSHA != expectedActionSHA {
		return newHandsError(CodeEACCES, fmt.Sprintf("approval action_sha mismatch for %q", approvalID), nil)
	}

	l.mu.Lock()
	defer l.mu.Unlock()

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
		UpdatedAt: time.Now().UTC(),
	}
	return nil
}
