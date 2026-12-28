package hands

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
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
	slot     int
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
		x.browser = &desktopBrowser{desktopProcess: p, slot: x.slot, in: in, out: scan}
		m.browsers[x.browser] = true
	}
	// A login may happen in any human-controlled window. Reconcile only
	// changed cookies before navigation so stale replicas cannot undo a login.
	browsers := slices.Collect(maps.Keys(m.browsers))
	slices.SortFunc(browsers, func(a, b *desktopBrowser) int { return a.slot - b.slot })
	var batch []cookieObservation
	for _, b := range browsers {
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
			seen[cookieID(c)] = c
		}
		batch = append(batch, cookieObservation{b, seen})
	}
	m.mergeCookies(batch)
	if !x.browser.alive() {
		return errors.New("browser exited")
	}
	ids := slices.Sorted(maps.Keys(m.cookies))
	for _, obs := range batch {
		b := obs.browser
		var delta []browserCookie
		for _, id := range ids {
			c := m.cookies[id]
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

type cookieObservation struct {
	browser *desktopBrowser
	current map[string]browserCookie
}

// Playwright exposes expiry, not modification time. Each complete poll is
// one logical timestamp. New changes supersede older polls; within a poll
// deletion wins, then rotation, then first observation. Lowest slot breaks ties.
func (m *desktopManager) mergeCookies(batch []cookieObservation) {
	type change struct {
		rank, slot int
		cookie     browserCookie
	}
	winners := map[string]change{}
	for _, obs := range batch {
		b := obs.browser
		offer := func(id string, c browserCookie, rank int) {
			prev := winners[id]
			if rank > prev.rank || rank == prev.rank && b.slot < prev.slot {
				winners[id] = change{rank, b.slot, c}
			}
		}
		for id, c := range obs.current {
			old := b.previous[id]
			if b.previous == nil {
				if m.cookies[id] == nil {
					offer(id, c, 1)
				}
			} else if old == nil || old["value"] != c["value"] || old["expires"] != c["expires"] {
				offer(id, c, 2)
			}
		}
		for id, old := range b.previous {
			if obs.current[id] == nil {
				tombstone := maps.Clone(old)
				tombstone["expires"] = 1
				offer(id, tombstone, 3)
			}
		}
		b.previous = obs.current
	}
	for id, winner := range winners {
		m.cookies[id] = winner.cookie
	}
}
