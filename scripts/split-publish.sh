#!/usr/bin/env bash
set -euo pipefail

# split-publish.sh — Export runtime/ or harness/ into standalone git branches for optional
# separate repository publishing without breaking Monorepo history.
#
# Usage:
#   ./scripts/split-publish.sh runtime [branch-name]
#   ./scripts/split-publish.sh harness [branch-name]

TARGET="${1:-}"
BRANCH="${2:-split-${TARGET}}"

case "${TARGET}" in
  runtime|harness) ;;
  *)
    echo "usage: $0 <runtime|harness> [branch-name]" >&2
    exit 2
    ;;
esac

git subtree split --prefix="${TARGET}" -b "${BRANCH}"
echo "Created standalone split branch '${BRANCH}' from '${TARGET}/'."
echo "To push to a dedicated remote later:"
echo "  git push <remote-url> ${BRANCH}:main"
