#!/usr/bin/env bash
set -euo pipefail

dry_run=false
if [[ $# == 1 && $1 == --dry-run ]]; then
  dry_run=true
elif (( $# )); then
  echo "Usage: $0 [--dry-run]" >&2
  exit 2
fi

K3D_CLUSTER=${K3D_CLUSTER:-radar-k3d}
HEALTH_URL=${HEALTH_URL:-http://100.99.32.117:30808/healthz}
EXPECTED_BRIDGE_IP=${EXPECTED_BRIDGE_IP-172.18.0.2}
PROXY_SERVICE=${PROXY_SERVICE-lyon-proxy.service}
PROXY_BIND_ADDR=${PROXY_BIND_ADDR-172.18.0.1:10809}
source_dir=$(cd -- "$(dirname -- "$0")" && pwd)
target=$HOME/.local/bin/lyon-k3d-self-heal.sh
units=$HOME/.config/systemd/user

run() {
  if $dry_run; then
    printf '%q ' "$@"
    printf '\n'
  else
    "$@"
  fi
}

unit() {
  if $dry_run; then
    echo "# $1"
    cat
    echo '# end'
  else
    cat > "$units/$1"
  fi
}

environment() {
  local key value
  for key in K3D_CLUSTER HEALTH_URL EXPECTED_BRIDGE_IP PROXY_SERVICE PROXY_BIND_ADDR; do
    value=${!key}
    if [[ $value == *$'\n'* || $value == *$'\r'* ]]; then
      echo "Invalid newline in $key" >&2
      return 2
    fi
    value=${value//\\/\\\\}
    value=${value//\"/\\\"}
    printf 'Environment="%s=%s"\n' "$key" "${value//%/%%}"
  done
}

settings=$(environment)
if ! $dry_run && [[ ${SKIP_LINGER_CHECK:-0} != 1 ]]; then
  if ! linger=$(loginctl show-user "$USER" -p Linger --value) || [[ $linger != yes ]]; then
    echo "User lingering is required. Run 'loginctl enable-linger $USER' first." >&2
    exit 1
  fi
fi
run install -Dm0755 "$source_dir/k3d-self-heal.sh" "$target"
run mkdir -p "$units"

unit lyon-k3d-boot.service <<EOF
[Unit]
Description=Ordered k3d startup
After=network-online.target

[Service]
Type=oneshot
RemainAfterExit=no
Environment="PATH=%h/.local/bin:/usr/local/bin:/usr/bin:/bin"
$settings
ExecStart=%h/.local/bin/lyon-k3d-self-heal.sh --mode=boot

[Install]
WantedBy=default.target
EOF

unit lyon-k3d-watchdog.service <<EOF
[Unit]
Description=Check and recover k3d

[Service]
Type=oneshot
Environment="PATH=%h/.local/bin:/usr/local/bin:/usr/bin:/bin"
$settings
ExecStart=%h/.local/bin/lyon-k3d-self-heal.sh --mode=watchdog
EOF

unit lyon-k3d-watchdog.timer <<'EOF'
[Unit]
Description=Periodically check k3d health

[Timer]
OnBootSec=120s
OnUnitActiveSec=2min
RandomizedDelaySec=10s

[Install]
WantedBy=timers.target
EOF

# Establish the replacement boot path before disabling Docker's restart policy.
run systemctl --user daemon-reload
run systemctl --user enable lyon-k3d-boot.service
run systemctl --user enable --now lyon-k3d-watchdog.timer
filter="label=k3d.cluster=$K3D_CLUSTER"
if $dry_run; then
  printf "timeout -k 5s 15s docker update --restart=no \$(timeout -k 5s 15s docker ps -aq --filter %q)\n" "$filter"
else
  ids=$(timeout -k 5s 15s docker ps -aq --filter "$filter")
  if [[ -n $ids ]]; then
    mapfile -t containers <<< "$ids"
    timeout -k 5s 15s docker update --restart=no "${containers[@]}"
  fi
fi
