#!/usr/bin/env bash
set -euo pipefail

# Keep caller overrides ahead of the user bin directory and system defaults.
defaults=/usr/local/bin:/usr/bin:/bin
caller=${PATH-}
if [[ $caller == "$defaults" ]]; then caller=''; fi
caller=${caller%:"$defaults"}
export PATH="${caller:+$caller:}${HOME:+$HOME/.local/bin:}$defaults"

K3D_CLUSTER=${K3D_CLUSTER:-radar-k3d}
HEALTH_URL=${HEALTH_URL:-http://100.99.32.117:30808/healthz}
EXPECTED_BRIDGE_IP=${EXPECTED_BRIDGE_IP-172.18.0.2}
PROXY_SERVICE=${PROXY_SERVICE-lyon-proxy.service}
PROXY_BIND_ADDR=${PROXY_BIND_ADDR-172.18.0.1:10809}
LOCK_FILE=${LOCK_FILE:-/tmp/lyon-k3d-self-heal.lock}
DEPLOY_LOCK_FILE=${DEPLOY_LOCK_FILE:-/tmp/lyon-deploy.lock}
CHECK_RETRY_DELAY=${CHECK_RETRY_DELAY-15}
START_TIMEOUT=${START_TIMEOUT-90s}
HARD_TIMEOUT=${HARD_TIMEOUT-110s}
DOCKER_WAIT_SECS=${DOCKER_WAIT_SECS-60}
MODE=${MODE:-watchdog}

case ${1:---mode=$MODE} in
  --mode=boot) MODE=boot ;;
  --mode=watchdog) MODE=watchdog ;;
  *) echo "Usage: $0 [--mode=boot|--mode=watchdog]" >&2; exit 2 ;;
esac
if (( $# > 1 )); then exit 2; fi

log() { printf '%(%FT%T%z)T [%s] %s\n' -1 "$MODE" "$*"; }

preflight() {
  local tool path key
  for tool in docker k3d kubectl curl flock timeout grep; do
    if ! path=$(command -v "$tool") || [[ ! -f $path || ! -x $path ]]; then
      log "Error: missing or non-executable tool: $tool" >&2
      exit 1
    fi
  done
  [[ $CHECK_RETRY_DELAY =~ ^[0-9]+$ ]] || { log 'Invalid CHECK_RETRY_DELAY' >&2; exit 1; }
  [[ $DOCKER_WAIT_SECS =~ ^[1-9][0-9]*$ ]] || { log 'Invalid DOCKER_WAIT_SECS' >&2; exit 1; }
  for key in START_TIMEOUT HARD_TIMEOUT; do
    [[ ${!key} =~ ^[1-9][0-9]*[smh]?$ ]] || { log "Invalid $key" >&2; exit 1; }
  done
}

preflight
if [[ $START_TIMEOUT =~ ^[0-9]+$ ]]; then START_TIMEOUT+=s; fi

skip_deploy() {
  local modified
  if [[ -e $DEPLOY_LOCK_FILE ]]; then
    modified=$(stat -c %Y -- "$DEPLOY_LOCK_FILE")
    if (( EPOCHSECONDS - modified < 1800 )); then
      log 'Deployment active; skipping'
      exit 0
    fi
  fi
}

exec 9>>"$LOCK_FILE"
flock -n 9 || exit 0
skip_deploy

if [[ $MODE == boot ]]; then
  if ! timeout -k 5s "${DOCKER_WAIT_SECS}s" bash -c 'until docker info >/dev/null 2>&1; do sleep 1; done'; then
    log 'Docker unavailable'
    exit 1
  fi
fi

prefix=k3d-$K3D_CLUSTER-server
inventory=$(timeout -k 5s 15s docker ps -a --filter "label=k3d.cluster=$K3D_CLUSTER" --format '{{.Names}}')
servers=() containers=() nodes=()
while IFS= read -r name; do
  case $name in
    "$prefix"-*) servers+=("$name"); nodes+=("node/$name") ;;
    "${prefix}lb") ;;
    *) continue ;;
  esac
  containers+=("$name")
done <<< "$inventory"
if (( ! ${#servers[@]} )); then
  log "No servers found for $K3D_CLUSTER"
  exit 1
fi

# Bound each probe by the remaining recovery budget, including a slow Docker daemon.
probe() {
  local limit=5
  if [[ -n ${deadline:-} ]] && (( deadline - SECONDS < limit )); then
    limit=$((deadline - SECONDS))
  fi
  (( limit > 0 )) && timeout -k 5s "${limit}s" "$@" 2>/dev/null
}

cluster_ok() {
  local ready ips
  ready=$(probe kubectl get --raw=/readyz --request-timeout=5s) || return 1
  [[ $ready == ok ]] || return 1
  [[ -n $EXPECTED_BRIDGE_IP ]] || return 0
  ips=$(probe docker inspect --format '{{if .State.Running}}{{range .NetworkSettings.Networks}}{{println .IPAddress}}{{end}}{{end}}' "${servers[@]}") || return 1
  grep -Fxq -- "$EXPECTED_BRIDGE_IP" <<< "$ips"
}

http_ok() {
  local code
  code=$(probe curl -sf -m 5 -o /dev/null -w '%{http_code}' "$HEALTH_URL") && [[ $code == 200 ]]
}

proxy_listening() {
  if command -v ss >/dev/null; then
    ss -H -ltn | awk -v addr="$PROXY_BIND_ADDR" '$4 == addr { found=1 } END { exit !found }'
  else
    timeout 2 bash -c 'exec 3<>"/dev/tcp/$1/$2"' _ "${PROXY_BIND_ADDR%:*}" "${PROXY_BIND_ADDR##*:}" 2>/dev/null
  fi
}

ensure_proxy_bridge_bind() {
  [[ -n $PROXY_SERVICE && -n $PROXY_BIND_ADDR ]] || return 0
  ip -4 addr show 2>/dev/null | awk -v host="${PROXY_BIND_ADDR%:*}" '
    $1 == "inet" { split($2, addr, "/"); if (addr[1] == host) found=1 }
    END { exit !found }' || return 0
  timeout 5s systemctl --user is-active --quiet "$PROXY_SERVICE" >/dev/null 2>&1 ||
    timeout 5s systemctl --user is-enabled --quiet "$PROXY_SERVICE" >/dev/null 2>&1 || return 0
  proxy_listening && return 0

  log "Warning: $PROXY_BIND_ADDR not listening; restarting $PROXY_SERVICE"
  if ! timeout 15s systemctl --user restart "$PROXY_SERVICE"; then
    log "Warning: $PROXY_SERVICE restart failed; will retry on next watchdog run"
  elif ! proxy_listening && ! (sleep 1 && proxy_listening); then
    log "Warning: $PROXY_BIND_ADDR still not listening after $PROXY_SERVICE restart"
  fi
}

check_health() {
  if cluster_ok; then
    ensure_proxy_bridge_bind
    if ! http_ok; then
      log 'API and bridge healthy; HTTP unavailable (possible rollout), skipping restart'
    fi
    exit 0
  fi
}

check_health
if [[ $MODE == watchdog ]]; then
  log 'API or bridge unhealthy; retrying'
  sleep "$CHECK_RETRY_DELAY"
  check_health
fi

skip_deploy
preflight
log "Starting ordered recovery of $K3D_CLUSTER"
timeout -k 5s 15s docker update --restart=no "${containers[@]}" >/dev/null
timeout -k 5s 45s k3d cluster stop "$K3D_CLUSTER" || log 'Stop failed; cluster may already be stopped'
timeout -k 10s "$HARD_TIMEOUT" k3d cluster start "$K3D_CLUSTER" --timeout "$START_TIMEOUT" ||
  log "Start exited $?; checking actual readiness"

deadline=$((SECONDS + 60))
while (( SECONDS < deadline )); do
  if ! cluster_ok; then
    log 'Waiting for API and bridge'
  elif ! probe kubectl wait --for=condition=Ready --timeout=0s --request-timeout=5s "${nodes[@]}" >/dev/null; then
    log 'Waiting for server nodes'
  elif ! http_ok; then
    log 'Waiting for HTTP 200'
  else
    log 'Recovered: API, bridge, servers and HTTP healthy'
    ensure_proxy_bridge_bind
    exit 0
  fi
  remaining=$((deadline - SECONDS))
  if (( remaining > 0 )); then sleep "$((remaining < 3 ? remaining : 3))"; fi
done
log 'Recovery verification timed out'
ensure_proxy_bridge_bind
exit 1
