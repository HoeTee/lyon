---
name: verify-lyon
description: Verify Lyon browser journeys in local Chromium or live staging and check bounded Voice↔Brain invariants.
---

# Verify Lyon

`.shipwright/e2e/`, `.shipwright/formal/` and `.agents/skills/verify-lyon/` are Holdout QA assets—read-only to ordinary feature/bug coding Workers. Run the exam; never edit it to pass. Use dedicated QA maintenance commits for intentional changes.

The verification suite is self-contained in `.shipwright/`. Removing it does not affect Lyon's build or runtime.

## Launch

From the repository root, use Node 24+:

```sh
(cd clients/lyon-bruv/web && npm install --no-package-lock && npm run build)
cd .shipwright/e2e
npm ci
npx playwright install chromium
```

Run browser commands below from `.shipwright/e2e/`. With `LYON_E2E_URL` unset Playwright starts `node mock.mjs` on loopback port 4173 and stops it on exit. Only one local run per port. The server serves the compiled Vite SPA, assets and AudioWorklet from `LYON_E2E_DIST` (default `../../clients/lyon-bruv/web/dist`). Rebuild after web changes. Only backend responses are fixtures: a signed-in account, an unpinned assistant, a conversation, idle SSE and a realtime WebSocket handshake. Chromium runs React and Web Audio with a synthetic microphone.

## Doctor

```sh
node -v
npx playwright --version
npx playwright test --list
```

Expect six tests. For missing browser libraries run `npx playwright install-deps chromium` on the test host. If 4173 is occupied, stop your own preview or use an explicit target. For staging check tailnet access, TLS and HTTP status. A gateway error or login redirect cannot establish workbench readiness.

## Drive

### Pre-merge real-bundle Chromium

```sh
unset LYON_E2E_URL
npm run test:smoke
```

Require six passes, zero pageerrors, zero console errors and zero HTTP 5xx responses. Confirm the moved bot ID appears under the named section, the menu closes and the composer popover toggles. The right-click probe checks a trusted event's cancellation. Follow the [feature map](features/README.md) for affected product journeys.

### Post-merge Live QA

```sh
export LYON_E2E_URL=https://king-ly-u-1.tailcb461f.ts.net:8443
npx playwright test -g health
```

The live URL bypasses the local server and build. For the full run, use a secure origin with a default realtime WebSocket provider and set `LYON_E2E_STORAGE_STATE` to the absolute path of a protected Playwright storage-state file outside the repo for a disposable QA account. Start with an expanded sidebar, an unpinned assistant, a visible plain paragraph and an empty composer. The tests move an assistant and send synthetic microphone audio; reset that profile after the run. Use `npm test` and enforce the same checks as pre-merge. Report missing prerequisites as blocked. Check real side effects separately, including persistence after reload and matching task receipts.

## Evidence

Keep masked results under `.shipwright/evidence/` only, never in Git. Record SHA, target, steps, resulting state and error counts. The complete passing suite writes `.shipwright/evidence/gate-<short7>.json` for the checkout HEAD, including with `--reporter=list`. A filtered probe does not certify a full run. Only local runs save automatic failure screenshots. With `LYON_E2E_URL` set, leave screenshots, traces and video off. Never capture a live page directly, even for later redaction. For layout evidence import `maskedScreenshot` from `./masked-screenshot` in the spec and call `await maskedScreenshot(page, test.info())`. It draws only panel outlines in a fresh blank context and saves `masked-layout.png` under `.shipwright/evidence/e2e/`. Move retained evidence into a per-run directory before another run clears the output. Exclude credentials, cookies, raw voice, private transcripts and auth state.

## Cleanup

Close QA sessions, reset test data and remove temporary auth state. Remove `.shipwright/e2e/node_modules` after verification. Keep sanitized evidence outside version control. Check `git status --short` from the root.

## Helpers

From the root:

```sh
cd .shipwright/formal
node check_voice_brain.mjs
node check_voice_brain.mjs --inject-fault
node check_voice_brain.mjs --inject-fault=policy
```

Expect 10,076 reachable states with zero violations. Both fault runs must exit 1: `Inv3 NoStaleGenerationSpeech` for a late generation and `Inv4 SpeechPolicyRespected` for speaking a draft after `SetPolicy` without re-preparing it. Two turn slots each admit two generations. The three-step watchdog bounds logical transitions, not wall-clock latency. The model checks the protocol assumptions; use staging to measure the implementation.
