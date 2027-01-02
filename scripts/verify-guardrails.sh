#!/usr/bin/env bash
set -euo pipefail

# Lyon Automated Guardrails (Grok-style rules-in-code + Shipwright verification)
# Usage:
#   bash scripts/verify-guardrails.sh [--zone all|docs|contracts|platform|plugins|harness|ops|web|desktop|qa] [--base <git-ref>]

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
export PATH="$HOME/.local/bin:/usr/local/go/bin:$PATH"

ZONE="all"
BASE_REF="${GITHUB_BASE_REF:+origin/$GITHUB_BASE_REF}"

while [[ $# -gt 0 ]]; do
  case "$1" in
    --zone) ZONE="$2"; shift 2 ;;
    --base) BASE_REF="$2"; shift 2 ;;
    *) echo "Unknown arg: $1" >&2; exit 2 ;;
  esac
done

pass() { echo "[PASS] $1"; }
fail() { echo "[FAIL] $1" >&2; exit 1; }

cd "$ROOT"
changed=()
if [[ -n "$BASE_REF" ]]; then
  # Include tracked local edits before commit and both sides of cross-zone moves.
  # A force push can replace history; compare the two actual branch tips.
  if [[ ${GITHUB_EVENT_NAME:-} == push ]]; then
    base=$BASE_REF
  else
    base=$(git merge-base "$BASE_REF" HEAD) || fail "cannot resolve base $BASE_REF"
  fi
  paths=$(mktemp)
  trap 'rm -f "$paths"' EXIT
  refs=("$base")
  # Dependency installation can modify tracked lockfiles on the runner.
  if [[ ${GITHUB_ACTIONS:-} == true ]]; then refs+=(HEAD); fi
  git diff --no-renames --name-only -z "${refs[@]}" -- > "$paths"
  mapfile -d '' -t changed < "$paths"
fi

qa_pattern='^(\.shipwright/(e2e|formal)/|e2e/|formal/|\.agents/skills/verify-lyon/)'

check_zone_boundaries() {
  if [[ "$ZONE" == "all" || -z "$BASE_REF" ]]; then
    return 0
  fi
  local pattern f
  case "$ZONE" in
    docs)      pattern='^((DESIGN\.md|AGENTS\.md|README\.md|\.gitignore|scripts/verify-guardrails\.sh)$|adr/|docs/|\.github/workflows/)' ;;
    contracts) pattern='^(contracts/v1/|sdk/)' ;;
    platform)  pattern='^(platform/|\.gitignore$)' ;;
    plugins)   pattern='^(plugins/)' ;;
    harness)   pattern='^(harness/)' ;;
    ops)       pattern='^(runtime/|scripts/|deploy/)' ;;
    web)       pattern='^clients/lyon-bruv/web/' ;;
    desktop)   pattern='^clients/lyon-bruv/desktop/' ;;
    qa)        pattern=$qa_pattern ;;
    *) fail "unsupported zone: $ZONE" ;;
  esac

  local violations=""
  for f in "${changed[@]}"; do
    if ! [[ "$f" =~ $pattern ]]; then
      violations+="$f"$'\n'
    fi
  done

  if [[ -n "$violations" ]]; then
    echo "Zone '$ZONE' modified files outside allowed directory scope:" >&2
    echo "$violations" >&2
    fail "zone boundary check ($ZONE)"
  fi
  pass "zone boundary ($ZONE) strictly respected"
}

check_docs_links() {
  python3 - "$ROOT" <<'PY'
import os, re, glob, sys
root = sys.argv[1]
for req in ("DESIGN.md", "AGENTS.md", "adr/README.md"):
    if not os.path.isfile(os.path.join(root, req)):
        print(f"Missing required doc: {req}", file=sys.stderr)
        sys.exit(1)
files = [
    os.path.join(root, "README.md"),
    os.path.join(root, "DESIGN.md"),
    os.path.join(root, "AGENTS.md"),
    *sorted(glob.glob(os.path.join(root, "adr", "*.md"))),
    *sorted(glob.glob(os.path.join(root, "docs", "*.md"))),
]
broken = []
for f in files:
    base = os.path.dirname(f)
    txt = open(f, encoding="utf-8").read()
    for m in re.finditer(r'\[[^\]]+\]\(([^)#]+)\)', txt):
        t = m.group(1).strip()
        if t.startswith(("http://", "https://", "mailto:", "file://")):
            continue
        if not os.path.exists(os.path.normpath(os.path.join(base, t))):
            broken.append((os.path.relpath(f, root), t))
if broken:
    for f, t in broken:
        print(f"Broken link in {f}: {t}", file=sys.stderr)
    sys.exit(1)
PY
  pass "docs & ADR structure + zero broken local links"
}

check_harness_decoupling() {
  # 1. Zero runtime/internal imports in harness
  if grep -rn 'runtime/internal' "$ROOT/harness" --include='*.go' >/dev/null 2>&1; then
    grep -rn 'runtime/internal' "$ROOT/harness" --include='*.go' >&2
    fail "harness imports runtime/internal (violates Brain/Hands/Harness decoupling)"
  fi
  # 2. Zero raw exec.Command("git", ...) in harness production code
  if grep -rn 'exec\.Command("git"' "$ROOT/harness" --include='*.go' --exclude='*_test.go' >/dev/null 2>&1; then
    grep -rn 'exec\.Command("git"' "$ROOT/harness" --include='*.go' --exclude='*_test.go' >&2
    fail "harness executes raw local git directly (must route via Brain -> Hands)"
  fi
  pass "harness Brain/Hands/Harness decoupling checks"
}

check_contracts_and_sdk() {
  if [[ ! -f "$ROOT/contracts/v1/openapi.yaml" ]]; then
    fail "missing contracts/v1/openapi.yaml"
  fi
  (cd "$ROOT/sdk" && GOWORK=off go vet ./... && GOWORK=off go test -race ./...)
  executed[sdk]=1
  pass "sdk/pluginv1 vet + -race tests"
  (cd "$ROOT/runtime" && GOWORK=off go test -run '^TestPublicServerV1RouteParityWithOpenAPI$' -count=1 ./internal/gateway)
  executed[contracts/v1]=1
  pass "gateway TestPublicServerV1RouteParityWithOpenAPI"
}

check_platform_core() {
  if [[ -d "$ROOT/platform" ]]; then
    (cd "$ROOT/platform" && pnpm typecheck && pnpm test)
    executed[platform]=1
    pass "platform TS Cordis core typecheck + e2e Go plugin tests"
  fi
}

is_go_plugin() {
  local dir=$1
  [[ -d $dir && -n $(find "$dir" -type f -name '*.go' -print -quit) ]] || return 1
  [[ -f $dir/go.mod ]] || fail "missing $dir/go.mod"
}

check_go_plugins() {
  local pdir pname
  for pdir in plugins/* plugins/.[!.]* plugins/..?*; do
    is_go_plugin "$pdir" || continue
    pname=${pdir##*/}
    if [[ -n $(find "$pdir" -maxdepth 3 \( -name go-build -o -name GOMODCACHE -o -name pkg \) -print -quit) ]]; then
      fail "plugin $pname contains forbidden Go cache directory"
    fi
    (cd "$pdir" && GOWORK=off go vet ./... && GOWORK=off go test ./...)
    executed["plugins/$pname"]=1
    pass "Go plugin plugins/$pname vet + tests + zero-cache check"
  done
}

check_harness_tests() {
  (cd "$ROOT/harness" && GOWORK=off go vet ./... && GOWORK=off go test ./...)
  executed[harness]=1
  pass "harness vet + unit/parity tests"
}

declare -A executed=() required=()
for f in "${changed[@]}"; do
  case "$f" in
    sdk/*|runtime/*|platform/*|harness/*) required[${f%%/*}]=1 ;;
    contracts/v1/*) required[contracts/v1]=1 ;;
    plugins/*/*)
      plugin=${f#plugins/}
      plugin=plugins/${plugin%%/*}
      is_go_plugin "$plugin" || continue
      required["$plugin"]=1
      ;;
    clients/lyon-bruv/web/*) required[web]=1 ;;
    clients/lyon-bruv/desktop/*) required[desktop]=1 ;;
    scripts/*.sh) required[scripts]=1 ;;
    *) if [[ $f =~ $qa_pattern ]]; then required[qa]=1; fi ;;
  esac
done

check_ci_coverage_parity() {
  local area workflow=.github/workflows/guardrails.yml
  if [[ -d .shipwright/formal ]]; then
    grep -Eq '^[[:space:]]*bash scripts/verify-guardrails\.sh --zone all( |$)' "$workflow" || fail 'CI missing formal guardrails'
    grep -Fq 'steps.checks.outputs.formal' "$workflow" || fail 'CI missing formal execution assertion'
  fi
  if [[ -f .shipwright/e2e/package.json ]]; then
    grep -Eq '^[[:space:]]*run: npx playwright test --reporter=list$' "$workflow" || fail 'CI missing Playwright execution'
    grep -Fq 'steps.browser.outcome' "$workflow" || fail 'CI missing Playwright execution assertion'
  fi
  [[ -n "$BASE_REF" ]] || return 0
  for area in "${!required[@]}"; do
    case "$area" in scripts|qa) continue ;; esac
    # The workflow requires a separate native Windows job for this diff.
    if [[ $area == desktop && ( ${DESKTOP_JOB:-} == true || ${desktop_skipped:-} == true ) ]]; then continue; fi
    [[ ${executed[$area]:-} ]] || fail "CI coverage parity: $area changed but was not checked"
  done
  pass "CI coverage parity vs $BASE_REF"
}

check_runtime() {
  local f dir
  local -A packages=()
  for f in "${changed[@]}"; do
    case "$f" in
      runtime/deploy/*) packages[./deploy/...]=1 ;;
      runtime/migrations/*)
        packages[./internal/bootstrap]=1
        packages[./internal/plugins/store/memory]=1
        packages[./internal/plugins/store/pg]=1
        ;;
      runtime/*.go)
        dir=${f%/*}
        compgen -G "$dir/*.go" >/dev/null || { packages=(); break; }
        packages[".${dir#runtime}"]=1
        ;;
      # Module changes and unmapped inputs can affect any runtime package.
      runtime/*) packages=(); break ;;
    esac
  done
  if (( ! ${#packages[@]} )); then
    packages[./...]=1
  fi
  (cd runtime && GOWORK=off go vet ./... && GOWORK=off go test "${!packages[@]}")
  executed[runtime]=1
  pass "runtime vet + tests: ${!packages[*]}"
}

check_scripts() {
  local f severity=info
  local -a files=("${changed[@]}")
  if [[ -z "$BASE_REF" ]]; then
    # Full sweeps include legacy scripts; enforce all diagnostics on changed files.
    severity=error
    shopt -s globstar
    files=(scripts/**/*.sh)
  fi
  for f in "${files[@]}"; do
    [[ $f == scripts/*.sh && -f $f ]] || continue
    bash -n "$f"
    if command -v shellcheck >/dev/null; then shellcheck -S "$severity" "$f"; fi
    pass "shell syntax: $f"
  done
}

check_voice_worklet() {
  python3 - <<'PY'
import pathlib, re, sys
source = pathlib.Path('clients/lyon-bruv/web/src/utils/realtimeVoice.ts').read_text(encoding='utf-8')
urls = re.findall(r'''\baddModule\s*\(\s*['"`](/voice-pcm\.js[^'"`]*)['"`]''', source)
if not urls or any(not re.fullmatch(r'/voice-pcm\.js\?v=[\w.-]+', url) for url in urls):
    sys.exit('realtimeVoice.ts must load /voice-pcm.js?v=<version> to bypass stale caches')
PY
  pass "versioned voice worklet URL"
}

check_web() {
  local pm
  check_voice_worklet
  if command -v npm >/dev/null; then pm=npm
  elif command -v pnpm >/dev/null; then pm=pnpm
  else fail 'web requires npm or pnpm'; fi
  (
    cd clients/lyon-bruv/web
    [[ -f package.json ]] || fail 'web package.json missing'
    [[ -d node_modules ]] || fail "web node_modules missing; run $pm install in clients/lyon-bruv/web"
    if node -e 'process.exit(require("./package.json").scripts.oxlint ? 0 : 1)'; then
      "$pm" run oxlint
    fi
    "$pm" run typecheck
    "$pm" test
    "$pm" run build
  )
  executed[web]=1
  pass "web typecheck + tests + build"
}

check_desktop() {
  if ! command -v cargo >/dev/null; then
    echo '[WARN] Cargo unavailable; Windows CI checks the desktop with Windows SDK/WebView2.' >&2
    desktop_skipped=true
  elif [[ $(uname -s) == Linux ]] && ! pkg-config --exists webkit2gtk-4.1 gtk+-3.0 2>/dev/null; then
    echo '[WARN] Missing native Tauri development headers; Windows SDK/WebView2 checks run in Windows CI.' >&2
    desktop_skipped=true
  else
    (cd clients/lyon-bruv/desktop/src-tauri && cargo check && cargo test)
    executed[desktop]=1
    pass 'desktop cargo check + test'
  fi
}

check_formal() {
  local file flag output expected status
  for file in .shipwright/formal/check_*.mjs; do
    [[ -f $file ]] || continue
    node "$file"
    while read -r flag; do
      expected='FAIL '
      case "${file##*/}:$flag" in
        check_voice_brain.mjs:--inject-fault) expected='FAIL Inv3 NoStaleGenerationSpeech' ;;
        check_voice_brain.mjs:--inject-fault=policy) expected='FAIL Inv4 SpeechPolicyRespected' ;;
      esac
      status=0
      output=$(node "$file" "$flag" 2>&1) || status=$?
      [[ $status == 1 && $output == "$expected"* ]] || fail "$file $flag: expected counterexample $expected, got $output"
      pass "$file $flag: ${output%%$'\n'*}"
    done < <(grep -oE -- '--inject-fault(=[[:alnum:]_-]+)?' "$file" | sort -u)
    executed[formal]=1
  done
  if [[ ${executed[formal]:-} && -n ${GITHUB_OUTPUT:-} ]]; then echo 'formal=true' >> "$GITHUB_OUTPUT"; fi
}

check_qa() {
  local dir file
  for file in "${changed[@]}"; do
    [[ $file =~ $qa_pattern ]] || fail "QA holdout changes require a dedicated PR: $file"
  done
  # A move reports both paths; validate only the trees still present.
  for dir in .shipwright/e2e .shipwright/formal e2e formal .agents/skills/verify-lyon; do
    [[ -e $dir ]] || continue
    [[ -d $dir && -n $(find "$dir" -type f -print -quit) ]] || fail "invalid QA directory: $dir"
    if [[ $dir == .agents/* ]]; then
      [[ -s $dir/SKILL.md ]] || fail "missing $dir/SKILL.md"
    fi
    while IFS= read -r -d '' file; do
      bash -n "$file"
    done < <(find "$dir" -type d \( -name node_modules -o -name test-results -o -name playwright-report \) -prune -o -type f -name '*.sh' -print0)
    if [[ -f $dir/check-structure.sh ]]; then (cd "$dir" && bash check-structure.sh); fi
    pass "QA structure: $dir"
  done
  check_formal
}

check_zone_boundaries

if [[ $ZONE == qa || ( $ZONE == all && ( -z $BASE_REF || ${required[qa]:-} || ${required[web]:-} || ${required[runtime]:-} ) ) ]] &&
   compgen -G '.shipwright/formal/check_*.mjs' >/dev/null; then
  required[formal]=1
fi

case "$ZONE" in
  docs)
    check_docs_links
    ;;
  contracts)
    check_contracts_and_sdk
    ;;
  platform)
    check_platform_core
    ;;
  plugins)
    check_go_plugins
    ;;
  harness)
    check_harness_decoupling
    check_harness_tests
    ;;
  ops)
    check_runtime
    check_scripts
    ;;
  web) check_web ;;
  desktop) check_desktop ;;
  qa) check_qa ;;
  all)
    if [[ ${required[qa]:-} || -z $BASE_REF ]]; then check_qa
    elif [[ ${required[formal]:-} ]]; then check_formal; fi
    if [[ ${DESKTOP_JOB:-} != true && ( ${required[desktop]:-} || -z $BASE_REF ) ]]; then check_desktop; fi
    check_docs_links
    check_harness_decoupling
    check_contracts_and_sdk
    check_go_plugins
    check_platform_core
    check_harness_tests
    if [[ -z $BASE_REF || ${required[runtime]:-} ]]; then check_runtime; fi
    if [[ -z $BASE_REF || ${required[scripts]:-} ]]; then check_scripts; fi
    if [[ ${required[web]:-} || ( -z $BASE_REF && -d clients/lyon-bruv/web ) ]]; then check_web; fi
    ;;
  *)
    fail "unknown zone: $ZONE"
    ;;
esac
check_ci_coverage_parity

echo "=== GUARDRAILS_ALL_PASS (zone=$ZONE) ==="
