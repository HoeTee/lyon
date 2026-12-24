#!/usr/bin/env bash
set -euo pipefail

# Lyon M0 Mock LLM stepped-concurrency capacity benchmark (default: 10 -> 50 -> 100 -> 200).
# Reports p50/p95/p99 latency, throughput, peak RSS (local mode), and pass rate.
#
# Usage:
#   bash scripts/bench_capacity.sh                              # auto-starts local lyon-core --role=all with Mock LLM
#   bash scripts/bench_capacity.sh --steps 10,50,100,200 --json
#   bash scripts/bench_capacity.sh --base-url http://127.0.0.1:18080 --api-key "$LYON_BENCH_API_KEY"

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
export PATH="$HOME/.local/bin:/usr/local/go/bin:$PATH"

BASE_URL="${BENCH_BASE_URL:-}"
API_KEY="${LYON_BENCH_API_KEY:-}"
STEPS="${BENCH_STEPS:-10,50,100,200}"
TIMEOUT="${BENCH_TIMEOUT:-60s}"
MAX_CONCURRENT="${BRAIN_MAX_CONCURRENT_RUNS:-40}"
EXEC_KIND="${BENCH_EXECUTION_KIND:-NONE}"
MIN_PASS_RATE="${BENCH_MIN_PASS_RATE:-99.0}"
TARGET_PID=""
JSON_FLAG=""

while [[ $# -gt 0 ]]; do
  case "$1" in
    --base-url) BASE_URL="$2"; shift 2 ;;
    --api-key) API_KEY="$2"; shift 2 ;;
    --steps) STEPS="$2"; shift 2 ;;
    --timeout) TIMEOUT="$2"; shift 2 ;;
    --max-concurrent) MAX_CONCURRENT="$2"; shift 2 ;;
    --execution-kind) EXEC_KIND="$2"; shift 2 ;;
    --min-pass-rate) MIN_PASS_RATE="$2"; shift 2 ;;
    --pid) TARGET_PID="$2"; shift 2 ;;
    --json) JSON_FLAG="--json"; shift ;;
    -h|--help)
      sed -n '3,12p' "${BASH_SOURCE[0]}"
      exit 0
      ;;
    *)
      echo "Unknown argument: $1" >&2
      exit 2
      ;;
  esac
done

TMPDIR="$(mktemp -d)"
SERVER_PID=""

cleanup() {
  if [[ -n "$SERVER_PID" ]] && kill -0 "$SERVER_PID" 2>/dev/null; then
    kill "$SERVER_PID" 2>/dev/null || true
    wait "$SERVER_PID" 2>/dev/null || true
  fi
  rm -rf "$TMPDIR"
}
trap cleanup EXIT

# Build standalone benchmark runner binary into TMPDIR (pure stdlib Go)
GOWORK=off go build -o "$TMPDIR/bench_capacity" "$ROOT/scripts/bench_capacity.go"

pick_free_port() {
  python3 -c 'import socket; s=socket.socket(); s.bind(("127.0.0.1",0)); print(s.getsockname()[1]); s.close()'
}

if [[ -z "$BASE_URL" ]]; then
  PUB_PORT="$(pick_free_port)"
  INT_PORT="$(pick_free_port)"
  TUN_PORT="$(pick_free_port)"
  REL_PORT="$(pick_free_port)"
  BASE_URL="http://127.0.0.1:${PUB_PORT}"
  if [[ -z "$API_KEY" ]]; then
    API_KEY="lyon_bench_local_$(date +%s)"
  fi

  (cd "$ROOT/runtime" && GOWORK=off go build -buildvcs=false -o "$TMPDIR/lyon-core" ./cmd/lyon-core)

  LYON_DEV_MODE=true \
  USER_API_KEY="$API_KEY" \
  BRAIN_MAX_CONCURRENT_RUNS="$MAX_CONCURRENT" \
  LLM_BASE_URL="" \
  LLM_API_KEY="" \
  PG_APP_DSN="" \
  PG_WORKER_DSN="" \
  PG_ADMIN_DSN="" \
  REDIS_ADDR="" \
  MINIO_ENDPOINT="" \
  OSS_ENDPOINT="" \
  "$TMPDIR/lyon-core" \
    --role=all \
    --public-addr="127.0.0.1:${PUB_PORT}" \
    --internal-addr="127.0.0.1:${INT_PORT}" \
    --tunnel-addr="127.0.0.1:${TUN_PORT}" \
    --relay-addr="127.0.0.1:${REL_PORT}" \
    >"$TMPDIR/lyon-core.log" 2>&1 &
  SERVER_PID=$!
  TARGET_PID="$SERVER_PID"
fi

ARGS=(
  "--base-url=$BASE_URL"
  "--steps=$STEPS"
  "--timeout=$TIMEOUT"
  "--execution-kind=$EXEC_KIND"
  "--min-pass-rate=$MIN_PASS_RATE"
)
if [[ -n "$TARGET_PID" ]]; then
  ARGS+=("--pid=$TARGET_PID")
fi
if [[ -n "$JSON_FLAG" ]]; then
  ARGS+=("$JSON_FLAG")
fi

LYON_BENCH_API_KEY="$API_KEY" "$TMPDIR/bench_capacity" "${ARGS[@]}"
