#!/usr/bin/env bash
# Installs (or upgrades) Passify on an Ubuntu/Debian server. One line:
#
#   curl -fsSL https://github.com/szydlovski/passify/releases/latest/download/install.sh | sudo bash
#
# That downloads the latest release for this machine (amd64 or arm64),
# checks its sha256 and sets everything up. Running it again upgrades.
#   … | sudo bash -s -- --version 1.0.0   # a specific release
#   … --version 1.0.0 --older              # also when a newer one is installed
#   sudo ./install.sh ./passifyd           # a binary you built
#   sudo ./install.sh https://…/passifyd   # or one at a URL
# PASSIFY_REPO=owner/name picks a fork's releases.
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
#   … | sudo bash -s -- --agent https://passify.example.com pfs_…
# installs passifyd from that Passify (same version) as
# passify-agent.service, which reports to it and joins its WireGuard mesh,
# so services can run here. Agents update themselves to follow it.
set -euo pipefail

AGENT=""
OLDER=""
VERSION="${PASSIFY_VERSION:-latest}"
REPO="${PASSIFY_REPO:-szydlovski/passify}"
SRC=""
while [ $# -gt 0 ]; do
  case "$1" in
    --agent)
      AGENT=1
      AGENT_SERVER="${2:?--agent needs the main Passify URL}"
      AGENT_TOKEN="${3:?--agent needs the token from Add server}"
      AGENT_SERVER="${AGENT_SERVER%/}"
      shift 3 ;;
    --version) VERSION="${2:?--version needs a version, like 1.0.0}"; VERSION="${VERSION#v}"; shift 2 ;;
    --repo) REPO="${2:?--repo needs owner/name}"; shift 2 ;;
    --older) OLDER=1; shift ;;
    -h|--help) sed -n '2,31p' "$0" 2>/dev/null || true; exit 0 ;;
    -*) echo "Unknown option $1" >&2; exit 2 ;;
    *) SRC="$1"; shift ;;
  esac
done
# Where the panel listens on a new install. Keep loopback on any server the
# internet can reach; a VM on a private network may pass
#   sudo PASSIFY_LISTEN=0.0.0.0:7171 ./install.sh
LISTEN_DEFAULT="${PASSIFY_LISTEN:-127.0.0.1:7171}"
DIR=/opt/passify
ENV_FILE=/etc/passify/passify.env

[ "$(id -u)" = 0 ] || { echo "Run as root (sudo)." >&2; exit 1; }

# ---- preflight: say what's wrong before changing anything ----
case "$(uname -m)" in
  x86_64|amd64) ARCH=amd64 ;;
  aarch64|arm64) ARCH=arm64 ;;
  *) echo "Passify runs on amd64 and arm64 Linux, not $(uname -m)." >&2; exit 1 ;;
esac
if ! command -v docker >/dev/null 2>&1 && ! command -v apt-get >/dev/null 2>&1; then
  echo "No Docker and no apt-get: install Docker Engine first, then run this again." >&2
  exit 1
fi
command -v curl >/dev/null 2>&1 || { apt-get update -qq && apt-get install -y -qq curl ca-certificates; }
# curl, tried again when a server can't be reached or its name not found:
# starting Docker just now can cut the network off for a moment.
curl() {
  local n code
  for n in 2 4 8 16; do
    code=0
    command curl "$@" || code=$?
    case $code in 6|7) sleep "$n" ;; *) return $code ;; esac
  done
  command curl "$@"
}
MEM_MB=$(awk '/MemTotal/ {print int($2/1024)}' /proc/meminfo 2>/dev/null || echo 0)
[ "$MEM_MB" -gt 0 ] && [ "$MEM_MB" -lt 900 ] && echo "⚠ Only ${MEM_MB} MB of memory: builds may run out. 2 GB or more is comfortable." >&2
FREE_GB=$(df -Pk / | awk 'NR==2 {print int($4/1048576)}')
[ "${FREE_GB:-0}" -lt 10 ] && echo "⚠ ${FREE_GB} GB free on /: images and backups need room. 20 GB or more is comfortable." >&2
if [ -z "$AGENT" ] && command -v ss >/dev/null 2>&1; then
  BUSY="$(ss -ltnpH '( sport = :80 or sport = :443 )' 2>/dev/null | grep -v -e docker-proxy -e passify || true)"
  if [ -n "$BUSY" ]; then
    echo "⚠ Something else listens on port 80 or 443; Passify's proxy needs them:" >&2
    echo "$BUSY" | sed 's/^/    /' >&2
    echo "  Stop it (or set PASSIFY_HTTP_PORT/PASSIFY_HTTPS_PORT in $ENV_FILE) and restart passify." >&2
  fi
fi
# Ports for a new install: PASSIFY_HTTP_PORT=8080 PASSIFY_HTTPS_PORT=8443
# puts Passify next to a proxy that keeps 80 and 443 for now.
HTTP_PORT="${PASSIFY_HTTP_PORT:-80}" HTTPS_PORT="${PASSIFY_HTTPS_PORT:-443}"
if [ -z "$AGENT" ] && [ ! -f "$ENV_FILE" ] && command -v docker >/dev/null 2>&1; then
  for p in "$HTTP_PORT" "$HTTPS_PORT"; do
    TAKEN="$(docker ps --filter "publish=$p" --format '{{.Names}}' 2>/dev/null | grep -v '^passify-caddy$' | head -1 || true)"
    if [ -n "$TAKEN" ]; then
      echo "The container $TAKEN already has port $p, which Passify's proxy needs." >&2
      echo "Stop it, or install next to it on other ports by setting PASSIFY_HTTP_PORT and PASSIFY_HTTPS_PORT." >&2
      exit 1
    fi
  done
fi

if ! command -v docker >/dev/null 2>&1; then
  echo "▸ Installing Docker Engine"
  apt-get update -qq
  apt-get install -y -qq ca-certificates curl
  install -m 0755 -d /etc/apt/keyrings
  # In a subshell: os-release sets VERSION too, which would replace the
  # Passify version asked for (and "latest") with the OS's.
  OS_ID="$(. /etc/os-release && echo "$ID")"
  OS_CODENAME="$(. /etc/os-release && echo "$VERSION_CODENAME")"
  curl -fsSL "https://download.docker.com/linux/${OS_ID}/gpg" -o /etc/apt/keyrings/docker.asc
  chmod a+r /etc/apt/keyrings/docker.asc
  echo "deb [arch=$(dpkg --print-architecture) signed-by=/etc/apt/keyrings/docker.asc] https://download.docker.com/linux/${OS_ID} ${OS_CODENAME} stable" \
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
# fetch NAME DEST downloads a release asset. A private repository needs
# PASSIFY_GITHUB_TOKEN (a token that can read it); then the API is used.
fetch() {
  if [ -z "${PASSIFY_GITHUB_TOKEN:-}" ]; then
    if [ "$VERSION" = latest ]; then BASE="https://github.com/$REPO/releases/latest/download"
    else BASE="https://github.com/$REPO/releases/download/v$VERSION"; fi
    curl -fsSL "$BASE/$1" -o "$2" || {
      echo "Couldn't download $1 from github.com/$REPO. If the repository is private," >&2
      echo "set PASSIFY_GITHUB_TOKEN to a token that can read it: … | sudo PASSIFY_GITHUB_TOKEN=… bash" >&2
      exit 1
    }
    return
  fi
  local api="https://api.github.com/repos/$REPO/releases" rel url
  if [ "$VERSION" = latest ]; then rel="$api/latest"; else rel="$api/tags/v$VERSION"; fi
  # The asset's API url is the nearest "url" line above its "name". awk
  # reads to the end: exiting early would cut curl off mid-answer, and
  # pipefail would then end the install (curl: (23)).
  url="$(curl -fsSL -H "Authorization: Bearer $PASSIFY_GITHUB_TOKEN" -H "Accept: application/vnd.github+json" "$rel" |
    awk -v want="\"name\": \"$1\"," '/"url": ".*\/releases\/assets\//{u=$2} !found && index($0, want){gsub(/[",]/, "", u); print u; found=1}')"
  [ -n "$url" ] || { echo "Release $VERSION of $REPO has no $1." >&2; exit 1; }
  curl -fsSL -H "Authorization: Bearer $PASSIFY_GITHUB_TOKEN" -H "Accept: application/octet-stream" "$url" -o "$2"
}

TMP="$(mktemp)"
trap 'rm -f "$TMP" "$TMP.sha256"' EXIT
case "$SRC" in
  http://*|https://*) curl -fsSL "$SRC" -o "$TMP" ;;
  "")
    if [ -n "$AGENT" ]; then
      # The main server hands out the exact build it runs.
      echo "▸ Downloading passifyd ($ARCH) from $AGENT_SERVER"
      curl -fsSL -H "Authorization: Bearer $AGENT_TOKEN" "$AGENT_SERVER/api/v1/agent/binary?arch=$ARCH" -o "$TMP"
    else
      echo "▸ Downloading passifyd-linux-$ARCH ($VERSION) from github.com/$REPO"
      fetch "passifyd-linux-$ARCH" "$TMP"
      fetch "passifyd-linux-$ARCH.sha256" "$TMP.sha256"
      WANT="$(awk '{print $1}' "$TMP.sha256")"
      GOT="$(sha256sum "$TMP" | awk '{print $1}')"
      [ "$WANT" = "$GOT" ] || { echo "Checksum mismatch: got $GOT, the release says $WANT." >&2; exit 1; }
      echo "  sha256 $GOT ✓"
    fi ;;
  *) cp "$SRC" "$TMP" ;;
esac
chmod 0755 "$TMP"
NEW_VERSION="$("$TMP" --version)" || { echo "That file doesn't run as passifyd." >&2; exit 1; }
if [ -f "$DIR/passifyd" ]; then
  OLD_VERSION="$("$DIR/passifyd" --version 2>/dev/null || echo unknown)"
  # Both are x.y.z, and the new one sorts first: a step back.
  OLD_N="${OLD_VERSION%%-*}" NEW_N="${NEW_VERSION%%-*}"
  if [ -z "$AGENT$OLDER" ] && [ "$OLD_N" != "$NEW_N" ] && [[ "$OLD_N$NEW_N" =~ ^[0-9]+\.[0-9]+\.[0-9.]+$ ]] &&
     [ "$(printf '%s\n%s\n' "$OLD_N" "$NEW_N" | sort -V | head -n 1)" = "$NEW_N" ]; then
    echo "Passify $OLD_VERSION is installed, and $NEW_VERSION is older. It ignores settings it doesn't" >&2
    echo "know: before 2.0.0, domains with a password, a sign-in or an address list are open" >&2
    echo "to everyone. To install it anyway, add --older." >&2
    exit 1
  fi
  # Run again while an update is still failing to start: passifyd.prev is the
  # last version that worked, so it stays the one to go back to.
  UNPROVEN="$(head -n 1 "$DIR/passifyd.pending" 2>/dev/null || true)"
  if [ -n "$UNPROVEN" ] && [ -f "$DIR/passifyd.prev" ] && { [ "$UNPROVEN" = "$OLD_VERSION" ] || [ "$OLD_VERSION" = unknown ]; }; then
    echo "▸ Passify $OLD_VERSION hasn't started yet"
    OLD_VERSION="$("$DIR/passifyd.prev" --version 2>/dev/null || echo unknown)"
  else
    cp -p "$DIR/passifyd" "$DIR/passifyd.prev"
  fi
  echo "▸ Upgrading passifyd $OLD_VERSION → $NEW_VERSION (the old one stays as passifyd.prev)"
  # Unproven until it starts: passify-rollback.service then restores the old one.
  [ -n "$AGENT" ] || echo "$NEW_VERSION" > "$DIR/passifyd.pending"
fi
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
PASSIFY_HTTP_PORT=$HTTP_PORT
PASSIFY_HTTPS_PORT=$HTTPS_PORT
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
for _ in $(seq 1 60); do
  [ -s "$DIR/data/api-token" ] && [ ! -e "$DIR/passifyd.pending" ] && break
  sleep 1
done
if [ "$("$DIR/passifyd" --version)" != "$NEW_VERSION" ]; then
  echo "Passify $NEW_VERSION didn't start; $OLD_VERSION is back. See journalctl -u passify." >&2
  exit 1
elif [ -e "$DIR/passifyd.pending" ]; then
  echo "⚠ Passify $NEW_VERSION hasn't started yet. If it doesn't, $OLD_VERSION comes back by itself. See journalctl -u passify." >&2
fi
systemctl --no-pager --lines=0 status passify.service | head -3 || true
# The address the default route leaves from; hostname -I can list
# Docker's bridge (172.17.0.1) first.
IP="$(ip -4 route get 1.1.1.1 2>/dev/null | awk '{for (i = 1; i < NF; i++) if ($i == "src") {print $(i + 1); exit}}' || true)"
[ -n "$IP" ] || IP="$(hostname -I 2>/dev/null | awk '{print $1}' || true)"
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
