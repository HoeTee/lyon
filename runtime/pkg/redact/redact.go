// Package redact forwards to the shared zero-dependency sdk/redact package
// to preserve backward compatibility for existing runtime callers.
package redact

import (
	"strings"

	sdkredact "github.com/king-ly01/lyon-sdk/redact"
)

const Placeholder = sdkredact.Placeholder

type sanitizedError struct {
	cause   error
	message string
}

func (e *sanitizedError) Error() string { return e.message }
func (e *sanitizedError) Unwrap() error { return e.cause }

// Error keeps sentinel matching intact while making the displayed message safe.
func Error(err error) error {
	if err == nil {
		return nil
	}
	if _, ok := err.(*sanitizedError); ok {
		return err
	}
	raw := err.Error()
	clean := Text(strings.ReplaceAll(raw, "\x00", ""))
	if clean == raw {
		return err
	}
	return &sanitizedError{cause: err, message: clean}
}

// ToolOutput keeps verbatim JSON mirrors in sync, even when decoding fails.
func ToolOutput(output string, data []byte) (string, []byte, error) {
	var clean []byte
	var err error
	if len(data) > 0 {
		clean, err = JSON(data)
		if err != nil {
			clean = nil
		}
		if output == string(data) {
			if err != nil {
				return Placeholder, nil, err
			}
			return string(clean), clean, nil
		}
	}
	return Text(strings.ReplaceAll(output, "\x00", "")), clean, err
}

// JSON redacts a single JSON value and strips NULs for PostgreSQL jsonb.
func JSON(in []byte) ([]byte, error) {
	return sdkredact.JSON(in)
}

// Text redacts known secret formats and high-entropy credential-like tokens.
func Text(in string) string {
	return sdkredact.Text(in)
}

// Bytes redacts a byte slice and returns a new redacted copy.
func Bytes(in []byte) []byte {
	return sdkredact.Bytes(in)
}
