#!/usr/bin/env bash
# stool:scope=multi
# stool:target=remote
set -euo pipefail

SUDO=""; [ "$(id -u)" -ne 0 ] && SUDO="sudo"

if command -v nginx >/dev/null 2>&1; then
  echo "nginx already installed: $(nginx -v 2>&1)"
  exit 0
fi

if command -v apt-get >/dev/null 2>&1; then
  $SUDO apt-get update
  $SUDO apt-get install -y nginx
elif command -v dnf >/dev/null 2>&1; then
  $SUDO dnf install -y nginx
elif command -v yum >/dev/null 2>&1; then
  $SUDO yum install -y nginx
else
  echo "no supported package manager (apt/dnf/yum) found" >&2
  exit 1
fi

$SUDO systemctl enable --now nginx 2>/dev/null || true
nginx -v 2>&1
echo "done."
