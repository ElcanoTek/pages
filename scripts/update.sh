#!/usr/bin/env bash
# SPDX-License-Identifier: BUSL-1.1
# Copyright (c) 2026 ElcanoTek, Inc.
# scripts/update.sh — bridge to `pages update` for boxes that predate it.
#
# Every installed Go release updates itself with `pages update`
# (internal/ops/update). A box still running the Node release's shell updater
# has no such binary: it reaches this script instead, which downloads and
# verifies the signed release (install.sh's functions) and lets that binary run
# the update — downgrade check, migrations, switch, /readyz, rollback. Nothing
# is built, and git is not used.
#
# Usage: sudo bash scripts/update.sh [--tag vYYYY.MM.DD.N] [pages update options]
set -euo pipefail

# shellcheck source=install.sh
. "$(dirname "${BASH_SOURCE[0]}")/../install.sh"

tag="${PAGES_RELEASE_TAG:-}"
from_source="${PAGES_FROM_SOURCE:-0}"
prev=""
for arg in "$@"; do
  case "$arg" in
    --from-source) from_source=1 ;;
    --tag=*) tag="${arg#--tag=}" ;;
  esac
  [[ "$prev" != --tag ]] || tag="$arg"
  prev="$arg"
done
[[ "$prev" != --tag ]] || { echo "update.sh: --tag requires a vYYYY.MM.DD.N value" >&2; exit 1; }
[[ "$from_source" != 1 ]] || { echo "$PAGES_NO_SOURCE_BUILD" >&2; exit 1; }
[[ $EUID -eq 0 ]] || { echo "run as root (use: pages update)" >&2; exit 1; }

pages_release_tools
if [[ -z "$tag" ]]; then
  tag="$(pages_release_latest_tag)" || { echo "could not read the latest release from GitHub" >&2; exit 1; }
fi

build="$(mktemp -d /tmp/pages-update-XXXXXX)"
echo "Downloading and verifying signed release ${tag}"
bin="$(pages_release_fetch "$tag" "$build/stage" "${PAGES_COSIGN_CACHE_DIR:-/var/cache/pages-cosign}")" || {
  rm -rf "$build"
  echo "release verification failed — installed service untouched" >&2
  exit 1
}

# pages update re-verifies the stage, and removes PAGES_UPDATE_SHIM_DIR once it
# has activated the release.
exec env \
  PAGES_UPDATE_SHIM_DIR="$build" \
  PAGES_RELEASE_TAG="$tag" \
  PAGES_VERIFIED_STAGE_DIR="$build/stage" \
  "$bin" update "$@"
