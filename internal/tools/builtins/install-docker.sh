#!/usr/bin/env bash
# stool:scope=multi
# stool:target=remote
set -euo pipefail

SUDO=""; [ "$(id -u)" -ne 0 ] && SUDO="sudo"

if command -v docker >/dev/null 2>&1; then
  echo "docker already installed: $(docker --version)"
  exit 0
fi

echo "Installing Docker via get.docker.com ..."
curl -fsSL https://get.docker.com | $SUDO sh
$SUDO systemctl enable --now docker 2>/dev/null || true
docker --version
echo "done."
