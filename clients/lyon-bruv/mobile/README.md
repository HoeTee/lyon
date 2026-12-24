# LyonBot Android App

Minimalist native Android client for Lyon (Grok Bot style, `#141414` chrome, mobile-first layout).

## Highlights
- Connects directly to the Lyon `/v1` web surface (default: `https://king-ly-u-1.tailcb461f.ts.net:8443/`, configurable from the offline/connection dialog).
- **Native Google OAuth via Chrome Custom Tabs**: intercepts Google/GitHub sign-in and exposes `window.LyonAndroid.openExternalUrl(url)` so sign-in completes via `/v1/auth/oauth-poll/{state}` without Android WebView `disallowed_useragent` errors.
- Persistent `HttpOnly` session cookies (`CookieManager`), native file chooser (`onShowFileChooser`), and system back-button history navigation.

## Build Locally
```bash
gradle -p clients/lyon-bruv/mobile :app:assembleRelease
```
