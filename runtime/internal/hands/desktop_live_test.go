//go:build linux

package hands

import (
	"bytes"
	"context"
	"encoding/json"
	"image/jpeg"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"
)

// Run in the workspace image with LYON_TEST_DESKTOP=1. Use high display
// numbers so the test never touches a running workspace's managed displays.
func TestWorkspaceImageDesktop(t *testing.T) {
	if os.Getenv("LYON_TEST_DESKTOP") != "1" {
		t.Skip("requires workspace desktop image")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
	defer cancel()
	m := newDesktopManager(t.TempDir())
	x := &display{slot: 96}
	defer x.stop()
	if err := launchDisplay(ctx, x); err != nil {
		t.Fatal(err)
	}
	c, err := m.attach(ctx, x)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(3 * time.Second))
	var version [12]byte
	if _, err = io.ReadFull(c, version[:]); err != nil || string(version[:]) != "RFB 003.008\n" {
		t.Fatal(version, err)
	}
	if _, err = c.Write(version[:]); err != nil {
		t.Fatal(err)
	}
	var security [2]byte
	if _, err = io.ReadFull(c, security[:]); err != nil || security != [2]byte{1, 1} {
		t.Fatal("unexpected security negotiation", security, err)
	}
	if _, err = c.Write([]byte{1, 1}); err != nil {
		t.Fatal(err)
	}
	var init [8]byte
	if _, err = io.ReadFull(c, init[:]); err != nil || init != [8]byte{0, 0, 0, 0, 5, 0, 3, 32} {
		t.Fatal("unexpected screen geometry", init, err)
	}
	if listener, err := net.Listen("tcp4", "127.0.0.2:5996"); err != nil {
		t.Fatal("VNC wildcard bind", err)
	} else {
		listener.Close()
	}
	if err = m.action(ctx, x, json.RawMessage(`{"action":"click","x":32,"y":45}`)); err != nil {
		t.Fatal(err)
	}
	for _, thumb := range []bool{false, true} {
		data, err := captureScreen(ctx, x, thumb)
		if err != nil {
			t.Fatal(err)
		}
		cfg, err := jpeg.DecodeConfig(bytes.NewReader(data))
		if err != nil || thumb && cfg.Width != 320 || !thumb && cfg.Width != 1280 {
			t.Fatal(cfg, err)
		}
	}
	if os.Getenv("PLAYWRIGHT_BROWSERS_PATH") == "" {
		return
	}
	y := &display{slot: 97}
	defer y.stop()
	if err := launchDisplay(ctx, y); err != nil {
		t.Fatal(err)
	}
	seen := make(chan bool, 2)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/start" {
			http.SetCookie(w, &http.Cookie{Name: "display", Value: "shared", Path: "/"})
		}
		if r.URL.Path == "/check" {
			c, err := r.Cookie("display")
			seen <- err == nil && c.Value == "shared"
		}
		_, _ = w.Write([]byte("desktop"))
	}))
	defer srv.Close()
	if err = m.openURL(ctx, x, srv.URL+"/start"); err != nil {
		t.Fatal(err)
	}
	if err = m.openURL(ctx, y, srv.URL+"/check"); err != nil {
		t.Fatal(err)
	}
	select {
	case ok := <-seen:
		if !ok {
			t.Fatal("cookie not shared")
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
}
