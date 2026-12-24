#!/usr/bin/env bash
# SPDX-License-Identifier: BUSL-1.1
# Copyright (c) 2026 ElcanoTek, Inc.
# install.sh — install Elcano Pages on this box from its signed release.
#
#   curl -fsSL https://raw.githubusercontent.com/ElcanoTek/pages/main/install.sh | sudo bash
#
# Downloads the latest published release (or --tag) from the public GitHub
# repository, verifies it, and runs that binary's `pages bootstrap`. The box
# gets one binary: no source checkout, no git, no Go, no Node, and no GitHub
# credential (GH_TOKEN or GITHUB_TOKEN, when set, only raises the API rate
# limit). Re-running reconfigures; an active release is kept.
#
# This file is the FIRST verified binary's whole trust path, so it stands
# alone. After that `pages update` (internal/ops/update) makes the same checks
# in Go. Both pin the same signer identity, issuer and cosign digests
# (cosign.lock); TestReleaseWorkflowAndShellContract holds them together.
#
# Checks, in order, before the binary is used (it is not even chmod +x until
# they pass): the cosign used is the pinned build (sha256), SHA256SUMS carries
# a signature by pages's release workflow on main, the binary and release.json
# match the signed sums, release.json names the requested tag, and the binary
# itself carries a valid signature. There is no unverified fallback.
#
# Everything is a function and the last statement calls main, so a truncated
# download runs nothing. scripts/update.sh sources this file for the functions.
set -euo pipefail

PAGES_RELEASE_REPO="ElcanoTek/pages"
PAGES_RELEASE_IDENTITY="https://github.com/ElcanoTek/pages/.github/workflows/release.yml@refs/heads/main"
PAGES_RELEASE_ISSUER="https://token.actions.githubusercontent.com"

# The cosign pin: a copy of cosign.lock, which this file cannot read when it is
# piped into bash.
PAGES_COSIGN_VERSION="v3.1.4"
PAGES_COSIGN_SHA256_AMD64="424e2c97d0b45fd7a6b608a87f090f35633f4c23ece5f092d48bba11aaf4bbfa"
PAGES_COSIGN_SHA256_ARM64="ade83b7aac62e131cacfe96d958948b2150cc9efec46a570a2649b8e27dedad2"

# Download ceilings, the same as internal/ops/update (maxMetaBytes,
# maxBinaryBytes): a hostile or broken server cannot fill the disk.
PAGES_RELEASE_MAX_META=$((4 << 20))
PAGES_RELEASE_MAX_BINARY=$((512 << 20))

PAGES_NO_SOURCE_BUILD="Pages installs signed CI releases only and never builds on the box: drop --from-source / PAGES_FROM_SOURCE"

# pages_release_tools — the few tools the verification needs.
pages_release_tools() {
  local tool missing=0
  for tool in curl sha256sum awk; do
    command -v "$tool" >/dev/null 2>&1 || missing=1
  done
  [[ "$missing" == 1 ]] || return 0
  command -v dnf >/dev/null 2>&1 || { echo "curl, sha256sum and awk are required" >&2; return 1; }
  dnf install -y curl ca-certificates coreutils gawk >/dev/null
}

pages_release_is_tag() {
  [[ "$1" =~ ^v[0-9]{4}\.[0-9]{2}\.[0-9]{2}\.[1-9][0-9]*$ ]]
}

# pages_release_get URL OUT MAX — download URL to OUT (0600) under a size
# ceiling; a failed or oversized transfer leaves no partial file behind.
pages_release_get() {
  local url="$1" out="$2" max="$3"
  rm -f "$out"
  if ! curl -fsSL --retry 3 --max-filesize "$max" -o "$out" "$url"; then
    rm -f "$out"
    return 1
  fi
  if [[ "$(stat -c %s "$out" 2>/dev/null || echo 0)" -gt "$max" ]]; then
    rm -f "$out"
    echo "${url##*/} is larger than ${max} bytes — refusing it" >&2
    return 1
  fi
  chmod 0600 "$out"
}

# pages_release_arch — this box's release architecture (amd64|arm64), or fail.
pages_release_arch() {
  case "$(uname -m)" in
    x86_64|amd64)  printf 'amd64' ;;
    aarch64|arm64) printf 'arm64' ;;
    *) echo "no pages release is published for $(uname -m) (amd64 and arm64 are)" >&2; return 1 ;;
  esac
}

# pages_release_latest_tag — the newest PUBLISHED release (its assets are
# uploaded before the release object is published, so this never names a
# release that is still building). An optional GitHub token goes to
# api.github.com only, over stdin: argv is world-readable.
pages_release_latest_tag() {
  local url json tag token="${GH_TOKEN:-${GITHUB_TOKEN:-}}"
  local get=(curl -fsSL --retry 3 --max-filesize "$PAGES_RELEASE_MAX_META" -H 'Accept: application/vnd.github+json')
  url="${PAGES_RELEASE_LATEST_URL:-https://api.github.com/repos/${PAGES_RELEASE_REPO}/releases/latest}"
  if [[ -n "$token" && "$url" == https://api.github.com/* ]]; then
    json="$("${get[@]}" -H @- "$url" <<<"Authorization: Bearer ${token}")" || return 1
  else
    json="$("${get[@]}" "$url")" || return 1
  fi
  tag="$(printf '%s' "$json" | grep -o '"tag_name"[[:space:]]*:[[:space:]]*"[^"]*"' | head -n1 | sed 's/.*"\([^"]*\)"$/\1/')"
  pages_release_is_tag "$tag" || { echo "unexpected latest release tag: ${tag:-none}" >&2; return 1; }
  printf '%s' "$tag"
}

# pages_release_cosign CACHE_DIR — print the path of the pinned cosign,
# downloading it when the cached copy is absent or not the pinned bytes. The
# digest is checked on every call.
pages_release_cosign() {
  local cache="$1" arch want path tmp
  arch="$(pages_release_arch)" || return 1
  case "$arch" in
    amd64) want="$PAGES_COSIGN_SHA256_AMD64" ;;
    arm64) want="$PAGES_COSIGN_SHA256_ARM64" ;;
  esac
  install -d -m 0700 "$cache" && chmod 0700 "$cache" || return 1
  pages_release_private_dir "$cache" || return 1
  path="$cache/cosign-${PAGES_COSIGN_VERSION}-linux-${arch}"
  if [[ -n "${PAGES_COSIGN_BIN:-}" ]]; then
    tmp="${path}.copy"
    cp -f --no-preserve=ownership "$PAGES_COSIGN_BIN" "$tmp" || return 1
  elif [[ -f "$path" && "$(sha256sum "$path" | awk '{print $1}')" == "$want" ]]; then
    printf '%s' "$path"
    return 0
  else
    tmp="${path}.download"
    pages_release_get "${PAGES_COSIGN_URL:-https://github.com/sigstore/cosign/releases/download/${PAGES_COSIGN_VERSION}}/cosign-linux-${arch}" "$tmp" "$PAGES_RELEASE_MAX_BINARY" || return 1
  fi
  if [[ "$(sha256sum "$tmp" | awk '{print $1}')" != "$want" ]]; then
    rm -f "$tmp"
    echo "cosign ${PAGES_COSIGN_VERSION} does not match its pinned digest — refusing to run it" >&2
    return 1
  fi
  chmod 0755 "$tmp" && mv -f "$tmp" "$path" && printf '%s' "$path"
}

# pages_release_verify_blob COSIGN FILE — FILE's .sigstore.json bundle must be
# a signature by the release identity.
pages_release_verify_blob() {
  local cosign="$1" file="$2" extra=()
  [[ -f "${file}.sigstore.json" ]] || { echo "no signature for ${file##*/} — refusing an unsigned release" >&2; return 1; }
  [[ -n "${PAGES_SIGSTORE_TRUSTED_ROOT:-}" ]] && extra=(--trusted-root "$PAGES_SIGSTORE_TRUSTED_ROOT")
  "$cosign" verify-blob --bundle "${file}.sigstore.json" \
    --certificate-identity "$PAGES_RELEASE_IDENTITY" \
    --certificate-oidc-issuer "$PAGES_RELEASE_ISSUER" "${extra[@]}" "$file" >/dev/null 2>&1 \
    || { echo "signature verification FAILED for ${file##*/} (signer must be ${PAGES_RELEASE_IDENTITY})" >&2; return 1; }
}

# pages_release_private_dir DIR — DIR is a directory owned by this user, mode
# 0700, and every directory above it is owned by root or this user and is
# either closed to group/other writes or sticky.
pages_release_private_dir() {
  local dir me owner mode p
  dir="$(readlink -f "$1")" || return 1
  me="$(id -u)"
  read -r owner mode < <(stat -c '%u %a' "$dir") || return 1
  if [[ ! -d "$dir" || -L "$dir" || "$owner" != "$me" || "$mode" != "700" ]]; then
    echo "staging dir $dir must be a directory owned by uid $me with mode 0700 — refusing it" >&2
    return 1
  fi
  p="$dir"
  while [[ "$p" != "/" ]]; do
    p="$(dirname "$p")"
    read -r owner mode < <(stat -c '%u %a' "$p") || return 1
    if [[ "$owner" != "0" && "$owner" != "$me" ]]; then
      echo "staging dir $dir sits under $p, owned by uid $owner — another user could replace it" >&2
      return 1
    fi
    if (( (8#$mode & 8#022) != 0 && (8#$mode & 8#1000) == 0 )); then
      echo "staging dir $dir sits under $p (mode $mode), which others can write to — they could replace it" >&2
      return 1
    fi
  done
}

# pages_release_fetch TAG DIR CACHE — download TAG's files for this box into
# DIR (made private, see pages_release_private_dir), verify them there, and
# print the verified binary's path. A failed check leaves no binary behind.
pages_release_fetch() {
  local tag="$1" dir="$2" cache="$3" arch cosign base name want got max bin
  pages_release_is_tag "$tag" || { echo "not a release tag: $tag (want vYYYY.MM.DD.N)" >&2; return 1; }
  arch="$(pages_release_arch)" || return 1
  cosign="$(pages_release_cosign "$cache")" || return 1
  base="${PAGES_RELEASE_BASE_URL:-https://github.com/${PAGES_RELEASE_REPO}/releases/download}/${tag}"
  bin="pages-linux-${arch}"
  install -d -m 0700 "$dir" && chmod 0700 "$dir" || return 1
  pages_release_private_dir "$dir" || return 1
  for name in SHA256SUMS SHA256SUMS.sigstore.json release.json "${bin}.sigstore.json" "$bin"; do
    max="$PAGES_RELEASE_MAX_META"
    [[ "$name" == "$bin" ]] && max="$PAGES_RELEASE_MAX_BINARY"
    pages_release_get "$base/$name" "$dir/$name" "$max" || { echo "could not download ${name} for ${tag}" >&2; return 1; }
  done
  pages_release_verify_blob "$cosign" "$dir/SHA256SUMS" || { rm -f "${dir:?}/$bin"; return 1; }
  for name in "$bin" release.json; do
    want="$(awk -v n="$name" '$2==n || $2=="*"n {print $1}' "$dir/SHA256SUMS")"
    got="$(sha256sum "$dir/$name" | awk '{print $1}')"
    if [[ ${#want} -ne 64 || "$want" != "$got" ]]; then
      rm -f "${dir:?}/$bin"
      echo "${name} does not match the signed SHA256SUMS — refusing it" >&2
      return 1
    fi
  done
  if ! grep -Eq "\"tag\"[[:space:]]*:[[:space:]]*\"${tag//./\\.}\"" "$dir/release.json"; then
    rm -f "${dir:?}/$bin"
    echo "release.json does not name ${tag} — refusing a release served under another tag" >&2
    return 1
  fi
  pages_release_verify_blob "$cosign" "$dir/$bin" || { rm -f "${dir:?}/$bin"; return 1; }
  chmod 0755 "$dir/$bin"
  printf '%s' "$dir/$bin"
}

pages_install_usage() {
  cat <<'USAGE'
Usage: sudo bash install.sh [--tag vYYYY.MM.DD.N]

Verifies and installs the latest (or named) signed Pages release, then runs its
interactive `pages bootstrap`. Scripted: PAGES_BOOTSTRAP_NON_INTERACTIVE=1 and
the variables `pages bootstrap --help` lists.
USAGE
}

pages_install() {
  local tag="${PAGES_RELEASE_TAG:-}" bin
  [[ "${PAGES_FROM_SOURCE:-0}" != 1 ]] || { echo "$PAGES_NO_SOURCE_BUILD" >&2; exit 1; }
  while [[ $# -gt 0 ]]; do
    case "$1" in
      -h|--help) pages_install_usage; exit 0 ;;
      --from-source) echo "$PAGES_NO_SOURCE_BUILD" >&2; exit 1 ;;
      --tag=*) tag="${1#--tag=}"; shift ;;
      --tag)
        [[ $# -ge 2 ]] || { echo "--tag requires a vYYYY.MM.DD.N value" >&2; exit 2; }
        tag="$2"; shift 2 ;;
      *) echo "Unknown argument $1; try --help" >&2; exit 2 ;;
    esac
  done
  [[ $EUID == 0 ]] || { echo 'Run with sudo bash install.sh' >&2; exit 1; }
  command -v dnf >/dev/null || { echo 'Fedora/RHEL with dnf is required' >&2; exit 1; }
  pages_release_tools
  if [[ -z "$tag" ]]; then
    echo "» finding the latest release"
    tag="$(pages_release_latest_tag)" || { echo "could not read the latest release from GitHub" >&2; exit 1; }
  fi
  # Global, so the EXIT trap still sees it.
  PAGES_INSTALL_TMP="$(mktemp -d /tmp/pages-install-XXXXXX)"
  trap 'rm -rf "$PAGES_INSTALL_TMP"' EXIT
  echo "» downloading and verifying signed release ${tag}"
  bin="$(pages_release_fetch "$tag" "$PAGES_INSTALL_TMP/stage" "${PAGES_COSIGN_CACHE_DIR:-/var/cache/pages-cosign}")"
  unset GH_TOKEN GITHUB_TOKEN
  # bootstrap copies the binary into the release it installs, so the staging
  # directory can go when it returns. Prompts read the TTY even when stdin is a
  # pipe.
  "$bin" bootstrap
}

# Run unless sourced; BASH_SOURCE is empty when piped into bash.
if [[ -z "${BASH_SOURCE[0]:-}" || "${BASH_SOURCE[0]}" == "$0" ]]; then
  pages_install "$@"
fi
