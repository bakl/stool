#!/usr/bin/env bash
# stool:scope=single
# stool:target=remote
set -euo pipefail

SUDO=""; [ "$(id -u)" -ne 0 ] && SUDO="sudo"

domain="{{domain}}"
[ -n "$domain" ] || { echo "no domain provided" >&2; exit 1; }

root="/var/www/$domain"
conf="/etc/nginx/sites-available/$domain"

$SUDO mkdir -p "$root"
if [ ! -f "$root/index.html" ]; then
  echo "<h1>$domain</h1>" | $SUDO tee "$root/index.html" >/dev/null
fi

$SUDO tee "$conf" >/dev/null <<EOF
server {
    listen 80;
    listen [::]:80;
    server_name $domain;
    root $root;
    index index.html;
    location / { try_files \$uri \$uri/ =404; }
}
EOF

# Debian/Ubuntu style sites-enabled; otherwise the conf in conf.d is picked up.
if [ -d /etc/nginx/sites-enabled ]; then
  $SUDO ln -sf "$conf" /etc/nginx/sites-enabled/"$domain"
fi

$SUDO nginx -t
$SUDO systemctl reload nginx 2>/dev/null || $SUDO nginx -s reload
echo "http config for $domain installed."
echo "next: run certbot (e.g. certbot --nginx -d $domain) to add HTTPS."
