#!/usr/bin/env bash
# SPDX-License-Identifier: BUSL-1.1
# Copyright (c) 2026 ElcanoTek, Inc.
# scripts/bootstrap.sh — install.sh under its older name.
#
# install.sh downloads and verifies the signed release and runs its
# `pages bootstrap`. Nothing is read from the tree this script sits in, and
# nothing is built. On an installed box, `sudo pages bootstrap` reconfigures.
#
# Usage: sudo bash scripts/bootstrap.sh [--tag vYYYY.MM.DD.N]
set -euo pipefail
exec bash "$(dirname "${BASH_SOURCE[0]}")/../install.sh" "$@"
