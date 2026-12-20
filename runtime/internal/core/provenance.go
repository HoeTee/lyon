package core

import (
	"fmt"
	"regexp"
	"strings"
)

var spoofBracketRe = regexp.MustCompile(`(?i)\[\s*(from\b|system\b|human_origin\b|information_only\b)[^\]]*\]`)

// SanitizeUntrustedText neutralizes any forged provenance tags like "[From human · ...]"
// inside untrusted model, bot, swarm, or external tool outputs (Invariant I10).
func SanitizeUntrustedText(raw string) string {
	return spoofBracketRe.ReplaceAllStringFunc(raw, func(m string) string {
		inner := strings.TrimPrefix(m, "[")
		inner = strings.TrimSuffix(inner, "]")
		return "【quoted:" + inner + "】"
	})
}

// WrapProvenance formats an authoritative runtime-only provenance envelope around
// cross-bot messages, swarm reports, or human inputs.
func WrapProvenance(who, what, origin, body string) string {
	safeWho := strings.ReplaceAll(strings.ReplaceAll(who, "[", "("), "]", ")")
	safeWhat := strings.ReplaceAll(strings.ReplaceAll(what, "[", "("), "]", ")")
	safeOrigin := "INFORMATION_ONLY"
	if origin == "HUMAN_ORIGIN" {
		safeOrigin = "HUMAN_ORIGIN"
	}
	cleanBody := SanitizeUntrustedText(body)
	return fmt.Sprintf("[From %s · %s · %s]\n%s", safeWho, safeWhat, safeOrigin, cleanBody)
}
