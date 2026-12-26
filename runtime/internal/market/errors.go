package market

import (
	"fmt"
	"net/http"
)

const (
	ErrCodeUnsupportedSource    = "UNSUPPORTED_SOURCE"
	ErrCodeUnsupportedTransport = "UNSUPPORTED_TRANSPORT"
	ErrCodeSSRFBlocked          = "SSRF_BLOCKED"
	ErrCodeInvalidPackage       = "INVALID_PACKAGE"
	ErrCodeMCPUnreachable       = "MCP_UNREACHABLE"
)

const SupportedSourcesHint = "Supported formats: github:owner/repo[@ref], https://github.com/owner/repo[/tree/<ref>/<subpath>|/blob/<ref>/<subpath>/SKILL.md], https://skills.sh/<owner>/<repo>[/<skill>], <owner>/<repo>[@<skill>], direct https://.../SKILL.md, remote MCP URL (https://.../mcp or /sse), or mcp_servers_json ({\"mcpServers\": {...}})."

// MarketError represents a structured, user-facing capability market error with
// an explicit API error code and HTTP status for strict gateway error reporting.
type MarketError struct {
	Code       string
	HTTPStatus int
	Message    string
	Cause      error
}

func (e *MarketError) Error() string {
	return e.Message
}

func (e *MarketError) Unwrap() error {
	return e.Cause
}

func errUnsupportedSource(reason string) *MarketError {
	return &MarketError{
		Code:       ErrCodeUnsupportedSource,
		HTTPStatus: http.StatusBadRequest,
		Message:    fmt.Sprintf("%s. %s", reason, SupportedSourcesHint),
	}
}

func errSSRFBlocked(cause error, reason string) *MarketError {
	msg := reason
	if msg == "" && cause != nil {
		msg = cause.Error()
	}
	return &MarketError{
		Code:       ErrCodeSSRFBlocked,
		HTTPStatus: http.StatusBadRequest,
		Message:    msg,
		Cause:      cause,
	}
}

func errInvalidPackage(reason string, cause error) *MarketError {
	return &MarketError{
		Code:       ErrCodeInvalidPackage,
		HTTPStatus: http.StatusBadRequest,
		Message:    reason,
		Cause:      cause,
	}
}

func errMCPUnreachable(reason string, cause error) *MarketError {
	return &MarketError{
		Code:       ErrCodeMCPUnreachable,
		HTTPStatus: http.StatusBadGateway,
		Message:    reason,
		Cause:      cause,
	}
}
