package sharing

import (
	"context"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/king-ly01/lyonex/internal/tools"
)

func setup(t *testing.T) context.Context {
	t.Helper()
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func start(t *testing.T, cfg HostConfig) *Host {
	t.Helper()
	h, err := NewHost(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := h.Close(); err != nil {
			t.Error(err)
		}
	})
	return h
}

func receive[T any](t *testing.T, ctx context.Context, ch <-chan T) T {
	t.Helper()
	select {
	case v, ok := <-ch:
		if !ok {
			t.Fatal("channel closed early")
		}
		return v
	case <-ctx.Done():
		t.Fatal(ctx.Err())
		panic("unreachable")
	}
}

func TestDescriptorAndAuth(t *testing.T) {
	ctx := setup(t)
	for _, id := range []string{"", " ", "a b", "a/b", `a\b`, "a..b"} {
		if validateSessionID(id) == nil {
			t.Fatalf("accepted %q", id)
		}
	}
	link, err := AcquireOrAttach(ctx, "demo", time.Second, func() (*Host, error) { return NewHost(HostConfig{SessionID: "demo"}) })
	if err != nil {
		t.Fatal(err)
	}
	defer link.Host.Close()
	d, err := LoadDescriptor("demo")
	if err != nil || d != link.Descriptor {
		t.Fatalf("descriptor round trip: %v", err)
	}
	ip, _, err := net.SplitHostPort(d.Addr)
	if err != nil || ip != "127.0.0.1" || len(d.Token) != 64 {
		t.Fatal("invalid host descriptor")
	}
	dir, err := RuntimeDir()
	if err != nil {
		t.Fatal(err)
	}
	for file, mode := range map[string]os.FileMode{"": 0700, "demo.lock": 0600, "demo.json": 0600} {
		info, err := os.Stat(filepath.Join(dir, file))
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != mode {
			t.Errorf("%s: %o", file, info.Mode().Perm())
		}
	}
	for _, path := range []string{"state", "events", "messages", "approvals", "questions", "cancel"} {
		method := "POST"
		if path == "state" || path == "events" {
			method = "GET"
		}
		req, err := http.NewRequestWithContext(ctx, method, "http://"+d.Addr+"/v1/"+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != 401 {
			t.Errorf("%s: %s", path, res.Status)
		}
	}
	if _, ok := ProbeDescriptor(ctx, d); !ok {
		t.Fatal("live host failed probe")
	}
	d.SessionID = "other"
	if _, ok := ProbeDescriptor(ctx, d); ok {
		t.Fatal("wrong session passed probe")
	}
	d.SessionID = "demo"
	d.Token = ""
	if _, ok := ProbeDescriptor(ctx, d); ok {
		t.Fatal("missing token passed probe")
	}
}

func TestStreamingAndTurns(t *testing.T) {
	ctx := setup(t)
	turns := make(chan TurnRequest, 18)
	release := make(chan struct{})
	canceled := make(chan bool, 1)
	h := start(t, HostConfig{SessionID: "live", OnCancel: func() { canceled <- true }, OnTurn: func(c context.Context, r TurnRequest) {
		turns <- r
		select {
		case <-release:
		case <-c.Done():
		}
	}})
	c := NewAttachClient(h.Descriptor())
	a, ae := c.Subscribe(ctx)
	b, be := NewAttachClient(h.Descriptor()).Subscribe(ctx)
	for _, ch := range []<-chan Event{a, b} {
		if ev := receive(t, ctx, ch); ev.Type != EventSnapshot || ev.SessionID != "live" {
			t.Fatal(ev)
		}
	}
	h.Broadcast(Event{Type: EventTextDelta, Delta: "one\ntwo"})
	for _, ch := range []<-chan Event{a, b} {
		if ev := receive(t, ctx, ch); ev.Seq != 1 || ev.Delta != "one\ntwo" {
			t.Fatal(ev)
		}
	}
	if _, err := c.SendPrompt(ctx, "  "); err == nil {
		t.Fatal("accepted empty prompt")
	}
	if queued, err := c.SendPrompt(ctx, "peer"); queued || err != nil {
		t.Fatalf("first prompt: %v %v", queued, err)
	}
	if r := receive(t, ctx, turns); r.Local || r.Actor != c.ActorID || r.Prompt != "peer" {
		t.Fatal(r)
	}
	if err := h.SubmitLocalPrompt("local"); err != nil {
		t.Fatal(err)
	}
	for range 15 {
		if queued, err := c.SendPrompt(ctx, "later"); !queued || err != nil {
			t.Fatalf("queue: %v %v", queued, err)
		}
	}
	if _, err := c.SendPrompt(ctx, "overflow"); !errors.Is(err, ErrQueueFull) {
		t.Fatal(err)
	}
	if err := c.Cancel(ctx); err != nil {
		t.Fatal(err)
	}
	receive(t, ctx, canceled)
	close(release)
	if r := receive(t, ctx, turns); !r.Local || r.Prompt != "local" {
		t.Fatal(r)
	}
	if err := h.Close(); err != nil {
		t.Fatal(err)
	}
	for _, ch := range []<-chan Event{a, b} {
		if ev := receive(t, ctx, ch); ev.Type != EventHostClosing {
			t.Fatal(ev)
		}
	}
	for _, ch := range []<-chan error{ae, be} {
		if err := receive(t, ctx, ch); !errors.Is(err, ErrHostClosed) {
			t.Fatal(err)
		}
	}
}

func TestFirstResponder(t *testing.T) {
	ctx := setup(t)
	h := start(t, HostConfig{SessionID: "race"})
	a, b := NewAttachClient(h.Descriptor()), NewAttachClient(h.Descriptor())
	events, _ := a.Subscribe(ctx)
	receive(t, ctx, events)
	local := make(chan context.Context, 1)
	done := make(chan bool, 1)
	go func() {
		d, actor, err := h.RequestApproval(ctx, "write", "write", "file", func(c context.Context) (int, error) {
			local <- c
			<-c.Done()
			return 0, c.Err()
		})
		done <- d == 2 && actor == a.ActorID && err == nil
	}()
	promptCtx := receive(t, ctx, local)
	ev := receive(t, ctx, events)
	if ev.Type != EventApprovalRequest || ev.Approval == nil {
		t.Fatal(ev)
	}
	id := ev.Approval.ID
	if err := a.SendApproval(ctx, id, 2); err != nil {
		t.Fatal(err)
	}
	if promptCtx.Err() != context.Canceled {
		t.Fatal("local prompt still running")
	}
	if err := b.SendApproval(ctx, id, 1); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	if !receive(t, ctx, done) {
		t.Fatal("wrong approval winner")
	}
	if ev := receive(t, ctx, events); ev.Type != EventApprovalResolved || ev.Actor != a.ActorID || ev.Decision != 2 {
		t.Fatal(ev)
	}
	go func() {
		answer, actor, err := h.RequestQuestion(ctx, tools.QuestionRequest{Question: "name?"}, nil)
		done <- answer.Custom == "peer" && actor == b.ActorID && err == nil
	}()
	ev = receive(t, ctx, events)
	if ev.Type != EventQuestionRequest || ev.Question == nil {
		t.Fatal(ev)
	}
	if err := b.SendQuestion(ctx, ev.Question.ID, tools.QuestionResponse{Custom: "peer"}); err != nil {
		t.Fatal(err)
	}
	if !receive(t, ctx, done) {
		t.Fatal("wrong answer")
	}
	if ev := receive(t, ctx, events); ev.Type != EventQuestionResolved {
		t.Fatal(ev)
	}
	d, actor, err := h.RequestApproval(ctx, "read", "read", "", func(context.Context) (int, error) { return 1, nil })
	if err != nil || d != 1 || actor != "host" {
		t.Fatal(d, actor, err)
	}
	s, err := a.State(ctx)
	if err != nil || s.PendingApproval != nil || s.PendingQuestion != nil {
		t.Fatal(s, err)
	}
}

func TestTakeover(t *testing.T) {
	ctx := setup(t)
	makeHost := func() (*Host, error) { return NewHost(HostConfig{SessionID: "election"}) }
	old, err := AcquireOrAttach(ctx, "election", time.Second, makeHost)
	if err != nil {
		t.Fatal(err)
	}
	if err := old.Host.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadDescriptor("election"); !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	// Simulate a crash by restoring the descriptor of the stopped listener.
	if err := WithSessionLock("election", func(dir string) error { return SaveDescriptorLocked(dir, old.Descriptor) }); err != nil {
		t.Fatal(err)
	}
	const n = 8
	results := make(chan *Link, n)
	gate := make(chan struct{})
	for range n {
		go func() {
			<-gate
			link, err := AcquireOrAttach(ctx, "election", time.Second, makeHost)
			if err != nil {
				t.Error(err)
			}
			results <- link
		}()
	}
	close(gate)
	hosts, clients := 0, 0
	var token string
	for range n {
		link := receive(t, ctx, results)
		if link == nil {
			continue
		}
		if link.Mode == ModeHost {
			hosts++
			defer link.Host.Close()
		} else if link.Mode == ModeClient && link.Client != nil {
			clients++
		}
		if token != "" && token != link.Descriptor.Token {
			t.Error("split election")
		}
		token = link.Descriptor.Token
	}
	if hosts != 1 || clients != n-1 || token == old.Descriptor.Token {
		t.Fatalf("hosts=%d clients=%d", hosts, clients)
	}
	if err := WithSessionLock("election", func(dir string) error { return RemoveDescriptorIfMatchLocked(dir, "election", old.Descriptor.Token) }); err != nil {
		t.Fatal(err)
	}
	if d, err := LoadDescriptor("election"); err != nil || d.Token != token {
		t.Fatal("replacement descriptor lost")
	}
}
