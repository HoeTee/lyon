// Package desktopconfig shares the workspace desktop policy across the gateway, provisioner and Hands.
package desktopconfig

import (
	"os"
	"strconv"
	"strings"
)

const (
	EnabledEnv = "WORKSPACE_DESKTOP_ENABLED"
	MaxEnv     = "WORKSPACE_DESKTOP_MAX_DISPLAYS"
	LegacyEnv  = "WORKSPACE_DESKTOP_LIMIT"
)

func Enabled() bool {
	raw := strings.TrimSpace(os.Getenv(EnabledEnv))
	if raw == "" {
		return true
	}
	enabled, err := strconv.ParseBool(raw)
	return err == nil && enabled
}

func MaxDisplays() int {
	raw := strings.TrimSpace(os.Getenv(MaxEnv))
	if raw == "" {
		raw = strings.TrimSpace(os.Getenv(LegacyEnv))
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 1 || n > 6 {
		return 4
	}
	return n
}
