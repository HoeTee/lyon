package pluginbus

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

// Structured error codes emitted by pluginbus during schema validation, authorization,
// hook execution, and wire dispatch.
const (
	ErrCodeInvalidArgs         = "INVALID_ARGS"
	ErrCodePluginOutputInvalid = "PLUGIN_OUTPUT_INVALID"
	ErrCodeToolNotFound        = "PLUGIN_TOOL_NOT_FOUND"
	ErrCodeForbidden           = "FORBIDDEN"
	ErrCodeHookDenied          = "HOOK_DENIED"
	ErrCodeHookFailed          = "HOOK_FAILED"
	ErrCodeDispatchFailed      = "PLUGIN_DISPATCH_FAILED"
)

// ValidationError is a structured schema validation failure carrying a stable ErrorCode
// (INVALID_ARGS for input schema violations, PLUGIN_OUTPUT_INVALID for output violations).
type ValidationError struct {
	Code    string
	Target  string
	Message string
	Cause   error
}

func (e *ValidationError) Error() string {
	if e == nil {
		return ""
	}
	if e.Target != "" {
		return fmt.Sprintf("%s (%s): %s", e.Code, e.Target, e.Message)
	}
	return fmt.Sprintf("%s: %s", e.Code, e.Message)
}

func (e *ValidationError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Cause
}

// CompiledSchema wraps a precompiled jsonschema/v6 validator safe for concurrent use
// on the hot Invoke() path with zero per-call compilation overhead.
type CompiledSchema struct {
	name   string
	raw    json.RawMessage
	schema *jsonschema.Schema
}

// CompileSchema compiles a JSON Schema document into a reusable CompiledSchema.
// Empty, null, or empty-object ("{}") schemas return (nil, nil), indicating no schema constraint.
func CompileSchema(name string, raw json.RawMessage) (*CompiledSchema, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, nil
	}
	// Treat an empty schema object "{}" as unconstrained so tools without outputSchema remain zero-overhead.
	var probe map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &probe); err == nil && len(probe) == 0 {
		return nil, nil
	}

	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(trimmed))
	if err != nil {
		return nil, fmt.Errorf("parse json schema %q: %w", name, err)
	}

	c := jsonschema.NewCompiler()
	resourceName := sanitizeSchemaURI(name)
	if err := c.AddResource(resourceName, doc); err != nil {
		return nil, fmt.Errorf("register json schema %q: %w", name, err)
	}
	compiled, err := c.Compile(resourceName)
	if err != nil {
		return nil, fmt.Errorf("compile json schema %q: %w", name, err)
	}
	return &CompiledSchema{
		name:   name,
		raw:    append(json.RawMessage(nil), trimmed...),
		schema: compiled,
	}, nil
}

// Validate checks raw JSON bytes against the precompiled schema, returning a *ValidationError
// tagged with errCode (INVALID_ARGS or PLUGIN_OUTPUT_INVALID) if invalid.
func (s *CompiledSchema) Validate(raw json.RawMessage, errCode string) error {
	if s == nil || s.schema == nil {
		return nil
	}
	if errCode == "" {
		errCode = ErrCodeInvalidArgs
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return &ValidationError{
			Code:    errCode,
			Target:  s.name,
			Message: "empty JSON payload",
		}
	}
	inst, err := jsonschema.UnmarshalJSON(bytes.NewReader(trimmed))
	if err != nil {
		return &ValidationError{
			Code:    errCode,
			Target:  s.name,
			Message: fmt.Sprintf("invalid JSON: %v", err),
			Cause:   err,
		}
	}
	if err := s.schema.Validate(inst); err != nil {
		return &ValidationError{
			Code:    errCode,
			Target:  s.name,
			Message: err.Error(),
			Cause:   err,
		}
	}
	return nil
}

// Raw returns a copy of the original schema JSON bytes.
func (s *CompiledSchema) Raw() json.RawMessage {
	if s == nil || len(s.raw) == 0 {
		return nil
	}
	return append(json.RawMessage(nil), s.raw...)
}

func sanitizeSchemaURI(name string) string {
	clean := strings.TrimSpace(name)
	if clean == "" {
		clean = "schema"
	}
	var b strings.Builder
	b.WriteString("lyon://schema/")
	for _, r := range clean {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' || r == '.' || r == '/':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	b.WriteString(".json")
	return b.String()
}
