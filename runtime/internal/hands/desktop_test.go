package hands

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/king-ly01/lyon-core/api/proto/handsv1"
	"os/exec"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestCancelledDesktopGenerationCannotLaunch(t *testing.T) {
	d, _ := newTestDaemon(t, ModeCloud)
	ctx, cancel := context.WithCancel(t.Context())
	q := NewSendQueue(SendQueueMaxBytes)
	defer q.Close()
	var ops sync.WaitGroup
	launched := false
	d.desktop.launch = func(context.Context, *display) error { launched = true; return nil }
	d.desktop.mu.Lock()
	for _, op := range []string{"action", "screenshot"} {
		d.dispatchConnected(ctx, q, &ops, &handsv1.HostFrame{Desktop: &handsv1.DesktopReq{BotID: "b", Op: op}})
	}
	cancel()
	d.desktop.mu.Unlock()
	ops.Wait()
	if launched {
		t.Fatal("cancelled generation started desktop work")
	}
}

func TestDesktopPolicy(t *testing.T) {
	t.Setenv("WORKSPACE_DESKTOP_ENABLED", "false")
	t.Setenv("WORKSPACE_DESKTOP_LIMIT", "")
	t.Setenv("WORKSPACE_DESKTOP_MAX_DISPLAYS", "")
	d, _ := newTestDaemon(t, ModeCloud)
	if d.desktop.limit != 4 || slices.Contains(d.helloFrame().Hello.Caps, "desktop") {
		t.Fatal("invalid desktop defaults or disabled capability")
	}
	d.desktop.launch = func(context.Context, *display) error { t.Fatal("launched disabled desktop"); return nil }
	for _, op := range []string{"action", "screenshot", "thumbnail"} {
		f, _ := d.Dispatch(t.Context(), &handsv1.HostFrame{Desktop: &handsv1.DesktopReq{Op: op, BotID: "b"}})
		if f.Error == nil || f.Error.Code != CodeEACCES {
			t.Fatal(op, f)
		}
	}
	t.Setenv("WORKSPACE_DESKTOP_LIMIT", "2")
	if newDesktopManager("").limit != 2 {
		t.Fatal("legacy limit")
	}
	t.Setenv("WORKSPACE_DESKTOP_MAX_DISPLAYS", "1")
	if newDesktopManager("").limit != 1 {
		t.Fatal("canonical limit")
	}
}

func TestCookieConflictObservationOrder(t *testing.T) {
	cookie := func(value string) browserCookie {
		return browserCookie{"name": "session", "value": value, "expires": float64(100)}
	}
	id := cookieID(cookie("V"))
	snapshot := func(value string) map[string]browserCookie { return map[string]browserCookie{id: cookie(value)} }
	for _, deleted := range []bool{true, false} {
		var first browserCookie
		for _, reverse := range []bool{false, true} {
			m := newDesktopManager("")
			m.cookies = snapshot("V")
			a, b := &desktopBrowser{slot: 1, previous: snapshot("V")}, &desktopBrowser{slot: 2, previous: snapshot("V")}
			batch := []cookieObservation{{a, snapshot("W")}, {b, snapshot("X")}}
			if deleted {
				batch[1].current = map[string]browserCookie{}
			}
			if reverse {
				slices.Reverse(batch)
			}
			m.mergeCookies(batch)
			got := m.cookies[id]
			if deleted && got["expires"] != 1 || !deleted && got["value"] != "W" || reverse && !reflect.DeepEqual(first, got) {
				t.Fatal(first, got)
			}
			first = got
			m.mergeCookies([]cookieObservation{{b, snapshot("later")}})
			if m.cookies[id]["value"] != "later" {
				t.Fatal("older poll won")
			}
		}
	}
}

func TestDisplayStopReapsExtras(t *testing.T) {
	x := &display{}
	stopped := &desktopProcess{done: make(chan struct{})}
	close(stopped.done)
	x.extras = []*desktopProcess{nil, stopped}
	for range 2 {
		p, err := x.start(exec.Command("sleep", "30"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(p.stop)
		x.extras = append(x.extras, p)
	}
	live := x.extras[2:]
	x.stop()
	for _, p := range live {
		if p.alive() || p.cmd.ProcessState == nil {
			t.Errorf("extra process %d not reaped", p.cmd.Process.Pid)
		}
	}
}

func TestLazyDesktopSlotIsolationAndReaping(t *testing.T) {
	t.Setenv("WORKSPACE_DESKTOP_LIMIT", "6")
	d, _ := newTestDaemon(t, ModeCloud)
	m := d.desktop
	defer m.expire(time.Now(), true)
	local, _ := newTestDaemon(t, ModeLocal)
	if !slices.Contains(d.helloFrame().Hello.Caps, "desktop") || slices.Contains(local.helloFrame().Hello.Caps, "desktop") {
		t.Fatal("caps")
	}
	launches := 0
	m.launch = func(_ context.Context, x *display) error { launches++; return nil }
	m.capture = func(_ context.Context, x *display, cold bool) ([]byte, error) {
		if x.name() != ":100" || x.addr() != "127.0.0.1:5901" {
			t.Fatal(x)
		}
		return []byte("\x89PNG\r\n\x1a\n"), nil
	}
	call := func(op string) *handsv1.DaemonFrame {
		f, _ := d.Dispatch(t.Context(), &handsv1.HostFrame{Desktop: &handsv1.DesktopReq{BotID: "bot", Op: op}})
		return f
	}
	if call("thumbnail").Result.Status != "NOT_FOUND" || launches != 0 {
		t.Fatal("cold read launched display")
	}
	if call("screenshot").Result == nil || call("thumbnail").Result == nil || launches != 1 {
		t.Fatal(launches)
	}
	x, err := m.acquire(t.Context(), "default", false)
	if err != nil || x.name() != ":99" {
		t.Fatal(err)
	}
	for i := 2; i < 6; i++ {
		y, err := m.acquire(t.Context(), fmt.Sprint(i), false)
		if err != nil || y.slot != i {
			t.Fatal(i, err)
		}
		m.release(y, false, false)
	}
	if _, err = m.acquire(t.Context(), "overflow", false); err == nil {
		t.Fatal("uncapped")
	}
	m.expire(time.Now().Add(time.Hour), false)
	if len(m.displays) != 1 {
		t.Fatal(m.displays)
	}
	p, err := x.start(exec.Command("sleep", "30"))
	if err != nil {
		t.Fatal(err)
	}
	x.vnc = p
	x.viewers = 1
	m.release(x, false, true)
	if p.alive() || x.vnc != nil {
		t.Fatal("encoder not reaped")
	}
	m.expire(time.Now().Add(time.Hour), false)
	if len(m.displays) != 0 {
		t.Fatal("display leaked")
	}
	t.Setenv("WORKSPACE_DESKTOP_LIMIT", "1")
	small := newDesktopManager(t.TempDir())
	small.launch = m.launch
	if _, err := small.acquire(t.Context(), "bot", false); err != nil {
		t.Fatal(err)
	}
	if _, err := small.acquire(t.Context(), "default", false); err == nil {
		t.Fatal("configured display limit ignored")
	}
}
func TestDesktopActionBindings(t *testing.T) {
	x := &display{slot: 2}
	if !slices.Contains(x.command(t.Context(), "true").Env, "DISPLAY=:101") {
		t.Fatal("display not bound")
	}
	m := newDesktopManager(t.TempDir())
	for _, raw := range []string{`{"action":"open_url","url":"file:///etc/passwd"}`, `{"action":"key","key":"--file"}`, `{"action":"click","x":1280}`} {
		if m.action(t.Context(), x, json.RawMessage(raw)) == nil {
			t.Fatal(raw)
		}
	}
}
func TestDSecOutputAndPrivateEnv(t *testing.T) {
	d, _ := newTestDaemon(t, ModeCloud)
	for _, k := range []string{"LYON_TEST", "WS_TOKEN", "TUNNEL_TOKEN", "PAIR_TOKEN"} {
		t.Setenv(k, "marker")
	}
	run := func(cmd string) (*handsv1.DaemonFrame, []*handsv1.DaemonFrame) {
		return d.Dispatch(t.Context(), &handsv1.HostFrame{Exec: &handsv1.ExecRequest{Argv: []string{"sh", "-c", cmd}, EnvExtra: map[string]string{"LYON_STATE_DIR": "marker", "WS_TOKEN": "marker"}}})
	}
	out, _ := run("env")
	if out.Error != nil || strings.Contains(string(out.Result.PayloadJSON), "marker") || strings.Contains(string(out.Result.PayloadJSON), "LYON_") {
		t.Fatal("private environment exposed")
	}
	if denied, _ := run("cat " + d.stateDir + "/steps.json"); denied.Error == nil {
		t.Fatal("state read accepted")
	}
	out, events := run("head -c 150000 /dev/zero; head -c 180000 /dev/zero >&2")
	total := 0
	for _, ev := range events {
		if ev.Output != nil {
			total += len(ev.Output.Chunk)
		}
	}
	if out.Error != nil || total != MaxCommandOutputBytes || out.Result.OutputOffset != MaxCommandOutputBytes {
		t.Fatal(out.Error, total)
	}
}
