# Lyon feature map

The QA suite is self-contained in `.shipwright/`; Lyon builds and runs without it. Run all Playwright commands below from `.shipwright/e2e/`. For the bounded voice model, run `node check_voice_brain.mjs` from `.shipwright/formal/`.

## Voice Realtime & Steering — entry smoke + bounded model; live audio manual

### Sub-features
Dictation, realtime voice, background dispatch, steering, reconnect and terminal speech.

### How to get to it (user POV)
Open a conversation, clear the composer, start voice chat and request a search. Interrupt with “only the top result, in one sentence.” Reconnect while the task runs.

### Driving it with Playwright
Run `npx playwright test -g composer`. For live audio grant microphone access on the QA origin. Correlate detected speech, accepted turn ID, steering receipt and terminal generation with playback. Require one current answer honoring the last policy and no duplicate after reconnect.

### Gotchas
Ctrl+D starts dictation, not voice chat. For the Wave 13/14 28s silent stall, time speech end, dispatch, receipt, first audio and visible recovery separately. Flag silence without dispatch, direct answer or surfaced error. A visible voice button proves only entry availability.

## Text Retrieval & Weather Card — manual staging

### Sub-features
Search-backed answers, source links, weather location, units and freshness.

### How to get to it (user POV)
Send a question requiring a current source, then ask for today's weather in Lyon, France.

### Driving it with Playwright
Fill `main textarea`, press Enter and inspect visible `main [data-index]` rows. Open a source and compare the claim. Check the card's city, date and units against the provider result.

### Gotchas
Virtualized rows recycle. Re-find by content after scrolling. Report unavailable retrieval or weather providers separately from rendering errors.

## Full-Page Context Menus & Sidebar Sections — mock smoke; live pending

### Sub-features
Blank-area suppression, scoped selection, bot menu, section naming and responsive rail.

### How to get to it (user POV)
Right-click a blank chat area, select message text, then right-click an unpinned assistant. Choose Move to new section or Move to → New section and name it.

### Driving it with Playwright
Run `npx playwright test -g 'blank|sidebar'`. Check `[data-sidebar-menu]` and `[data-sidebar-edit]`. On staging reload and confirm section membership. At 732px manually collapse the rail, resize and return to 732px; verify the manual choice persists.

### Gotchas
Edge's selection toolbar can leak over non-message UI despite contextmenu cancellation. Check a real Edge drag separately. Pinned assistants omit Move to. The local fixture exercises the first-section branch.

## Point and Chat & Library Preview — manual staging

### Sub-features
Target selection, contextual question, attachment actions and library preview.

### How to get to it (user POV)
Open a QA computer session, point at a visible element, ask about it, then open a sample file from the library.

### Driving it with Playwright
Check the composer + menu exposes Attach files. Click the intended target and confirm the submitted context matches it. Open the sample, verify preview contents, then close and confirm the conversation is retained.

### Gotchas
A stopped computer or empty library blocks the journey. A passing + menu check covers neither target capture nor file rendering.

## Live Cluster Health & Auth — automated health; staging blocked by HTTP 502

### Sub-features
HTTPS reachability, health, sign-in boundary and authenticated workbench boot.

### How to get to it (user POV)
Open the staging origin in a fresh browser, sign in using the QA profile and reload the workbench.

### Driving it with Playwright
Set `LYON_E2E_URL` as in the skill. Run `npx playwright test -g health`, then `npx playwright test -g 'workbench boot'` with protected storage state. Check the anonymous login page separately with pageerror and console listeners attached before navigation.

### Gotchas
The initial browser probe saw 502 on `/healthz`, `/` and `/login`. Zero JS exceptions on an error document is not a pass. During rollout check `/tmp/lyon-deploy.lock` with the deployment owner; never remove a shared lock to force QA through.
