package redact

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

var (
	camelBoundary   = regexp.MustCompile(`([\p{Ll}\p{N}])(\p{Lu})`)
	acronymBoundary = regexp.MustCompile(`(\p{Lu})(\p{Lu}\p{Ll})`)
	sensitiveWord   = regexp.MustCompile(`(?i)(^|[^\p{L}\p{N}])(secret|token|password|passwd|pwd|authorization|cookie|credentials?|(api|private)[^\p{L}\p{N}]*key)($|[^\p{L}\p{N}])`)
)

func sensitiveKey(key string) bool {
	key = camelBoundary.ReplaceAllString(key, "$1 $2")
	key = acronymBoundary.ReplaceAllString(key, "$1 $2")
	return sensitiveWord.MatchString(key)
}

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
	value, err = redactValue(value, false)
	if err != nil {
		return nil, err
	}
	out, err := json.Marshal(value)
	if err != nil || !json.Valid(out) {
		return nil, errors.New("redact: invalid JSON output")
	}
	return out, nil
}

// The decoder already checked the syntax. Shift the decimal point without
// rounding the mantissa or dropping trailing zeros from PostgreSQL's scale.
func validNumber(n json.Number) bool {
	mantissa := strings.TrimPrefix(n.String(), "-")
	exponent := 0
	if i := strings.IndexAny(mantissa, "eE"); i >= 0 {
		var err error
		exponent, err = strconv.Atoi(mantissa[i+1:])
		if err != nil || exponent < -16000 || exponent > 16000 {
			return false
		}
		mantissa = mantissa[:i]
	}
	whole, fraction, _ := strings.Cut(mantissa, ".")
	return len(whole)+exponent <= 131072 && len(fraction)-exponent <= 16383
}

func redactValue(value any, sensitive bool) (any, error) {
	switch v := value.(type) {
	case json.Number:
		if !validNumber(v) {
			return nil, errors.New("redact: JSON number out of range")
		}
	case string:
		if !sensitive {
			return Text(strings.ReplaceAll(v, "\x00", "")), nil
		}
	case []any:
		for i, item := range v {
			clean, err := redactValue(item, sensitive)
			if err != nil {
				return nil, err
			}
			v[i] = clean
		}
		return v, nil
	case map[string]any:
		clean := make(map[string]any, len(v))
		// Cleaning and redaction can merge keys; resolve collisions deterministically.
		for _, original := range slices.Sorted(maps.Keys(v)) {
			key := strings.ReplaceAll(original, "\x00", "")
			item, err := redactValue(v[original], sensitive || sensitiveKey(key))
			if err != nil {
				return nil, err
			}
			clean[Text(key)] = item
		}
		return clean, nil
	}
	if sensitive && value != nil {
		return Placeholder, nil
	}
	return value, nil
}
