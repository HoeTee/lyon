package hands

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/king-ly01/lyon-core/api/proto/handsv1"
	"github.com/king-ly01/lyon-core/internal/desktopconfig"
)

const desktopIdle = 30 * time.Minute

type desktopProcess struct {
	cmd  *exec.Cmd
	done chan struct{}
}

func (p *desktopProcess) alive() bool {
	if p == nil {
		return false
	}
	select {
	case <-p.done:
		return false
	default:
		return true
	}
}
func (p *desktopProcess) stop() {
	if !p.alive() {
		return
	}
	_ = p.cmd.Process.Signal(os.Interrupt)
	select {
	case <-p.done:
		return
	case <-time.After(500 * time.Millisecond):
	}
	_ = killProcessGroup(p.cmd.Process.Pid)
	<-p.done
}

type display struct {
	slot          int
	refs, viewers int
	last          time.Time
	x, wm, vnc    *desktopProcess
	extras        []*desktopProcess
	browser       *desktopBrowser
}

func (x *display) name() string { return fmt.Sprintf(":%d", 99+x.slot) }
func (x *display) addr() string { return fmt.Sprintf("127.0.0.1:%d", 5900+x.slot) }
func (x *display) command(ctx context.Context, name string, args ...string) *exec.Cmd {
	c := exec.CommandContext(ctx, name, args...)
	c.Env = buildExecEnv(map[string]string{"DISPLAY": x.name()})
	return c
}
func (x *display) start(c *exec.Cmd) (*desktopProcess, error) {
	configureExecProc(c)
	if err := c.Start(); err != nil {
		return nil, err
	}
	p := &desktopProcess{c, make(chan struct{})}
	go func() { _ = c.Wait(); _ = killProcessGroup(c.Process.Pid); close(p.done) }()
	return p, nil
}
func (x *display) stop() {
	x.vnc.stop()
	if x.browser != nil {
		_ = x.browser.in.Close()
		select {
		case <-x.browser.done:
		case <-time.After(time.Second):
			x.browser.stop()
		}
	}
	for _, p := range x.extras {
		p.stop()
	}
	x.wm.stop()
	x.x.stop()
}

type desktopManager struct {
	mu        sync.Mutex
	root      string
	limit     int
	displays  map[string]*display
	closed    atomic.Bool
	launch    func(context.Context, *display) error
	capture   func(context.Context, *display, bool) ([]byte, error)
	browserMu sync.Mutex
	browsers  map[*desktopBrowser]bool
	cookies   map[string]browserCookie
}

func newDesktopManager(root string) *desktopManager {
	limit := desktopconfig.MaxDisplays()
	return &desktopManager{root: root, limit: limit, displays: map[string]*display{}, launch: launchDisplay, capture: captureScreen, cookies: map[string]browserCookie{}, browsers: map[*desktopBrowser]bool{}}
}
func (m *desktopManager) expire(now time.Time, shutdown bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if shutdown {
		m.closed.Store(true)
	}
	for id, x := range m.displays {
		if shutdown || x.refs == 0 && now.Sub(x.last) >= desktopIdle {
			m.browserMu.Lock()
			delete(m.browsers, x.browser)
			x.stop()
			m.browserMu.Unlock()
			delete(m.displays, id)
		}
	}
}
func (m *desktopManager) run(ctx context.Context) {
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			m.expire(now, false)
		}
	}
}
func (m *desktopManager) acquire(ctx context.Context, bot string, cold bool) (*display, error) {
	if !desktopconfig.Enabled() {
		return nil, newHandsError(CodeEACCES, "desktop disabled", nil)
	}
	if cold {
		if !m.mu.TryLock() {
			return nil, nil
		}
	} else {
		m.mu.Lock()
	}
	defer m.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if m.closed.Load() || bot == "" || len(bot) > 128 {
		return nil, errors.New("invalid desktop")
	}
	x := m.displays[bot]
	if x != nil && x.x != nil && (!x.x.alive() || !x.wm.alive()) {
		if cold {
			return nil, nil
		}
		if x.refs > 0 {
			return nil, errors.New("display unavailable")
		}
		m.browserMu.Lock()
		delete(m.browsers, x.browser)
		x.stop()
		m.browserMu.Unlock()
		delete(m.displays, bot)
		x = nil
	}
	if x == nil {
		if cold {
			return nil, nil
		}
		var used [6]bool
		for _, other := range m.displays {
			used[other.slot] = true
		}
		slot := 0
		if bot != "default" {
			slot = 1
			for slot < len(used) && used[slot] {
				slot++
			}
		}
		if slot >= len(used) || len(m.displays) >= m.limit {
			return nil, errors.New("desktop limit reached")
		}
		x = &display{slot: slot}
		if err := m.launch(ctx, x); err != nil {
			x.stop()
			return nil, err
		}
		m.displays[bot] = x
	}
	x.refs++
	return x, nil
}
func (m *desktopManager) release(x *display, cold, viewer bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	x.refs--
	if !cold {
		x.last = time.Now()
	}
	if viewer {
		x.viewers--
		if x.viewers == 0 {
			x.vnc.stop()
			x.vnc = nil
		}
	}
}
func waitDesktop(ctx context.Context, p *desktopProcess, network, addr string) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	dial := net.Dialer{Timeout: 200 * time.Millisecond}
	for p.alive() {
		conn, err := dial.DialContext(ctx, network, addr)
		if err == nil {
			return conn, nil
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(30 * time.Millisecond):
		}
	}
	return nil, errors.New("desktop process exited")
}
func launchDisplay(ctx context.Context, x *display) error {
	socket := fmt.Sprintf("/tmp/.X11-unix/X%d", 99+x.slot)
	if _, err := os.Stat(socket); err == nil {
		return errors.New("display already occupied")
	}
	var err error
	x.x, err = x.start(x.command(context.Background(), "Xvfb", x.name(), "-screen", "0", "1280x800x24", "-nolisten", "tcp", "-noreset"))
	if err != nil {
		return err
	}
	c, err := waitDesktop(ctx, x.x, "unix", socket)
	if err != nil {
		return err
	}
	c.Close()
	if path, err := exec.LookPath("xsetroot"); err == nil {
		rootCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		_ = x.command(rootCtx, path, "-solid", "#14161a").Run()
		cancel()
	}
	x.wm, err = x.start(x.command(context.Background(), "openbox", "--sm-disable"))
	if err != nil {
		return err
	}
	startExtra := func(name string, args ...string) {
		path, err := exec.LookPath(name)
		if err != nil {
			return
		}
		if p, err := x.start(x.command(context.Background(), path, args...)); err == nil {
			x.extras = append(x.extras, p)
		}
	}
	startExtra("tint2")
	args := []string{"--disable-server", "--geometry=100x28+140+80"}
	if info, err := os.Stat("/workspace"); err == nil && info.IsDir() {
		args = append(args, "--working-directory=/workspace")
	}
	startExtra("xfce4-terminal", args...)
	return nil
}
func (m *desktopManager) attach(ctx context.Context, x *display) (net.Conn, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed.Load() {
		return nil, errors.New("desktop closed")
	}
	if !x.vnc.alive() {
		if existing, err := net.DialTimeout("tcp4", x.addr(), 100*time.Millisecond); err == nil {
			existing.Close()
			return nil, errors.New("desktop port occupied")
		}
		var err error
		x.vnc, err = x.start(x.command(context.Background(), "x11vnc", "-norc", "-display", x.name(), "-rfbport", strconv.Itoa(5900+x.slot), "-listen", "127.0.0.1", "-localhost", "-no6", "-nopw", "-shared", "-forever", "-noremote", "-rfbversion", "3.8"))
		if err != nil {
			return nil, err
		}
	}
	c, err := waitDesktop(ctx, x.vnc, "tcp4", x.addr())
	if err == nil {
		x.viewers++
	} else if x.viewers == 0 {
		x.vnc.stop()
		x.vnc = nil
	}
	return c, err
}
func captureScreen(ctx context.Context, x *display, thumbnail bool) ([]byte, error) {
	dir, err := os.MkdirTemp("", "desktop-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "screen.jpg")
	if err = x.command(ctx, "scrot", "-q", "80", path).Run(); err != nil {
		return nil, err
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if !thumbnail {
		return io.ReadAll(io.LimitReader(f, 2<<20))
	}
	src, err := jpeg.Decode(f)
	if err != nil {
		return nil, err
	}
	thumb := image.NewRGBA(image.Rect(0, 0, 320, 200))
	for y := 0; y < 200; y++ {
		for x := 0; x < 320; x++ {
			thumb.Set(x, y, src.At(x*4, y*4))
		}
	}
	var buf bytes.Buffer
	err = jpeg.Encode(&buf, thumb, nil)
	return buf.Bytes(), err
}

var keySpec = regexp.MustCompile(`^[a-zA-Z0-9_]+(\+[a-zA-Z0-9_]+){0,4}$`)

func (m *desktopManager) action(ctx context.Context, x *display, args json.RawMessage) error {
	var a struct {
		Action, URL, Text, Key string
		X, Y, Delta            int
		Duration               int `json:"duration_ms"`
	}
	if err := json.Unmarshal(args, &a); err != nil {
		return err
	}
	var cmd []string
	switch a.Action {
	case "wait":
		select {
		case <-time.After(time.Duration(max(0, min(5000, a.Duration))) * time.Millisecond):
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	case "open_url":
		u, err := url.Parse(a.URL)
		if err != nil || u.Hostname() == "" || u.User != nil || u.Scheme != "https" && u.Scheme != "http" || len(a.URL) > 8192 {
			return errors.New("invalid desktop URL")
		}
		return m.openURL(ctx, x, a.URL)
	case "click", "double_click":
		if a.X < 0 || a.X >= 1280 || a.Y < 0 || a.Y >= 800 {
			return errors.New("invalid coordinates")
		}
		count := "1"
		if a.Action == "double_click" {
			count = "2"
		}
		cmd = []string{"mousemove", strconv.Itoa(a.X), strconv.Itoa(a.Y), "click", "--repeat", count, "1"}
	case "type":
		if len(a.Text) > 8192 {
			return errors.New("text too long")
		}
		cmd = []string{"type", "--delay", "1", "--", a.Text}
	case "key":
		if len(a.Key) > 80 || !keySpec.MatchString(a.Key) {
			return errors.New("invalid key")
		}
		cmd = []string{"key", "--clearmodifiers", a.Key}
	case "scroll":
		button := "5"
		n := max(-30, min(30, a.Delta))
		if n < 0 {
			button = "4"
			n = -n
		}
		cmd = []string{"click", "--repeat", strconv.Itoa(max(1, n)), button}
	default:
		return errors.New("unsupported desktop action")
	}
	return x.command(ctx, "xdotool", cmd...).Run()
}
func (d *Daemon) handleDesktop(ctx context.Context, f *handsv1.HostFrame) (*handsv1.ResultFrame, error) {
	r := f.Desktop
	cold := r.Op == "thumbnail"
	if d.mode != ModeCloud || f.ReadOnly && !cold || (!cold && r.Op != "screenshot" && r.Op != "action") {
		return nil, newHandsError(CodeEACCES, "desktop denied", nil)
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	m := d.desktop
	x, err := m.acquire(ctx, r.BotID, cold)
	if err != nil {
		return nil, err
	}
	if x == nil {
		return &handsv1.ResultFrame{Status: "NOT_FOUND"}, nil
	}
	defer m.release(x, cold, false)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	res := &handsv1.ResultFrame{Status: "COMPLETED"}
	if r.Op == "action" {
		return res, m.action(ctx, x, r.Args)
	}
	data, err := m.capture(ctx, x, cold)
	if err != nil {
		return nil, err
	}
	mime := http.DetectContentType(data)
	if len(data) >= 2<<20 || mime != "image/png" && mime != "image/jpeg" {
		return nil, errors.New("invalid screenshot")
	}
	res.PayloadJSON, _ = json.Marshal(data)
	return res, nil
}
func (d *Daemon) streamDesktop(ctx context.Context, client handsv1.WorkspaceTunnelClient, r *handsv1.DesktopReq) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stream, err := client.DesktopStream(ctx)
	if err != nil {
		return
	}
	frame := func(kind string, data []byte) *handsv1.DesktopFrame {
		return &handsv1.DesktopFrame{WorkspaceID: d.cfg.WorkspaceID, BotID: r.BotID, StreamID: r.StreamID, Kind: kind, Data: data}
	}
	open := frame("OPEN", nil)
	x, err := d.desktop.acquire(ctx, r.BotID, false)
	var c net.Conn
	if err == nil {
		c, err = d.desktop.attach(ctx, x)
		defer d.desktop.release(x, false, err == nil)
	}
	if err != nil {
		open.Error = "desktop unavailable"
		_ = stream.Send(open)
		return
	}
	defer c.Close()
	if stream.Send(open) != nil {
		return
	}
	go func() {
		defer cancel()
		defer c.Close()
		for {
			f, err := stream.Recv()
			if err != nil || f.StreamID != r.StreamID || f.WorkspaceID != d.cfg.WorkspaceID || f.BotID != r.BotID || f.Kind != "DATA" || len(f.Data) > 1<<20 {
				return
			}
			_ = c.SetWriteDeadline(time.Now().Add(5 * time.Second))
			if _, err = c.Write(f.Data); err != nil {
				return
			}
		}
	}()
	for {
		buf := make([]byte, 32768)
		n, err := c.Read(buf)
		if n > 0 && stream.Send(frame("DATA", buf[:n])) != nil {
			return
		}
		if err != nil {
			_ = stream.Send(frame("CLOSE", nil))
			return
		}
	}
}
