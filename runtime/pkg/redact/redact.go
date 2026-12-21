// Package redact forwards to the shared zero-dependency sdk/redact package
// to preserve backward compatibility for existing runtime callers.
package redact

import sdkredact "github.com/king-ly01/lyon-sdk/redact"

const Placeholder = sdkredact.Placeholder

// Text redacts known secret formats and high-entropy credential-like tokens.
func Text(in string) string {
	return sdkredact.Text(in)
}

// Bytes redacts a byte slice and returns a new redacted copy.
func Bytes(in []byte) []byte {
	return sdkredact.Bytes(in)
}
