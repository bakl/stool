#!/usr/bin/env bash
# stool:scope=multi
# stool:target=remote
set -euo pipefail

SUDO=""; [ "$(id -u)" -ne 0 ] && SUDO="sudo"

if command -v certbot >/dev/null 2>&1; then
  echo "certbot already installed: $(certbot --version 2>&1)"
  exit 0
fi

if command -v apt-get >/dev/null 2>&1; then
  $SUDO apt-get update
  $SUDO apt-get install -y certbot python3-certbot-nginx
elif command -v dnf >/dev/null 2>&1; then
  $SUDO dnf install -y certbot python3-certbot-nginx
elif command -v yum >/dev/null 2>&1; then
  $SUDO yum install -y certbot python3-certbot-nginx
else
  echo "no supported package manager (apt/dnf/yum) found" >&2
  exit 1
fi

certbot --version 2>&1
echo "done. run certbot --nginx -d <domain> to obtain a certificate."
