package seams

import (
	"encoding/json"
	"testing"
	"unicode/utf8"
)

func TestFormatAndExtractSessionPreview(t *testing.T) {
	tests := []struct {
		name    string
		payload string
		want    string
	}{
		{
			name:    "strips provenance header and collapses whitespace",
			payload: `{"content":"[From human:u_1 · submit · HUMAN_ORIGIN]\n  Fix   the\n\tlogin   bug  "}`,
			want:    "Fix the login bug",
		},
		{
			name:    "truncates long ascii cleanly to max 48 runes",
			payload: `{"content":"This is a very long opening prompt that definitely exceeds forty-eight characters in total length"}`,
			want:    "This is a very long opening prompt that definit…",
		},
		{
			name:    "truncates multibyte CJK cleanly by runes",
			payload: `{"text":"[From human:u_1 · submit · HUMAN_ORIGIN]\n请帮我检查一下整个微服务架构里的数据库连接池配置、超时策略以及重试退避机制是否在高并发场景下存在潜在的死锁风险"}`,
			want:    "请帮我检查一下整个微服务架构里的数据库连接池配置、超时策略以及重试退避机制是否在高并发场景下存…",
		},
		{
			name:    "empty when no text",
			payload: `{}`,
			want:    "",
		},
		{
			name:    "exact 48 runes not truncated",
			payload: `{"content":"123456789012345678901234567890123456789012345678"}`,
			want:    "123456789012345678901234567890123456789012345678",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := ExtractSessionPreview(json.RawMessage(tc.payload))
			if got != tc.want {
				t.Fatalf("ExtractSessionPreview() = %q (runes=%d), want %q (runes=%d)",
					got, utf8.RuneCountInString(got), tc.want, utf8.RuneCountInString(tc.want))
			}
			if utf8.RuneCountInString(got) > MaxSessionPreviewRunes {
				t.Fatalf("preview exceeded %d runes: %d (%q)", MaxSessionPreviewRunes, utf8.RuneCountInString(got), got)
			}
		})
	}
}
