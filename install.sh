#!/usr/bin/env bash
# Copyright 2026 QuickMedia contributors
# SPDX-License-Identifier: Apache-2.0
#
# install.sh — one-line installer for the qm QuickMedia deployment tool.
#
# This is the "tiup" stage of the two-stage model:
#   Stage 1  this script installs qm onto the machine you run it from.
#   Stage 2  qm drives the actual deployment over SSH:
#              qm component install <name> -host <ip>     # one host
#              qm cluster deploy -f topology.yaml         # multi-node
#
# Usage:
#   curl -fsSL https://raw.githubusercontent.com/yejinlei/quickmedia/main/install.sh | bash
#
# Env overrides:
#   QM_VERSION   release tag to install (default: latest)
#   QM_BIN_DIR   install directory (default: ~/.local/bin on macOS/Linux,
#                %USERPROFILE%\bin on Windows Git Bash)
#   QM_REPO      GitHub repo (default: yejinlei/quickmedia)

set -euo pipefail

REPO="${QM_REPO:-yejinlei/quickmedia}"
VERSION="${QM_VERSION:-latest}"

# Detect the platform the same way the release workflow names its artifacts.
case "$(uname -s)" in
  Linux)  GOOS="linux" ;;
  Darwin) GOOS="darwin" ;;
  MINGW*|MSYS*|CYGWIN*) GOOS="windows" ;;
  *) echo "unsupported OS: $(uname -s)" >&2; exit 1 ;;
esac

case "$(uname -m)" in
  x86_64|amd64) GOARCH="amd64" ;;
  arm64|aarch64) GOARCH="arm64" ;;
  *) echo "unsupported arch: $(uname -m)" >&2; exit 1 ;;
esac

EXT=""
if [ "$GOOS" = "windows" ]; then EXT=".exe"; fi

# Pick the install directory.
if [ -n "${QM_BIN_DIR:-}" ]; then
  BIN_DIR="$QM_BIN_DIR"
elif [ "$GOOS" = "windows" ]; then
  BIN_DIR="${USERPROFILE:-$HOME}/bin"
else
  BIN_DIR="${HOME}/.local/bin"
fi

ASSET="qm-${GOOS}-${GOARCH}${EXT}"
mkdir -p "$BIN_DIR"

if [ "$VERSION" = "latest" ]; then
  API_URL="https://api.github.com/repos/${REPO}/releases/latest"
  URL=$(curl -fsSL "$API_URL" \
    | grep -Eo '"browser_download_url": *"[^"]*'"${ASSET}"'"' \
    | head -n1 | sed -E 's/.*"browser_download_url": *"([^"]*)"/\1/')
  if [ -z "$URL" ]; then
    echo "error: could not find asset ${ASSET} in latest release of ${REPO}" >&2
    exit 1
  fi
else
  URL="https://github.com/${REPO}/releases/download/${VERSION}/${ASSET}"
fi

TMP="$(mktemp)"
trap 'rm -f "$TMP"' EXIT

echo "downloading qm from ${URL}"
curl -fsSL "$URL" -o "$TMP"
install -m 0755 "$TMP" "$BIN_DIR/qm${EXT}"

echo ""
echo "qm installed to $BIN_DIR/qm${EXT}"
echo "add it to your PATH and verify:"
echo "  export PATH=\"$BIN_DIR:\$PATH\""
echo "  qm version"
