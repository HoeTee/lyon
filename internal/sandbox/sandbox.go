// Package sandbox runs shell commands under Linux Landlock filesystem policies.
package sandbox

import (
	"fmt"
	"strings"
)

// Mode controls the Landlock filesystem policy applied to shell commands.
type Mode string

const (
	ModeWorkspaceWrite Mode = "workspace-write"
	ModeReadOnly       Mode = "read-only"
	ModeOff            Mode = "off"
)

// ParseMode normalizes raw and maps empty input to ModeWorkspaceWrite.
func ParseMode(raw string) (Mode, error) {
	m := Mode(strings.ToLower(strings.TrimSpace(raw)))
	switch m {
	case "":
		return ModeWorkspaceWrite, nil
	case ModeWorkspaceWrite, ModeReadOnly, ModeOff:
		return m, nil
	default:
		return "", fmt.Errorf("unknown sandbox mode %q", raw)
	}
}

// Strictness returns a relative ordering where higher values are more restrictive.
func Strictness(m Mode) int {
	switch m {
	case ModeReadOnly:
		return 2
	case ModeWorkspaceWrite:
		return 1
	default:
		return 0
	}
}

// Stricter returns whichever mode enforces the higher strictness level.
func Stricter(a, b Mode) Mode {
	if Strictness(b) > Strictness(a) {
		return b
	}
	return a
}
