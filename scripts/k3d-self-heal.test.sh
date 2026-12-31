#!/usr/bin/env bash
set -euo pipefail

dir=$(cd -- "$(dirname -- "$0")" && pwd)
heal=$dir/k3d-self-heal.sh
installer=$dir/install-k3d-self-heal.sh
for script in "$heal" "$installer" "$0"; do bash -n "$script"; done

tmp=$(mktemp -d)
trap 'rm -rf -- "$tmp"' EXIT
export HOME=$tmp/home PATH=$tmp:$PATH LOG=$tmp/log
export LOCK_FILE=$tmp/lock DEPLOY_LOCK_FILE=$tmp/deploy CHECK_RETRY_DELAY=0
unset K3D_CLUSTER HEALTH_URL EXPECTED_BRIDGE_IP MODE START_TIMEOUT HARD_TIMEOUT DOCKER_WAIT_SECS
export scenario
unset PROXY_SERVICE PROXY_BIND_ADDR
cat > "$tmp/mock" <<'MOCK'
#!/usr/bin/env bash
set -euo pipefail
cmd=${0##*/}
echo "$cmd $*" >> "$LOG"
server=k3d-radar-k3d-server
case "$cmd $1" in
  'docker info') exit 0 ;;
  'docker ps')
    [[ $* == *label=k3d.cluster=radar-k3d* ]] || exit 1
    if [[ $scenario == overlap ]]; then read -r < "$LOG.release"; fi
    printf '%s\n' "$server"-{0,1,2} "${server}lb" ;;
  'docker inspect')
    if [[ $scenario == drift && ! -f $LOG.started ]]; then echo 172.18.0.5
    else echo 172.18.0.2; fi ;;
  'docker update') exit 0 ;;
  'kubectl get')
    [[ $* == 'get --raw=/readyz --request-timeout=5s' ]] || exit 1
    if [[ ! -f $LOG.started ]]; then
      case $scenario in
        wedged|boot|stale|minimal) exit 1 ;;
        glitch) if [[ ! -f $LOG.glitch ]]; then touch "$LOG.glitch"; exit 1; fi ;;
      esac
    fi
    echo ok ;;
  'kubectl wait') [[ -f $LOG.started ]] ;;
  'k3d cluster')
    if [[ $2 == start ]]; then
      touch "$LOG.started"
      if [[ $scenario == wedged ]]; then exit 124; fi
    fi ;;
  'curl -sf')
    if [[ $scenario == rollout ]]; then echo 502; exit 22; fi
    echo 200 ;;
  'loginctl show-user') echo no ;;
  'ip -4')
    echo '    inet 172.18.0.10/16 scope global docker0'
    if [[ $scenario != no-bridge ]]; then echo '    inet 172.18.0.1/16 scope global br-k3d'; fi ;;
  'ss -H')
    echo 'LISTEN 0 4096 127.0.0.1:10809 0.0.0.0:*'
    echo 'LISTEN 0 4096 172.18.0.1:1080 0.0.0.0:*'
    if [[ $scenario == healthy || -f $LOG.restarted ]]; then
      echo 'LISTEN 0 4096 172.18.0.1:10809 0.0.0.0:*'
    fi ;;
  'systemctl --user')
    case $2 in
      is-active) [[ $scenario != disabled && $scenario != boot ]] ;;
      is-enabled) [[ $scenario == boot ]] ;;
      restart) [[ $scenario != restart-failure ]] && touch "$LOG.restarted" ;;
    esac ;;
  *) exit 2 ;;
esac
MOCK
chmod +x "$tmp/mock"
for cmd in docker kubectl k3d curl systemctl loginctl ip ss; do ln -s mock "$tmp/$cmd"; done

fail() { echo "FAIL: $scenario: $*" >&2; cat "$LOG" "$tmp/output" >&2; exit 1; }
expect() { grep -Fq -- "$1" "$LOG" || fail "missing $1"; }

for scenario in healthy loopback disabled no-bridge restart-failure rollout glitch wedged drift maintenance stale boot; do
  : > "$LOG"
  rm -f "$LOG.started" "$LOG.restarted" "$DEPLOY_LOCK_FILE"
  args=()
  case $scenario in
    maintenance) touch "$DEPLOY_LOCK_FILE" ;;
    stale) touch -d '31 minutes ago' "$DEPLOY_LOCK_FILE" ;;
    boot) args=(--mode=boot) ;;
  esac
  timeout 10s "$heal" "${args[@]}" > "$tmp/output" 2>&1 || fail 'unexpected failure'
  probes=$(grep -c '^kubectl get ' "$LOG" || true)
  case $scenario in
    healthy|loopback|disabled|no-bridge|restart-failure|rollout|glitch)
      if grep -Eq '^(docker update|k3d )' "$LOG"; then fail 'unexpected mutation'; fi
      expect 'http://100.99.32.117:30808/healthz'
      expect 'docker inspect'
      if [[ $scenario == glitch ]]; then [[ $probes == 2 ]] || fail 'missing retry'
      else [[ $probes == 1 ]] || fail 'unexpected retry'; fi ;;
    maintenance) [[ ! -s $LOG ]] || fail 'expected no calls' ;;
    wedged|drift|boot|stale)
      server=k3d-radar-k3d-server
      grep -E '^(docker update|k3d |kubectl wait|curl )' "$LOG" > "$tmp/actions" || fail 'no actions'
      diff -u - "$tmp/actions" <<EOF || fail 'wrong recovery sequence'
docker update --restart=no $server-0 $server-1 $server-2 ${server}lb
k3d cluster stop radar-k3d
k3d cluster start radar-k3d --timeout 90s
kubectl wait --for=condition=Ready --timeout=0s --request-timeout=5s node/$server-0 node/$server-1 node/$server-2
curl -sf -m 5 -o /dev/null -w %{http_code} http://100.99.32.117:30808/healthz
EOF
      expect 'docker inspect'
      if [[ $scenario == boot ]]; then
        expect 'docker info'
        [[ $probes == 2 ]] || fail 'boot should skip retry'
      else
        [[ $probes == 3 ]] || fail 'expected two failures and recovery probe'
      fi ;;
  esac
  case $scenario in
    healthy|disabled|no-bridge)
      if [[ $scenario == healthy ]]; then expect 'ss -H -ltn'; fi
      if grep -q '^systemctl --user restart ' "$LOG" || [[ -s $tmp/output ]]; then fail 'expected silent skip'; fi ;;
    loopback|boot|restart-failure)
      expect 'systemctl --user restart lyon-proxy.service'
      [[ $(grep -c '^systemctl --user restart ' "$LOG") == 1 ]] || fail 'repeated restart'
      if [[ $scenario == restart-failure ]]; then
        grep -qi 'restart failed' "$tmp/output" || fail 'missing failure warning'
      else
        [[ $(grep -c '^ss ' "$LOG") == 2 ]] || fail 'missing bind verification'
      fi ;;
  esac
  echo "PASS $scenario"
done

scenario=opt-out
for setting in PROXY_SERVICE= PROXY_BIND_ADDR=; do
  : > "$LOG"
  timeout 3s env "$setting" "$heal" > "$tmp/output" 2>&1 || fail "failed with $setting"
  if grep -Eq '^(systemctl|ip|ss|k3d) ' "$LOG"; then fail "unexpected check with $setting"; fi
done
echo 'PASS proxy opt-out'

scenario=invalid
: > "$LOG"
for setting in CHECK_RETRY_DELAY=-1 DOCKER_WAIT_SECS=0 START_TIMEOUT=0s HARD_TIMEOUT=0 HARD_TIMEOUT=1d; do
  if timeout 3s env "$setting" "$heal" > "$tmp/output" 2>&1; then fail "accepted $setting"; fi
  grep -Fq "${setting%%=*}" "$tmp/output" || fail "missing diagnostic for $setting"
  [[ ! -s $LOG ]] || fail 'called tools with invalid settings'
done
echo 'PASS input validation'

scenario=overlap
: > "$LOG"
mkfifo "$LOG.release"
timeout 10s "$heal" > "$tmp/output" 2>&1 &
first=$!
for ((i=0; i<100; i++)); do
  if grep -q '^docker ps ' "$LOG"; then break; fi
  sleep 0.02
done
expect 'docker ps '
timeout 3s "$heal" >> "$tmp/output" 2>&1 || fail 'second invocation did not skip cleanly'
[[ $(wc -l < "$LOG") == 1 ]] || fail 'overlapping calls'
timeout 3s bash -c 'echo release > "$LOG.release"' || fail 'release failed'
wait "$first" || fail 'first invocation failed'
echo 'PASS concurrent flock'

scenario=installer
: > "$LOG"
K3D_CLUSTER=demo EXPECTED_BRIDGE_IP='' HEALTH_URL=http://example.test/healthz PROXY_SERVICE='' PROXY_BIND_ADDR=172.20.0.1:8080 \
  "$installer" --dry-run > "$tmp/output"
[[ ! -e $HOME && ! -s $LOG ]] || fail 'dry-run changed state'
for unit in lyon-k3d-boot.service lyon-k3d-watchdog.service lyon-k3d-watchdog.timer; do
  sed -n "/^# $unit$/,/^# end$/p" "$tmp/output" > "$tmp/$unit"
  grep -Fxq '[Unit]' "$tmp/$unit" || fail "$unit missing"
done
for mode in boot watchdog; do
  file=$tmp/lyon-k3d-$mode.service
  grep -Fxq 'Environment="PATH=%h/.local/bin:/usr/local/bin:/usr/bin:/bin"' "$file" || fail 'missing service PATH'
  for setting in 'Type=oneshot' 'Environment="K3D_CLUSTER=demo"' 'Environment="EXPECTED_BRIDGE_IP="' \
    'Environment="PROXY_SERVICE="' 'Environment="PROXY_BIND_ADDR=172.20.0.1:8080"' \
    'Environment="HEALTH_URL=http://example.test/healthz"' "ExecStart=%h/.local/bin/lyon-k3d-self-heal.sh --mode=$mode"; do
    grep -Fxq "$setting" "$file" || fail "$setting missing"
  done
done
for setting in OnBootSec=120s OnUnitActiveSec=2min RandomizedDelaySec=10s WantedBy=timers.target; do
  grep -Fxq "$setting" "$tmp/lyon-k3d-watchdog.timer" || fail "$setting missing"
done
if command -v systemd-analyze >/dev/null; then
  # The verifier resolves %h against the real account, not our temporary HOME.
  sed -i "s|%h/.local/bin/lyon-k3d-self-heal.sh|$heal|" "$tmp"/*.service
  SYSTEMD_UNIT_PATH="$tmp:/usr/lib/systemd/system" systemd-analyze verify --man=no "$tmp"/*.service "$tmp"/*.timer
fi
echo 'PASS installer dry-run and units'

scenario=linger
if USER=tester SKIP_LINGER_CHECK=0 "$installer" > "$tmp/output" 2>&1; then fail 'accepted Linger=no'; fi
expect 'loginctl show-user tester -p Linger --value'
grep -Fq 'loginctl enable-linger' "$tmp/output" || fail 'missing linger instructions'
if grep -Eq '^(docker |systemctl )' "$LOG"; then fail 'changed state before linger check'; fi
echo 'PASS installer linger refusal'

scenario=missing
: > "$LOG"
rm "$tmp/kubectl"
(
  # Hide any system kubectl behind a shell function, not an executable binary.
  if command -v kubectl >/dev/null; then
    kubectl() { return 127; }
    export -f kubectl
  fi
  status=0
  timeout 3s "$heal" > "$tmp/output" 2>&1 || status=$?
  [[ $status == 1 && ! -s $LOG ]] || fail 'missing kubectl must abort before any calls'
  grep -Fq kubectl "$tmp/output" || fail 'missing kubectl diagnostic'
)
echo 'PASS missing kubectl preflight'

scenario=minimal
rm -f "$LOG.started"
mkdir -p "$HOME/.local/bin"
for cmd in docker kubectl k3d curl systemctl ip ss; do ln -s "$tmp/mock" "$HOME/.local/bin/$cmd"; done
PATH=/usr/local/bin:/usr/bin:/bin timeout 10s "$heal" > "$tmp/output" 2>&1 || fail 'minimal PATH failed'
expect 'kubectl get '
expect 'k3d cluster start '
echo 'PASS minimal PATH'
