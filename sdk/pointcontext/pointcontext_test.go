package pointcontext

import (
	"encoding/json"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"

	"github.com/king-ly01/lyon-sdk/redact"
)

func TestWireAllowlist(t *testing.T) {
	const want = `{"selection_mode":"rectangle","app_name":"画板"}`
	var in PointContext
	err := json.Unmarshal([]byte(want[:len(want)-1]+`,"url":"private","path":"private","x":1,"y":2,"hwnd":3,"pid":4,"full_screen":true,"extra":{}}`), &in)
	if err != nil {
		t.Fatal(err)
	}
	out, err := SanitizePointContext(in)
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(out)
	if err != nil || string(b) != want {
		t.Fatalf("unexpected wire fields: %s (%v)", b, err)
	}
}

func TestRejectInvalid(t *testing.T) {
	for _, in := range []PointContext{
		{AppName: "Editor"}, {SelectionMode: "screen", AppName: "Editor"},
		{SelectionMode: "snap", AppName: " \x00\t"},
		{SelectionMode: "snap", AppName: "Editor", WindowTitle: "\xff"},
		{SelectionMode: "snap", AppName: "Editor", AccessibleText: strings.Repeat("x", 16385)},
	} {
		if got, err := SanitizePointContext(in); err == nil || got != (PointContext{}) {
			t.Fatal("invalid input did not fail closed")
		}
	}
}

const fakeKey = "sk-" + "abcdefghijklmnopqr"

func TestSanitizePointContext(t *testing.T) {
	in := PointContext{SelectionMode: "snap", AppName: "Ed\x00it\u0080or", WindowTitle: "https://example.invalid/a", ControlType: "Text", ControlName: `C:\private\file`, AccessibleText: "雪\nhello\u202e"}
	got, err := SanitizePointContext(in)
	want := PointContext{SelectionMode: "snap", AppName: "Editor", WindowTitle: redact.Placeholder, ControlType: "Text", ControlName: redact.Placeholder, AccessibleText: "雪 hello"}
	if err != nil || got != want {
		t.Fatalf("got %+v, %v", got, err)
	}
	for _, text := range []string{fakeKey, "Authorization: Bearer sample", "Bea\x00rer\tsample", `"password":"short sample"`, "api key=sample", "password=abc", "/home/sample/file", "token=Bearer sample"} {
		got, err := SanitizePointContext(PointContext{"snap", text, text, text, text, text})
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range []string{got.AppName, got.WindowTitle, got.ControlName, got.ControlType, got.AccessibleText} {
			if !strings.Contains(s, redact.Placeholder) || strings.Contains(s, "sample") || strings.Contains(s, "abc") {
				t.Fatal("sensitive value survived")
			}
		}
	}
}

func TestCompoundCredentials(t *testing.T) {
	for _, text := range []string{
		"access_token=short", "refresh_token=abc", "api_key=1234", "client_secret=xyz",
		"id_token=a", "SERVICE-Access-Token=b", "app_private_key=c", "db-password=d",
	} {
		got, err := SanitizePointContext(PointContext{SelectionMode: "snap", AppName: "Editor", AccessibleText: text})
		if err != nil || got.AccessibleText != redact.Placeholder {
			t.Errorf("%s: expected full redaction, err=%v", strings.SplitN(text, "=", 2)[0], err)
		}
	}
	const ordinary = "monkey=banana token_count=3 tokenizer=word topsecret=label sort_key=name"
	got, err := SanitizePointContext(PointContext{SelectionMode: "snap", AppName: "Editor", AccessibleText: ordinary})
	if err != nil || got.AccessibleText != ordinary {
		t.Errorf("ordinary text changed: %q, %v", got.AccessibleText, err)
	}
}

func TestBounds(t *testing.T) {
	fill := func(n int) string { return strings.Repeat("雪", n/3) + strings.Repeat("a", n%3) }
	want := PointContext{"snap", fill(128), fill(256), fill(64), fill(128), fill(4096)}
	in := want
	in.AppName += "雪"
	in.WindowTitle += "雪"
	in.ControlType += "雪"
	in.ControlName += "雪"
	in.AccessibleText += "雪"
	if got, err := SanitizePointContext(in); err != nil || got != want {
		t.Fatal("incorrect field limits", err)
	}
	in.AccessibleText = strings.Repeat(".", 4085) + fakeKey
	got, err := SanitizePointContext(in)
	if err != nil || !strings.HasSuffix(got.AccessibleText, redact.Placeholder) {
		t.Fatal("token clipped before redaction")
	}
}

func FuzzSanitizePointContext(f *testing.F) {
	f.Add("snap", "雪\x00\n🙂")
	f.Add("rectangle", strings.Repeat("猫", 1366))
	f.Add("other", "\xff")
	f.Add("snap", "\xff")
	f.Fuzz(func(t *testing.T, mode, text string) {
		in := PointContext{SelectionMode: mode, AppName: "Editor", AccessibleText: text}
		got, err := SanitizePointContext(in)
		if err != nil {
			if got != (PointContext{}) {
				t.Fatal("partial output")
			}
		} else if got.SelectionMode != mode || (mode != "snap" && mode != "rectangle") || !utf8.ValidString(text) {
			t.Fatal("invalid input accepted")
		}
		// Always exercise a valid mode even when mutations corrupt both inputs.
		prefix := fakeKey + " Bearer sampleValue password=sampleValue "
		s := prefix + strings.ToValidUTF8(text, " ")
		if len(s) > 256 {
			s = strings.ToValidUTF8(s[:256], " ")
		}
		out, err := SanitizePointContext(PointContext{"rectangle", s, s, s, s, s})
		if err != nil {
			t.Fatal(err)
		}
		for _, field := range []struct {
			s string
			n int
		}{
			{got.AccessibleText, 4096}, {out.AppName, 128}, {out.WindowTitle, 256}, {out.ControlType, 64}, {out.ControlName, 128}, {out.AccessibleText, 4096},
		} {
			if !utf8.ValidString(field.s) || len(field.s) > field.n || utf8.RuneCountInString(field.s) > field.n || strings.IndexFunc(field.s, unicode.IsControl) >= 0 {
				t.Fatal("invalid sanitized field")
			}
		}
		for _, value := range []string{out.AppName, out.WindowTitle, out.ControlType, out.ControlName, out.AccessibleText} {
			if !strings.HasPrefix(value, strings.TrimSpace(strings.Repeat(redact.Placeholder+" ", 3))) {
				t.Fatal("injected secrets not redacted")
			}
		}
	})
}
