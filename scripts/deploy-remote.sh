#!/usr/bin/env bash
set -euo pipefail

REMOTE_HOST="${REMOTE_HOST:-linyang@100.99.32.117}"
REMOTE_DIR="${REMOTE_DIR:-/home/linyang/lyon_go}"
K3D_CLUSTER="${K3D_CLUSTER:-radar-k3d}"
NAMESPACE="${NAMESPACE:-lyon-core}"
WORKSPACE_BASE_IMAGE="${WORKSPACE_BASE_IMAGE:-lyon-workspace-base:bookworm-pw}"
REBUILD_BASE=0

for arg in "$@"; do
  case "${arg}" in
    --rebuild-base)
      REBUILD_BASE=1
      ;;
    -h|--help)
      echo "Usage: $0 [--rebuild-base]"
      exit 0
      ;;
    *)
      echo "Unknown option: ${arg}" >&2
      exit 2
      ;;
  esac
done

echo "[1/4] Local quality checks (standalone 3-module checks, GOWORK=off)..."
export PATH="$PATH:/usr/local/go/bin"
export GOTOOLCHAIN=local
(cd sdk && gofmt -l . && GOWORK=off go vet ./... && GOWORK=off go test -race ./...)
(cd runtime && gofmt -l cmd internal pkg api && GOWORK=off go vet ./... && GOWORK=off go test -race ./...)
(cd harness && gofmt -l cmd internal && GOWORK=off go vet ./... && GOWORK=off go test -race ./...)

echo "[2/4] Syncing monorepo to ${REMOTE_HOST}:${REMOTE_DIR}..."
rsync -az --delete \
  --exclude='.git' \
  --exclude='.shipwright' \
  --exclude='docs.tar.gz' \
  --exclude='runtime/deploy/helm/values-k3d-local.yaml' \
  --exclude='deploy/helm/values-k3d-local.yaml' \
  ./ "${REMOTE_HOST}:${REMOTE_DIR}/"

echo "[3/4] Building binaries & images and importing into ${K3D_CLUSTER}..."
ssh "${REMOTE_HOST}" "bash -lc '
  set -euo pipefail
  export PATH=\"\$PATH:/usr/local/go/bin:/home/linyang/.local/bin\"
  export GOTOOLCHAIN=local
  cd \"${REMOTE_DIR}\"

  # Build primary CLI (cmd/lyonbruv) without touching /home/linyang/.local/bin/lyon or lyonex.
  (cd harness && GOWORK=off go build -buildvcs=false -trimpath -o /home/linyang/.local/bin/lyonbruv ./cmd/lyonbruv)
  (cd runtime && GOWORK=off go build -buildvcs=false -trimpath -o /home/linyang/.local/bin/ws-daemon ./cmd/ws-daemon)

  # Cross-compile all 5 client platforms (plus Windows lyonbruv-skydive.exe) into runtime/dist/ downloads.
  for pair in linux/amd64 linux/arm64 darwin/amd64 darwin/arm64 windows/amd64; do
    os=\"\${pair%/*}\"
    arch=\"\${pair#*/}\"
    ext=\"\"
    [ \"\${os}\" = \"windows\" ] && ext=\".exe\"
    out=\"runtime/dist/\${os}-\${arch}\"
    mkdir -p \"\${out}\"
    (cd harness && CGO_ENABLED=0 GOOS=\"\${os}\" GOARCH=\"\${arch}\" GOWORK=off go build -buildvcs=false -trimpath -o \"../\${out}/lyonbruv\${ext}\" ./cmd/lyonbruv)
    (cd runtime && CGO_ENABLED=0 GOOS=\"\${os}\" GOARCH=\"\${arch}\" GOWORK=off go build -buildvcs=false -trimpath -o \"dist/\${os}-\${arch}/ws-daemon\${ext}\" ./cmd/ws-daemon)
  done
  (cd harness && CGO_ENABLED=0 GOOS=windows GOARCH=amd64 GOWORK=off go build -buildvcs=false -trimpath -o ../runtime/dist/windows-amd64/lyonbruv-skydive.exe ./cmd/lyonbruv-skydive)

  # Build independent Lyon Bruv Web SPA into runtime/web/ (keeps Dockerfile.core Node-free).
  if [ -f clients/lyon-bruv/web/package.json ] && command -v npm >/dev/null 2>&1; then
    echo "Building Lyon Bruv Web SPA into runtime/web/..."
    (cd clients/lyon-bruv/web && npm install --no-audit --no-fund && npm run build)
    rm -rf runtime/web/*
    cp -r clients/lyon-bruv/web/dist/* runtime/web/
    touch runtime/web/.keep
  fi

  # Build heavy Debian Bookworm + Chromium/Playwright workspace base image only when missing or requested.
  if [ \"${REBUILD_BASE}\" = \"1\" ] || ! docker image inspect \"${WORKSPACE_BASE_IMAGE}\" >/dev/null 2>&1; then
    echo \"Building workspace base image ${WORKSPACE_BASE_IMAGE}...\"
    docker build --provenance=false --sbom=false -f runtime/deploy/Dockerfile.workspace-base -t \"${WORKSPACE_BASE_IMAGE}\" .
  else
    echo \"Reusing cached workspace base image ${WORKSPACE_BASE_IMAGE} (pass --rebuild-base to rebuild).\"
  fi

  # Routine fast builds using repo-root context for sdk/ + runtime/.
  docker build --provenance=false --sbom=false -f runtime/deploy/Dockerfile.core -t lyon-core:dev .
  docker build --provenance=false --sbom=false \
    --build-arg \"WORKSPACE_BASE_IMAGE=${WORKSPACE_BASE_IMAGE}\" \
    -f runtime/deploy/Dockerfile.workspace -t lyon-workspace:dev .

  for node in k3d-${K3D_CLUSTER}-server-0 k3d-${K3D_CLUSTER}-server-1 k3d-${K3D_CLUSTER}-server-2; do
    if docker inspect \"\$node\" >/dev/null 2>&1; then
      docker save lyon-core:dev | docker exec -i \"\$node\" ctr -n k8s.io images import - >/dev/null
      docker save lyon-workspace:dev | docker exec -i \"\$node\" ctr -n k8s.io images import - >/dev/null
    fi
  done
'"

echo "[4/4] Deploying Helm chart into namespace ${NAMESPACE}..."
ssh "${REMOTE_HOST}" "bash -lc '
  set -euo pipefail
  export PATH=\"\$PATH:/usr/local/go/bin:/home/linyang/.local/bin\"
  cd \"${REMOTE_DIR}\"
  # Migrate legacy values-k3d-local.yaml location if present on remote host
  if [ -f deploy/helm/values-k3d-local.yaml ] && [ ! -f runtime/deploy/helm/values-k3d-local.yaml ]; then
    cp deploy/helm/values-k3d-local.yaml runtime/deploy/helm/values-k3d-local.yaml
    chmod 600 runtime/deploy/helm/values-k3d-local.yaml
  fi
  EXTRA_VALUES=\"\"
  if [ -f runtime/deploy/helm/values-k3d-local.yaml ]; then
    EXTRA_VALUES=\"-f runtime/deploy/helm/values-k3d-local.yaml\"
  fi
  helm upgrade --install lyon-core ./runtime/deploy/helm \
    -n \"${NAMESPACE}\" --create-namespace \
    -f runtime/deploy/helm/values-k3d.yaml \${EXTRA_VALUES}
  kubectl -n \"${NAMESPACE}\" rollout restart deploy/lyon-control-plane deploy/lyon-brain
  kubectl -n \"${NAMESPACE}\" rollout status deploy/lyon-postgres --timeout=120s
  kubectl -n \"${NAMESPACE}\" rollout status deploy/lyon-redis --timeout=120s
  kubectl -n \"${NAMESPACE}\" rollout status deploy/lyon-minio --timeout=120s
  kubectl -n \"${NAMESPACE}\" rollout status deploy/lyon-control-plane --timeout=120s
  kubectl -n \"${NAMESPACE}\" rollout status deploy/lyon-brain --timeout=120s
  kubectl -n \"${NAMESPACE}\" get pods -o wide
'"
