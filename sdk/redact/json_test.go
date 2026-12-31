package redact

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

const queryToken = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789AZ"

func TestJSONEscapedAmpersand(t *testing.T) {
	const prefix = "https://example.org/search?q=go&"
	raw, err := json.Marshal(map[string]string{"url": prefix + "id=" + queryToken})
	if err != nil || !bytes.Contains(raw, []byte(`\u0026id=`)) {
		t.Fatal("expected an HTML-escaped query separator")
	}
	out, err := JSON(raw)
	if err != nil || !json.Valid(out) || bytes.Contains(out, []byte(queryToken)) {
		t.Fatal("invalid JSON or unredacted query token")
	}
	var hit map[string]string
	if err := json.Unmarshal(out, &hit); err != nil || hit["url"] != prefix+Placeholder {
		t.Fatal("expected the redacted URL to round-trip")
	}
}

func TestJSONValues(t *testing.T) {
	for _, tc := range []struct{ input, want string }{
		{` [9223372036854775807,0.12345678901234567890,1.20e+30,true,false,null,{},[]] `, `[9223372036854775807,0.12345678901234567890,1.20e+30,true,false,null,{},[]]`},
		{`"\"C:\\tmp\\\u96ea\""`, `"\"C:\\tmp\\雪\""`},
		{`{"a\u0000b":["x\u0000y","\\u0000",{"to\u0000ken":"abc"}]}`, `{"ab":["xy","\\u0000",{"token":"[REDACTED]"}]}`},
		{`{"credentials":["short",{"value":"tiny"},null,42,false]}`, `{"credentials":["[REDACTED]",{"value":"[REDACTED]"},null,"[REDACTED]","[REDACTED]"]}`},
		{`{"Authorization: Bea\u0000rer sk-` + queryToken + `":"x"}`, `{"Authorization: Bearer [REDACTED]":"[REDACTED]"}`},
		{`{"sk-b` + queryToken + `":2,"sk-a` + queryToken + `":1}`, `{"[REDACTED]":2}`},
		{`[{"note":"Authorization: Bea\u0000rer abc"}]`, `[{"note":"Authorization: Bearer [REDACTED]"}]`},
		{`null`, `null`},
	} {
		out, err := JSON([]byte(tc.input))
		if err != nil || string(out) != tc.want {
			t.Errorf("expected %s, got %s (err: %v)", tc.want, out, err)
		}
	}
}

func TestJSONSensitiveKeys(t *testing.T) {
	for _, key := range []string{"secret", "accessToken", "password", "passwd", "pwd", "API_KEY", "api_key", "api key", "apikey", "Authorization", "Set-Cookie", "credential", "private_key", "client_secret", "userAPIKey", "OAuthToken"} {
		out, err := JSON([]byte(`{"` + key + `":"x"}`))
		if err != nil || string(out) != `{"`+key+`":"[REDACTED]"}` {
			t.Errorf("failed to redact %s", key)
		}
	}
	for _, key := range []string{"tokenizer", "tokens_used", "tokenized", "accessTokenized", "secretary"} {
		input := `{"` + key + `":"x"}`
		if out, err := JSON([]byte(input)); err != nil || string(out) != input {
			t.Errorf("unexpected redaction of %s", key)
		}
	}
}

func TestJSONNumberLimits(t *testing.T) {
	integer := strings.Repeat("9", 131072)
	fraction := "0." + strings.Repeat("0", 16383)
	for _, input := range []string{integer, fraction, "1E+16000", "-1e-16000", integer + "0e-1", fraction + "1e1"} {
		if out, err := JSON([]byte(input)); err != nil || string(out) != input {
			t.Error("in-range number did not round-trip")
		}
	}
	for _, input := range []string{
		"1e131072", "1E+16001", "1e-16001", "1e999999999999999999999",
		integer + "0", integer + "e1", fraction + "0", fraction + "e-1",
		`{"pwd":[1e131072]}`, `{"n":1e131072,"n":0}`,
	} {
		if out, err := JSON([]byte(input)); err == nil || out != nil {
			t.Errorf("accepted out-of-range number: %.20s", input)
		}
	}
}

func TestJSONInput(t *testing.T) {
	for _, input := range []string{"", " \r\n\t"} {
		if out, err := JSON([]byte(input)); err != nil || out != nil {
			t.Error("expected nil, nil for empty input")
		}
	}
	for _, input := range []string{`not JSON`, `{"password":"x"`, `"\[REDACTED]"`, `{} []`, `true false`, `null junk`, "\"\x00\"", "\"\xff\""} {
		if out, err := JSON([]byte(input)); err == nil || out != nil {
			t.Error("invalid input must return nil and an error")
		}
	}
}
