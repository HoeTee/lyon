#!/usr/bin/env bash
set -euo pipefail

REMOTE_HOST="${REMOTE_HOST:-linyang@100.99.32.117}"
REMOTE_DIR="${REMOTE_DIR:-/home/linyang/lyon_go}"
K3D_CLUSTER="${K3D_CLUSTER:-radar-k3d}"
NAMESPACE="${NAMESPACE:-lyon-core}"

echo "[1/4] Local quality checks (standalone modules, GOWORK=off)..."
export PATH="$PATH:/usr/local/go/bin"
export GOTOOLCHAIN=local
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
  (cd harness && GOWORK=off go build -buildvcs=false -trimpath -o /home/linyang/.local/bin/lyonex ./cmd/lyonex)
  (cd runtime && GOWORK=off go build -buildvcs=false -trimpath -o /home/linyang/.local/bin/ws-daemon ./cmd/ws-daemon)
  docker build --provenance=false --sbom=false -f runtime/deploy/Dockerfile.core -t lyon-core:dev runtime
  docker build --provenance=false --sbom=false -f runtime/deploy/Dockerfile.workspace -t lyon-workspace:dev runtime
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
