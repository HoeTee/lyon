---
name: browser
description: "Headless Chromium browser automation via Playwright: open dynamic JS pages, extract rendered text/links, take full-page or viewport screenshots (with CJK fonts), and evaluate page scripts."
version: "1.0.0"
tags: ["browser", "playwright", "screenshot", "web"]
---

# Headless Browser (`browser`)

Use the bundled Playwright script at `${LYON_PKGS_DIR:-/var/lib/ws-daemon/pkgs}/browser/scripts/browse.mjs` inside the workspace sandbox to browse live web pages, capture screenshots, extract rendered DOM text, or evaluate JavaScript.

## Commands

Run via workspace `exec`:

```bash
BROWSE="${LYON_PKGS_DIR:-/var/lib/ws-daemon/pkgs}/browser/scripts/browse.mjs"

# Open a URL and print page title, final URL, HTTP status, and summary text
node "$BROWSE" open "https://example.com"

# Extract full rendered text (useful for JS-heavy SPAs)
node "$BROWSE" text "https://example.com"

# Capture a PNG screenshot (pass --full for full-page screenshot)
node "$BROWSE" screenshot "https://example.com" ./page.png --full

# Evaluate a JavaScript expression in page context and print JSON result
node "$BROWSE" eval "https://example.com" "document.title"
```

## Notes

- Honors `PLAYWRIGHT_BROWSERS_PATH` and `NODE_PATH` pre-installed in the Lysen cloud computer image.
- Launches Chromium with `--no-sandbox --disable-dev-shm-usage` for container stability.
- Always save screenshots into the workspace directory (e.g. `./screenshot.png`) so the user can download or inspect them.
