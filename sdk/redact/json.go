package redact

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

var sensitiveKey = regexp.MustCompile(`(?i)secret|token|password|passwd|api[_-]?key|authorization|cookie|credential|private[_-]?key`)

// JSON redacts a single JSON value and removes NULs from strings and keys
// for PostgreSQL jsonb. Empty or JSON-whitespace-only input returns nil, nil.
func JSON(in []byte) ([]byte, error) {
	dec := json.NewDecoder(bytes.NewReader(in))
	dec.UseNumber()
	var value any
	err := dec.Decode(&value)
	if err == io.EOF {
		return nil, nil
	}
	if err != nil || !utf8.Valid(in) || len(bytes.Trim(in[dec.InputOffset():], " \r\n\t")) != 0 {
		return nil, errors.New("redact: invalid JSON input")
	}
	out, err := json.Marshal(redactValue(value, false))
	if err != nil || !json.Valid(out) {
		return nil, errors.New("redact: invalid JSON output")
	}
	return out, nil
}

func redactValue(value any, sensitive bool) any {
	switch v := value.(type) {
	case string:
		if sensitive {
			return Placeholder
		}
		return Text(strings.ReplaceAll(v, "\x00", ""))
	case []any:
		for i, item := range v {
			v[i] = redactValue(item, sensitive)
		}
	case map[string]any:
		clean := make(map[string]any, len(v))
		// Keep collisions deterministic when removing NULs merges keys.
		for _, original := range slices.Sorted(maps.Keys(v)) {
			key := strings.ReplaceAll(original, "\x00", "")
			clean[key] = redactValue(v[original], sensitive || sensitiveKey.MatchString(key))
		}
		return clean
	}
	return value
}
