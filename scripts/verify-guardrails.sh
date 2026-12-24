#!/usr/bin/env bash
set -euo pipefail

# Lyon Automated Guardrails (Grok-style rules-in-code + Shipwright verification)
# Usage:
#   bash scripts/verify-guardrails.sh [--zone all|docs|contracts|platform|plugins|harness|ops] [--base <git-ref>]

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
export PATH="$HOME/.local/bin:/usr/local/go/bin:$PATH"

ZONE="all"
BASE_REF=""

while [[ $# -gt 0 ]]; do
  case "$1" in
    --zone) ZONE="$2"; shift 2 ;;
    --base) BASE_REF="$2"; shift 2 ;;
    *) echo "Unknown arg: $1" >&2; exit 2 ;;
  esac
done

pass() { echo "[PASS] $1"; }
fail() { echo "[FAIL] $1" >&2; exit 1; }

check_zone_boundaries() {
  if [[ "$ZONE" == "all" || -z "$BASE_REF" ]]; then
    return 0
  fi
  local changed
  changed=$(git -C "$ROOT" diff --name-only "$BASE_REF"...HEAD 2>/dev/null || git -C "$ROOT" diff --name-only "$BASE_REF" 2>/dev/null || true)
  [[ -z "$changed" ]] && { pass "zone boundary ($ZONE): no diff vs $BASE_REF"; return 0; }

  local pattern=""
  case "$ZONE" in
    docs)      pattern='^(DESIGN\.md|AGENTS\.md|README\.md|\.gitignore|adr/|docs/|scripts/verify-guardrails\.sh|\.github/workflows/)' ;;
    contracts) pattern='^(contracts/v1/|sdk/)' ;;
    platform)  pattern='^(platform/|\.gitignore)' ;;
    plugins)   pattern='^(plugins/)' ;;
    harness)   pattern='^(harness/)' ;;
    ops)       pattern='^(runtime/|scripts/|deploy/)' ;;
    *) fail "unsupported zone: $ZONE" ;;
  esac

  local violations=""
  while IFS= read -r f; do
    [[ -z "$f" ]] && continue
    if ! [[ "$f" =~ $pattern ]]; then
      violations+="$f"$'\n'
    fi
  done <<< "$changed"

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
  pass "sdk/pluginv1 vet + -race tests"
}

check_platform_core() {
  if [[ -d "$ROOT/platform" ]]; then
    (cd "$ROOT/platform" && pnpm typecheck && pnpm test)
    pass "platform TS Cordis core typecheck + e2e Go plugin tests"
  fi
}

check_go_plugins() {
  for gomod in "$ROOT"/plugins/*/go.mod; do
    [[ -f "$gomod" ]] || continue
    local pdir
    pdir="$(dirname "$gomod")"
    local pname
    pname="$(basename "$pdir")"
    if find "$pdir" -maxdepth 3 \( -name "go-build" -o -name "GOMODCACHE" -o -name "pkg" \) | grep -q .; then
      fail "plugin $pname contains forbidden Go cache directory"
    fi
    (cd "$pdir" && GOWORK=off go vet ./... && GOWORK=off go test ./...)
    pass "Go plugin plugins/$pname vet + tests + zero-cache check"
  done
}

check_harness_tests() {
  (cd "$ROOT/harness" && GOWORK=off go vet ./... && GOWORK=off go test ./...)
  pass "harness vet + unit/parity tests"
}

check_zone_boundaries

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
    check_docs_links
    ;;
  all)
    check_docs_links
    check_harness_decoupling
    check_contracts_and_sdk
    check_go_plugins
    check_platform_core
    check_harness_tests
    ;;
  *)
    fail "unknown zone: $ZONE"
    ;;
esac

echo "=== GUARDRAILS_ALL_PASS (zone=$ZONE) ==="
