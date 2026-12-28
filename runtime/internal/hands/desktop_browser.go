package hands

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
)

// Chromium's ProcessSingleton is per user-data-dir, not per X display. Keep
// independent persistent contexts below one PVC root. Playwright talks to
// Chromium over pipes; no debug port or cookie exchange file is exposed.
const desktopBrowserScript = `
const { chromium } = require('playwright');
(async () => {
 const browser=await chromium.launchPersistentContext(process.argv[1], {
   headless:false, viewport:null, args:['--start-maximized','--disable-dev-shm-usage']
 });
 browser.on('close',()=>process.exit(0));
 for await(const line of require('readline').createInterface({input:process.stdin})) {
   const {url,cookies}=JSON.parse(line);
   try {
     if(cookies && cookies.length) await browser.addCookies(cookies);
     if(url) {
       const page=browser.pages()[0] || await browser.newPage();
       await page.bringToFront();
       await page.goto(url,{waitUntil:'commit',timeout:8000});
     }
     console.log(JSON.stringify({cookies:await browser.cookies()}));
   } catch { console.log('{"failed":true}'); }
 }
 await browser.close();
})().catch(()=>process.exit(1));`

type desktopBrowser struct {
	*desktopProcess
	in       io.WriteCloser
	out      *bufio.Scanner
	previous map[string]browserCookie
}
type browserCookie map[string]any

func cookieID(c browserCookie) string {
	b, _ := json.Marshal([]any{c["domain"], c["path"], c["name"], c["partitionKey"]})
	return string(b)
}
func (b *desktopBrowser) exchange(ctx context.Context, url string, cookies []browserCookie) ([]browserCookie, error) {
	stop := context.AfterFunc(ctx, func() { _ = killProcessGroup(b.cmd.Process.Pid) })
	defer stop()
	if err := json.NewEncoder(b.in).Encode(map[string]any{"url": url, "cookies": cookies}); err != nil {
		return nil, err
	}
	var result struct {
		Cookies []browserCookie
		Failed  bool
	}
	if !b.out.Scan() || json.Unmarshal(b.out.Bytes(), &result) != nil || result.Failed {
		return nil, errors.New("browser operation failed")
	}
	return result.Cookies, nil
}
func (m *desktopManager) openURL(ctx context.Context, x *display, url string) error {
	m.browserMu.Lock()
	defer m.browserMu.Unlock()
	if m.closed.Load() {
		return errors.New("desktop closed")
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if x.browser == nil || !x.browser.alive() {
		delete(m.browsers, x.browser)
		profile := filepath.Join(m.root, ".lyon-chrome-profile", strconv.Itoa(x.slot))
		if err := os.MkdirAll(profile, 0700); err != nil {
			return err
		}
		cmd := x.command(context.Background(), "node", "-e", desktopBrowserScript, profile)
		cmd.Dir = "/"
		in, err := cmd.StdinPipe()
		if err != nil {
			return err
		}
		out, err := cmd.StdoutPipe()
		if err != nil {
			return err
		}
		p, err := x.start(cmd)
		if err != nil {
			return err
		}
		scan := bufio.NewScanner(out)
		scan.Buffer(nil, 4<<20)
		x.browser = &desktopBrowser{p, in, scan, nil}
		m.browsers[x.browser] = true
	}
	// A login may happen in any human-controlled window. Reconcile only
	// changed cookies before navigation so stale replicas cannot undo a login.
	for b := range m.browsers {
		if !b.alive() {
			delete(m.browsers, b)
			continue
		}
		current, err := b.exchange(ctx, "", nil)
		if err != nil {
			return err
		}
		seen := make(map[string]browserCookie, len(current))
		for _, c := range current {
			id := cookieID(c)
			seen[id] = c
			old := b.previous[id]
			if b.previous == nil {
				if _, known := m.cookies[id]; !known {
					m.cookies[id] = c
				}
			} else if old == nil || old["value"] != c["value"] || old["expires"] != c["expires"] {
				m.cookies[id] = c
			}
		}
		for id, old := range b.previous {
			if seen[id] == nil {
				old["expires"] = 1
				m.cookies[id] = old
			}
		}
		b.previous = seen
	}
	if !x.browser.alive() {
		return errors.New("browser exited")
	}
	for b := range m.browsers {
		var delta []browserCookie
		for id, c := range m.cookies {
			old := b.previous[id]
			if old == nil || old["value"] != c["value"] || old["expires"] != c["expires"] {
				delta = append(delta, c)
			}
		}
		if len(delta) == 0 {
			continue
		}
		current, err := b.exchange(ctx, "", delta)
		if err != nil {
			return err
		}
		b.previous = map[string]browserCookie{}
		for _, c := range current {
			b.previous[cookieID(c)] = c
		}
	}
	// Navigation can rotate a session. Leave the pre-navigation snapshot in
	// place so the next reconciliation observes those changes.
	_, err := x.browser.exchange(ctx, url, nil)
	return err
}
