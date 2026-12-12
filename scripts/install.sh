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
#
# Another server for an existing Passify (Servers → Add server prints this):
#   sudo ./install.sh --agent https://passify.example.com pfs_… ./passifyd
# installs /opt/passify/passifyd as passify-agent.service, which reports to
# that Passify and joins its WireGuard mesh, so services can run here.
set -euo pipefail

AGENT=""
if [ "${1:-}" = "--agent" ]; then
  AGENT=1
  AGENT_SERVER="${2:?--agent needs the main Passify URL}"
  AGENT_TOKEN="${3:?--agent needs the token from Add server}"
  shift 3
fi
SRC="${1:-./passifyd}"
# Where the panel listens on a new install. Keep loopback on any server the
# internet can reach; a VM on a private network may pass
#   sudo PASSIFY_LISTEN=0.0.0.0:7171 ./install.sh
LISTEN_DEFAULT="${PASSIFY_LISTEN:-127.0.0.1:7171}"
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

if ! command -v ip >/dev/null 2>&1; then
  apt-get install -y -qq iproute2
fi

echo "▸ Installing passifyd to $DIR"
install -d -m 0755 "$DIR" /etc/passify
TMP="$(mktemp)"
case "$SRC" in
  http://*|https://*) curl -fsSL "$SRC" -o "$TMP" ;;
  *) cp "$SRC" "$TMP" ;;
esac
chmod 0755 "$TMP"
"$TMP" --version >/dev/null || { echo "That file doesn't run as passifyd." >&2; exit 1; }
[ -f "$DIR/passifyd" ] && cp -p "$DIR/passifyd" "$DIR/passifyd.prev"
mv "$TMP" "$DIR/passifyd"

if [ -n "$AGENT" ]; then
  AGENT_ENV=/etc/passify/agent.env
  install -d -m 0700 "$DIR/agent"
  cat > "$AGENT_ENV" <<CONF
# Passify agent. Restart after changing: systemctl restart passify-agent
PASSIFY_SERVER=$AGENT_SERVER
PASSIFY_AGENT_TOKEN=$AGENT_TOKEN
PASSIFY_AGENT_DATA=$DIR/agent
CONF
  chmod 0600 "$AGENT_ENV"
  cat > /etc/systemd/system/passify-agent.service <<UNIT
[Unit]
Description=Passify agent
After=network-online.target docker.service
Wants=network-online.target
Requires=docker.service

[Service]
EnvironmentFile=$AGENT_ENV
ExecStart=$DIR/passifyd agent
Restart=always
RestartSec=5
# Containers belong to Docker: stopping the agent leaves them running.
KillMode=process

[Install]
WantedBy=multi-user.target
UNIT
  systemctl daemon-reload
  systemctl enable passify-agent.service >/dev/null
  systemctl restart passify-agent.service
  sleep 3
  systemctl --no-pager --lines=5 status passify-agent.service | head -8 || true
  echo
  echo "Passify agent $("$DIR/passifyd" --version) is running and reports to $AGENT_SERVER."
  echo "  The servers talk WireGuard over UDP 51820 (change it under the server's"
  echo "  Mesh card in the panel). Open it in the firewall here, or on the main"
  echo "  server: one side being reachable is enough."
  echo "  Logs:      journalctl -u passify-agent -f"
  exit 0
fi

install -d -m 0755 "$DIR/data"
if [ ! -f "$ENV_FILE" ]; then
  cat > "$ENV_FILE" <<CONF
# Passify settings. Restart after changing: systemctl restart passify
PASSIFY_DATA=$DIR/data
# The panel and API listen on loopback only, so nothing on the internet
# reaches them over plain HTTP. Open them through an SSH tunnel
# (ssh -L 7171:127.0.0.1:7171 you@server, then http://localhost:7171),
# or give the panel an HTTPS domain in Settings: the proxy reaches
# passifyd on the Docker bridge (PASSIFY_PROXY_LISTEN, set automatically).
# Only use 0.0.0.0 on a private network you trust: the panel controls
# Docker, so whoever signs in to it owns this server.
PASSIFY_LISTEN=$LISTEN_DEFAULT
PASSIFY_HTTP_PORT=80
PASSIFY_HTTPS_PORT=443
# Let's Encrypt account email (not needed behind a Cloudflare Tunnel).
#PASSIFY_ACME_EMAIL=
CONF
  chmod 0600 "$ENV_FILE"
elif grep -q '^PASSIFY_LISTEN=0\.0\.0\.0' "$ENV_FILE"; then
  echo "⚠ $ENV_FILE has PASSIFY_LISTEN=0.0.0.0: the panel is open over plain HTTP." >&2
  echo "  On an internet-facing server set PASSIFY_LISTEN=127.0.0.1:7171 and use" >&2
  echo "  an SSH tunnel or the panel's HTTPS domain." >&2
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
LISTEN="$(sed -n 's/^PASSIFY_LISTEN=//p' "$ENV_FILE" | tail -1)"
echo
echo "Passify $("$DIR/passifyd" --version) is running."
case "$LISTEN" in
  127.*|localhost:*|\[::1\]:*|"")
    echo "  Panel:     only on this server (${LISTEN:-127.0.0.1:7171}). From your computer:"
    echo "               ssh -L 7171:127.0.0.1:7171 ${SUDO_USER:-you}@${IP:-<server-ip>}"
    echo "             then open http://localhost:7171, and set a panel domain in"
    echo "             Settings to reach it over HTTPS."
    ;;
  *)
    echo "  Panel:     http://${IP:-<server-ip>}:${LISTEN##*:}  (plain HTTP: keep it off the internet)"
    ;;
esac
echo "  Sign in:   sudo cat $DIR/data/api-token"
echo "  Settings:  $ENV_FILE"
echo "  Logs:      journalctl -u passify -f"
