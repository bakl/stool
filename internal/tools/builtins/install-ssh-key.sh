#!/usr/bin/env bash
# stool:scope=multi
# stool:target=remote
set -euo pipefail

# stool will list your local ~/.ssh/*.pub keys and substitute the chosen
# key's contents in place of {{sshpubkey}} before this runs on the host.
key="{{sshpubkey}}"
[ -n "$key" ] || { echo "no public key selected" >&2; exit 1; }

mkdir -p ~/.ssh && chmod 700 ~/.ssh
touch ~/.ssh/authorized_keys && chmod 600 ~/.ssh/authorized_keys

if grep -qxF "$key" ~/.ssh/authorized_keys; then
  echo "key already present in authorized_keys"
else
  printf '%s\n' "$key" >> ~/.ssh/authorized_keys
  echo "key added to authorized_keys"
fi
