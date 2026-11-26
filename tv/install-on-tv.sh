#!/bin/sh
# Installs WiFi Transfer on an LG webOS TV that has Developer Mode turned on.
# Usage: ./install-on-tv.sh <TV IP address>
# You'll be asked for the passphrase shown in the TV's Developer Mode app.
set -e
cd "$(dirname "$0")"
[ -n "$1" ] || { echo "Usage: $0 <TV IP address>"; exit 1; }
[ -d node_modules ] || npm install --no-fund --no-audit
npx ares-setup-device --remove lgtv >/dev/null 2>&1 || true
npx ares-setup-device --add lgtv -i "host=$1" -i "port=9922" -i "username=prisoner"
npx ares-novacom --device lgtv --getkey
npx ares-install --device lgtv ../dist/com.wifitransfer.tv_1.0.0_all.ipk
npx ares-launch --device lgtv com.wifitransfer.tv
echo "Installed. WiFi Transfer is now in the TV's app list."
