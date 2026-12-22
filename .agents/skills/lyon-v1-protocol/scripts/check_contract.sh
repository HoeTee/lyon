#!/usr/bin/env bash
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/../../../.." && pwd)"
export PATH="$PATH:/usr/local/go/bin"
export GOTOOLCHAIN=local

echo "[1/7] Checking OpenAPI contract exists and lists core v1.1 routes..."
OPENAPI="${ROOT_DIR}/contracts/v1/openapi.yaml"
test -f "${OPENAPI}"
for route in \
  "/healthz:" \
  "/v1/capabilities:" \
  "/v1/events:" \
  "/v1/sessions/{sid}:" \
  "/v1/bots:" \
  "/v1/me/primary-bot:" \
  "/v1/threads/{tid}/turns:" \
  "/v1/threads/{tid}/snapshot:" \
  "/v1/threads/{tid}/history:" \
  "/v1/threads/{tid}/events:" \
  "/v1/inbox:" \
  "/v1/inbox/{item_id}/resolve:" \
  "/v1/me/memories:" \
  "/v1/bots/{bid}/schedules:" \
  "/v1/me/webhooks:"; do
  if ! grep -qF "${route}" "${OPENAPI}"; then
    echo "FAIL: missing route ${route} in ${OPENAPI}" >&2
    exit 1
  fi
done
echo "  OpenAPI core routes: OK"

echo "[2/7] Checking sdk/ ZERO external dependencies (Go stdlib + lyon-sdk only)..."
(
  cd "${ROOT_DIR}/sdk"
  if grep -Eq '^[[:space:]]*require\b' go.mod; then
    echo "FAIL: sdk/go.mod MUST NOT contain any require directives!" >&2
    exit 1
  fi
  BAD_IMPORTS="$(GOWORK=off go list -f '{{range .Imports}}{{.}}{{"\n"}}{{end}}{{range .TestImports}}{{.}}{{"\n"}}{{end}}' ./... \
    | sort -u \
    | grep -E '^[^/]*\.[^/]*/' \
    | grep -v '^github\.com/king-ly01/lyon-sdk/' || true)"
  if [ -n "${BAD_IMPORTS}" ]; then
    echo "FAIL: sdk/ imported forbidden external packages:" >&2
    echo "${BAD_IMPORTS}" >&2
    exit 1
  fi
)
echo "  sdk/ zero external dependencies: OK"

echo "[3/7] Checking Harness zero-runtime / zero-engine dependency isolation & lyonbruv-only entrypoints..."
(
  cd "${ROOT_DIR}/harness"
  for forbidden in cmd/lyon cmd/lyonex cmd/lyon-skydive cmd/lysen cmd/lysen-skydive; do
    if [ -e "${forbidden}" ]; then
      echo "FAIL: forbidden legacy launcher ${forbidden} exists (project must launch via lyonbruv only)!" >&2
      exit 1
    fi
  done
  if GOWORK=off go list -deps ./cmd/lyonbruv ./cmd/lyonbruv-skydive | grep -E 'lyon-core|pgx|redis|goja|grpc|k8s\.io|aws-sdk|mvdan|yaml\.v3|jsonschema'; then
    echo "FAIL: harness/cmd/lyonbruv imported forbidden server/heavy package!" >&2
    exit 1
  fi
  if grep -rn 'lyon-harness/internal/\(model\|permissions\|tools\)' internal/ui/ >/dev/null 2>&1; then
    echo "FAIL: harness/internal/ui imported forbidden engine package!" >&2
    exit 1
  fi
)
echo "  Harness & UI isolation: OK"

echo "[4/7] Checking handsv1 proto <-> Go codec field sync..."
PROTO="${ROOT_DIR}/runtime/api/proto/handsv1/tunnel.proto"
CODEC="${ROOT_DIR}/runtime/api/proto/handsv1/handsv1.go"
for tok in "action_sha" "DELETE" "refuse_unread" "stdin_data" "workspace_pkg" "WorkspacePkgReq"; do
  grep -q "${tok}" "${PROTO}" || { echo "FAIL: ${tok} missing in tunnel.proto" >&2; exit 1; }
  grep -q "${tok}" "${CODEC}" || { echo "FAIL: ${tok} missing in handsv1.go" >&2; exit 1; }
done
echo "  handsv1 proto/codec parity: OK"

echo "[5/7] Running standalone sdk/ vet + -race tests (GOWORK=off)..."
(cd "${ROOT_DIR}/sdk" && GOWORK=off go vet ./... && GOWORK=off go test -race -count=1 ./...)

echo "[6/7] Running standalone runtime/ vet + -race tests (GOWORK=off)..."
(cd "${ROOT_DIR}/runtime" && GOWORK=off go vet ./... && GOWORK=off go test -race -count=1 ./...)

echo "[7/7] Running standalone harness/ vet + -race tests (GOWORK=off)..."
(cd "${ROOT_DIR}/harness" && GOWORK=off go vet ./... && GOWORK=off go test -race -count=1 ./...)

echo "CONTRACT_CHECK_ALL_PASS"
