#!/usr/bin/env bash
# Installs Passify on a fresh Ubuntu/Debian server:
#   sudo ./install.sh ./passifyd            # binary next to the script
#   sudo ./install.sh https://…/passifyd    # or a URL
#
# What it sets up, all visible afterwards:
#   /opt/passify/passifyd         the daemon (one file, panel included)
#   /opt/passify/data/            database, secrets key, api-token, files
#   /etc/passify/passify.env      settings (ports, listen address, email)
#   passify.service               runs it, restarts it when it exits
#   passify-rollback.service      puts passifyd.prev back if a new version
#                                 keeps failing to start
# Docker Engine is installed from Docker's apt repository when missing.
set -euo pipefail

SRC="${1:-./passifyd}"
DIR=/opt/passify
ENV_FILE=/etc/passify/passify.env

[ "$(id -u)" = 0 ] || { echo "Run as root (sudo)." >&2; exit 1; }

if ! command -v docker >/dev/null 2>&1; then
  echo "▸ Installing Docker Engine"
  apt-get update -qq
  apt-get install -y -qq ca-certificates curl
  install -m 0755 -d /etc/apt/keyrings
  . /etc/os-release
  curl -fsSL "https://download.docker.com/linux/${ID}/gpg" -o /etc/apt/keyrings/docker.asc
  chmod a+r /etc/apt/keyrings/docker.asc
  echo "deb [arch=$(dpkg --print-architecture) signed-by=/etc/apt/keyrings/docker.asc] https://download.docker.com/linux/${ID} ${VERSION_CODENAME} stable" \
    > /etc/apt/sources.list.d/docker.list
  apt-get update -qq
  apt-get install -y -qq docker-ce docker-ce-cli containerd.io docker-buildx-plugin docker-compose-plugin
  systemctl enable --now docker
fi

echo "▸ Installing passifyd to $DIR"
install -d -m 0755 "$DIR" "$DIR/data" /etc/passify
TMP="$(mktemp)"
case "$SRC" in
  http://*|https://*) curl -fsSL "$SRC" -o "$TMP" ;;
  *) cp "$SRC" "$TMP" ;;
esac
chmod 0755 "$TMP"
"$TMP" --version >/dev/null || { echo "That file doesn't run as passifyd." >&2; exit 1; }
[ -f "$DIR/passifyd" ] && cp -p "$DIR/passifyd" "$DIR/passifyd.prev"
mv "$TMP" "$DIR/passifyd"

if [ ! -f "$ENV_FILE" ]; then
  cat > "$ENV_FILE" <<CONF
# Passify settings. Restart after changing: systemctl restart passify
PASSIFY_DATA=$DIR/data
# The panel and API. 0.0.0.0 makes them reachable from your network;
# keep 127.0.0.1 and use an SSH tunnel if the server is on the internet.
PASSIFY_LISTEN=0.0.0.0:7171
PASSIFY_HTTP_PORT=80
PASSIFY_HTTPS_PORT=443
# Let's Encrypt account email (not needed behind a Cloudflare Tunnel).
#PASSIFY_ACME_EMAIL=
# A password for the panel instead of the api-token.
#PASSIFY_PASSWORD=
CONF
  chmod 0600 "$ENV_FILE"
fi

cat > /etc/systemd/system/passify.service <<UNIT
[Unit]
Description=Passify
After=network-online.target docker.service
Wants=network-online.target
Requires=docker.service
# Ten starts in a minute (a crash loop): passify-rollback.service restores the
# previous binary if the one running is a fresh update, then starts it.
StartLimitIntervalSec=60
StartLimitBurst=10
OnFailure=passify-rollback.service

[Service]
EnvironmentFile=$ENV_FILE
WorkingDirectory=$DIR
ExecStart=$DIR/passifyd
Restart=always
RestartSec=2
# Containers belong to Docker, not to this unit: stopping Passify leaves
# every service running.
KillMode=process

[Install]
WantedBy=multi-user.target
UNIT

cat > /etc/systemd/system/passify-rollback.service <<UNIT
[Unit]
Description=Restore the previous Passify after a failed update

[Service]
Type=oneshot
# Only an update that never booted is undone: passifyd writes
# passifyd.pending when it installs one and removes it once the new
# version is up. Any other failure just gets another start.
ExecStart=/bin/sh -c 'if [ -f $DIR/passifyd.pending ] && [ -f $DIR/passifyd.prev ]; then mv -f $DIR/passifyd $DIR/passifyd.failed && mv -f $DIR/passifyd.prev $DIR/passifyd; fi; rm -f $DIR/passifyd.pending; sleep 2; systemctl reset-failed passify.service; systemctl start passify.service'
UNIT

systemctl daemon-reload
systemctl enable passify.service >/dev/null
systemctl restart passify.service

echo "▸ Waiting for Passify"
for _ in $(seq 1 30); do
  [ -s "$DIR/data/api-token" ] && break
  sleep 1
done
systemctl --no-pager --lines=0 status passify.service | head -3 || true
IP="$(hostname -I 2>/dev/null | awk '{print $1}')"
echo
echo "Passify $("$DIR/passifyd" --version) is running."
echo "  Panel:     http://${IP:-<server-ip>}:7171"
echo "  Sign in:   sudo cat $DIR/data/api-token"
echo "  Settings:  $ENV_FILE"
echo "  Logs:      journalctl -u passify -f"
