package ui

import (
	"bytes"
	"strings"
	"testing"
	"time"
)

func TestBufferedMarkdown(t *testing.T) {
	var out bytes.Buffer
	sp := NewStreamPrinter(NewTestTerminal(bytes.NewReader(nil), &out, 100, 24, false), "en", false)
	sp.OnTextDelta("**first**")
	sp.Flush()
	sp.OnTextDelta("second")
	sp.Finish()
	if !strings.HasPrefix(out.String(), "first\nsecond\n") {
		t.Fatal(out.String())
	}
}

func TestQuietUsageSnapshot(t *testing.T) {
	for _, density := range []string{"rich", "compact"} {
		t.Run(density, func(t *testing.T) {
			var out bytes.Buffer
			term := NewTestTerminal(nil, &out, 80, 24, false)
			term.SetDisplay("/density", density)
			sp := NewStreamPrinter(term, "en", false)
			sp.OnTextDelta("**hel")
			sp.OnUsageStats(100, 10, 25)
			sp.OnUsageStats(100, 20, 25)
			if out.Len() != 0 {
				t.Fatalf("usage interrupted partial answer: %q", out.String())
			}
			sp.OnTextDelta("lo**")
			sp.Finish()
			if got := out.String(); !strings.HasPrefix(got, "hello\n") || strings.Count(got, "tokens") != 1 || !strings.Contains(got, "120 tokens") {
				t.Fatalf("expected complete answer then latest snapshot: %q", got)
			}
		})
	}
}

func TestStreamPrinterWaiting(t *testing.T) {
	var out bytes.Buffer
	term := NewTestTerminal(nil, &out, 80, 24, false)
	sp := NewStreamPrinter(term, "en", false)
	sp.ShowWaiting("思考中… (1.2s)")
	sp.ShowWaiting("思考中… (1.2s)")
	sp.SetStatusLine("running\n\x1b[31mtool\x1b[0m")
	if got := out.String(); strings.Contains(got, "\n") || !strings.Contains(got, "running tool") || strings.Count(got, "\r\x1b[K") != 3 {
		t.Fatalf("expected single transient row: %q", got)
	}
	out.Reset()
	sp.OnTextDelta("answer")
	sp.Finish()
	if got := out.String(); !strings.HasPrefix(got, "\r\x1b[2Kanswer\n") || strings.Count(got, "\n") != 2 {
		t.Fatalf("waiting must clear without a thought summary or extra footer rows: %q", got)
	}
	plain := NewTestTerminal(nil, &out, 80, 24, false)
	plain.SetDisplay("/density", "plain")
	for _, printer := range []*StreamPrinter{NewDiagnostics(term, "en", false), NewStreamPrinter(plain, "en", false), NewStreamPrinter(nil, "en", false)} {
		out.Reset()
		printer.ShowWaiting("思考中… (1.2s)")
		printer.SetStatusLine("waiting")
		if out.Len() != 0 {
			t.Fatal(out.String())
		}
	}
}

func TestStreamPrinterResetTurn(t *testing.T) {
	var out bytes.Buffer
	term := NewTestTerminal(nil, &out, 80, 24, false)
	sp := NewStreamPrinter(term, "en", false)
	sp.started = time.Now().Add(-time.Hour)
	sp.OnToolStart("old", "")
	sp.OnUsageStats(200, 2, 0)
	sp.OnTextDelta("unfinished")
	sp.OnThinkingDelta("hidden")
	out.Reset()
	term.SetDisplay("/density", "compact")
	before := time.Now()
	sp.ResetTurn()
	if out.String() != "\r\x1b[2K" || sp.Usage() != (Usage{}) || sp.started.Before(before) || sp.density != "compact" {
		t.Fatalf("stale turn state: output=%q usage=%+v start=%v density=%v", out.String(), sp.Usage(), sp.started, sp.density)
	}
	out.Reset()
	sp.CloseOpenTools("aborted")
	sp.OnTextDelta("new")
	sp.Finish()
	if got := out.String(); !strings.HasPrefix(got, "new\n") || strings.Contains(got, "tokens") {
		t.Fatalf("previous turn leaked: %q", got)
	}
}

func TestStreamPrinterCloseOpenTools(t *testing.T) {
	var out bytes.Buffer
	sp := NewStreamPrinter(NewTestTerminal(nil, &out, 80, 24, false), "en", false)
	for _, name := range []string{"read", "shell", "read", "read"} {
		sp.OnToolStart(name, "")
	}
	sp.OnToolEnd("read", "ok", nil)
	out.Reset()
	sp.CloseOpenTools("cancelled")
	sp.CloseOpenTools("again")
	got := out.String()
	if strings.Count(got, "cancelled") != 3 || strings.Count(got, "×") != 3 || strings.Count(got, "╰─ read") != 2 ||
		!strings.Contains(got, "╰─ shell") || strings.Index(got, "╰─ shell") > strings.Index(got, "╰─ read") || strings.Contains(got, "again") {
		t.Fatalf("expected outstanding calls closed once in start order: %q", got)
	}
}

func TestStreamPrinterRuntimeStatus(t *testing.T) {
	t.Run("OnUsageStats with cache read", func(t *testing.T) {
		var out bytes.Buffer
		term := NewTestTerminal(bytes.NewBuffer(nil), &out, 100, 24, false)
		sp := NewDiagnostics(term, "en", false)
		sp.OnUsageStats(3200, 480, 2800)

		got := out.String()
		for _, want := range []string{"3200 in", "480 out", "2800 cache read", "3680 total"} {
			if !strings.Contains(got, want) {
				t.Errorf("OnUsageStats output missing %q: %q", want, got)
			}
		}
		u := sp.Usage()
		if u.PromptTokens != 3200 || u.CompletionTokens != 480 || u.TotalTokens != 3680 {
			t.Fatalf("unexpected usage: %+v", u)
		}
		assertNoForbiddenSeqs(t, got)
	})

	t.Run("OnSessionFeed variants", func(t *testing.T) {
		var out bytes.Buffer
		term := NewTestTerminal(bytes.NewBuffer(nil), &out, 100, 24, true)
		sp := NewStreamPrinter(term, "en", false)
		sp.OnSessionFeed("inbox.opened", "APPROVAL: git push origin feat/auth")
		sp.OnSessionFeed("swarm.updated", "job_3 running=1 succeeded=1 failed=0")
		sp.OnSessionFeed("bot.created", "reviewer (th_2)")
		sp.OnSessionFeed("workspace.status", "ws_loc_1 RUNNING")

		plain := StripANSI(out.String())
		for _, want := range []string{
			"[inbox.opened] APPROVAL: git push origin feat/auth",
			"[swarm.updated] job_3 running=1 succeeded=1 failed=0",
			"[bot.created] reviewer (th_2)",
			"[workspace.status] ws_loc_1 RUNNING",
		} {
			if !strings.Contains(plain, want) {
				t.Errorf("OnSessionFeed output missing %q:\n%s", want, plain)
			}
		}
		assertNoForbiddenSeqs(t, out.String())
	})

	t.Run("OnWorkerProgress variants", func(t *testing.T) {
		var out bytes.Buffer
		term := NewTestTerminal(bytes.NewBuffer(nil), &out, 100, 24, false)
		sp := NewStreamPrinter(term, "en", false)
		sp.OnWorkerProgress("api-refactor", "RUNNING", "editing handlers")
		sp.OnWorkerProgress("unit-tests", "SUCCEEDED", "12 passed")
		sp.OnWorkerProgress("linter", "FAILED", "exit 1")

		got := out.String()
		for _, want := range []string{
			"[api-refactor] RUNNING · editing handlers",
			"[unit-tests] SUCCEEDED · 12 passed",
			"[linter] FAILED · exit 1",
		} {
			if !strings.Contains(got, want) {
				t.Errorf("OnWorkerProgress output missing %q:\n%s", want, got)
			}
		}
		assertNoForbiddenSeqs(t, got)
	})
}
