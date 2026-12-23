#!/usr/bin/env bash
# Fresh-machine end-to-end test: what a new user does, on clean Ubuntu
# machines, driven through the passify CLI.
#
#   1. Launch two clean Ubuntu 24.04 machines (Incus system containers:
#      real systemd, apt, their own network; Docker runs inside).
#   2. Install the previous release on "main" with this checkout's
#      install.sh, as the README one-liner will once this is released
#      (Docker from apt included).
#   3. Deploy a stack with `passify up`: a Dockerfile app, a static site
#      and a Postgres database; check they answer through the proxy and
#      write a row to the database.
#   4. `passify update --file` to the build under test; check it restarted
#      as that version, nothing went down and the row is still there.
#   5. Add "node2" (servers.add) and run this build's install.sh --agent
#      on it; wait for the WireGuard mesh (kernel mode) to connect.
#   6. Move the app to node2 (its passify.json names the server; the
#      environment follows the file): it must still answer through the
#      main server's proxy and reach the database on main by name.
#
# Usage: scripts/e2e-fresh/run.sh <passifyd-linux-amd64> <passify CLI>
#
#   FROM_VERSION   release to install first (default: the latest release;
#                  "none" installs the build under test with this
#                  checkout's install.sh and skips the update step)
#   GITHUB_TOKEN   reads the (private) repository's releases
#   PASSIFY_REPO   owner/name (default szydlovski/passify)
#   E2E_IMAGE      Incus image (default images:ubuntu/24.04)
#   E2E_NAME       machine name prefix (default pfe-<random>)
#   E2E_PREP       a script run as root in each machine before installing
#                  (e.g. proxy settings in a sandbox); optional
#   E2E_DOCKER_MIRROR  a Docker Hub mirror for the machines' Docker (e.g.
#                  https://mirror.gcr.io) when Hub's pull limit bites
#   E2E_WG_MODE    WireGuard mode the mesh must use (default kernel; "any")
#   KEEP=1         leave the machines running afterwards (always on failure
#                  when KEEP=fail)
#
# Needs Incus (scripts/e2e-fresh/setup-host.sh sets it up once), curl and
# python3 on this machine.
set -euo pipefail

BIN="${1:?usage: run.sh <passifyd-linux-amd64> <passify CLI>}"
CLI="${2:?usage: run.sh <passifyd-linux-amd64> <passify CLI>}"
BIN="$(realpath "$BIN")"
CLI="$(realpath "$CLI")"
HERE="$(cd "$(dirname "$0")" && pwd)"
ROOT="$(cd "$HERE/../.." && pwd)"
REPO="${PASSIFY_REPO:-szydlovski/passify}"
IMAGE="${E2E_IMAGE:-images:ubuntu/24.04}"
NAME="${E2E_NAME:-pfe-$(printf "%04x%04x" $RANDOM $RANDOM)}"
MAIN="$NAME-main"
NODE="$NAME-node2"
WG_MODE="${E2E_WG_MODE:-kernel}"
INCUS="$(command -v incus || command -v lxc || true)"
[ -n "$INCUS" ] || { echo "Incus isn't installed: run scripts/e2e-fresh/setup-host.sh once (sudo)." >&2; exit 2; }
WORK="$(mktemp -d)"
export PASSIFY_CONFIG="$WORK/cli.json"
echo N > "$WORK/apparmor-off"
chmod 755 "$WORK"
START=$SECONDS

step() { printf '\n\033[1m▸ %s\033[0m  (%ds)\n' "$*" "$((SECONDS - START))"; }
fail() { echo "✗ $*" >&2; exit 1; }
ok() { echo "  ✓ $*"; }
vm() { local m="$1"; shift; "$INCUS" exec "$m" -- "$@"; }
p() { "$CLI" "$@"; }
# json EXPR reads JSON on stdin and prints a Python expression over it (j).
json() { python3 -c "import json,sys; j=json.load(sys.stdin); v=$1; print(v if not isinstance(v,(dict,list)) else json.dumps(v))"; }
# retry SECONDS CMD… runs CMD until it succeeds or the time is up.
retry() {
  local until=$((SECONDS + $1)); shift
  until "$@" >/dev/null 2>&1; do
    [ $SECONDS -lt $until ] || return 1
    sleep 3
  done
}

cleanup() {
  local code=$?
  if [ $code -ne 0 ]; then
    echo; echo "── What the machines say (failed after $((SECONDS - START))s) ──"
    for m in "$MAIN" "$NODE"; do
      "$INCUS" info "$m" >/dev/null 2>&1 || continue
      echo "── $m: network ──"
      vm "$m" sh -c 'ip -br addr; ip route; getent ahosts api.github.com; curl -sS -o /dev/null -w "%{remote_ip} %{http_code}\n" --max-time 10 https://api.github.com/zen' 2>&1 || true
      echo "── $m: journal ──"
      vm "$m" journalctl -u passify -u passify-agent --no-pager -n 80 2>/dev/null || true
      echo "── $m: containers ──"
      vm "$m" docker ps -a --format '{{.Names}}\t{{.Status}}\t{{.Image}}' 2>/dev/null || true
    done
    [ -n "${PASSIFY_TOKEN:-}" ] && { echo "── passify status ──"; p status 2>&1 || true; echo "── ops ──"; p ops 2>&1 | head -20 || true; }
  fi
  if [ "${KEEP:-}" = 1 ] || { [ "${KEEP:-}" = fail ] && [ $code -ne 0 ]; }; then
    echo "Kept $MAIN and $NODE (incus delete -f $MAIN $NODE when done)."
  else
    "$INCUS" delete -f "$MAIN" "$NODE" >/dev/null 2>&1 || true
  fi
  rm -rf "$WORK"
  [ $code -eq 0 ] && printf '\n\033[1;32m✓ Fresh-machine test passed in %ds\033[0m\n' "$((SECONDS - START))"
  exit $code
}
trap cleanup EXIT

launch() {
  local m="$1"
  # nesting lets Docker run inside; the intercepts let it create device
  # nodes and xattrs the way image layers need.
  timeout 600 "$INCUS" launch "$IMAGE" "$m" -q \
    -c security.nesting=true \
    -c security.syscalls.intercept.mknod=true \
    -c security.syscalls.intercept.setxattr=true \
    -c raw.lxc=lxc.apparmor.profile=unconfined
  # Unconfined AppArmor: under the host's LXC profile current runc can't
  # set a container's net.ipv4.ip_unprivileged_port_start ("open sysctl
  # …: permission denied"). Docker inside then must not try AppArmor
  # either (it can't read the profiles), so it is told AppArmor is off.
  # A VM has neither layer; this is only how the test machines work.
  "$INCUS" config device add "$m" apparmor-off disk source="$WORK/apparmor-off" \
    path=/sys/module/apparmor/parameters/enabled readonly=true -q >/dev/null
  # /dev/net/tun, as on any VPS: WireGuard falls back to it (userspace)
  # where the kernel module is missing.
  "$INCUS" config device add "$m" tun unix-char path=/dev/net/tun -q >/dev/null
}

# boot waits for systemd and an IPv4 address, then runs E2E_PREP.
boot() {
  local m="$1"
  retry 180 sh -c "$INCUS exec $m -- systemctl is-system-running | grep -qE 'running|degraded'" \
    || { vm "$m" systemctl --failed --no-pager || true; fail "$m didn't finish booting"; }
  if ! retry 20 sh -c "$INCUS exec $m -- ip -4 -o addr show eth0 | grep -q inet"; then
    # Images without cloud-init's network config: plain DHCP on eth0.
    vm "$m" sh -c 'printf "network:\n  version: 2\n  ethernets:\n    eth0:\n      dhcp4: true\n" > /etc/netplan/90-e2e.yaml && chmod 600 /etc/netplan/90-e2e.yaml && netplan apply'
    retry 60 sh -c "$INCUS exec $m -- ip -4 -o addr show eth0 | grep -q inet" || fail "$m got no IPv4 address"
  fi
  vm "$m" sh -c '! command -v docker' || fail "$m already has Docker: not a clean machine"
  if [ -n "${E2E_DOCKER_MIRROR:-}" ]; then
    vm "$m" sh -c "mkdir -p /etc/docker && printf '{\"registry-mirrors\": [\"%s\"]}\n' '$E2E_DOCKER_MIRROR' > /etc/docker/daemon.json"
  fi
  if [ -n "${E2E_PREP:-}" ]; then
    "$INCUS" file push "$E2E_PREP" "$m/root/e2e-prep.sh" -q
    vm "$m" bash /root/e2e-prep.sh
  fi
}

ipv4() { vm "$1" ip -4 -o addr show eth0 | awk '{split($4,a,"/"); print a[1]; exit}'; }

# gh GET path: the GitHub API, with the token when there is one.
gh_api() {
  local auth=()
  [ -n "${GITHUB_TOKEN:-}" ] && auth=(-H "Authorization: Bearer $GITHUB_TOKEN")
  curl -fsSL "${auth[@]}" -H "Accept: application/vnd.github+json" "https://api.github.com/repos/$REPO/$1"
}
# get HOST PATH: a page from main's proxy (port 80) for that host.
get() { curl -fsS --max-time 10 -H "Host: $1" "http://$MAIN_IP${2:-/}"; }
answers() { get "$1" "${3:-/}" | grep -q "$2"; }

CANDIDATE="$("$BIN" --version)"
FROM="${FROM_VERSION:-}"
if [ -z "$FROM" ]; then
  FROM="$(gh_api releases/latest | json "j['tag_name']")"
fi
FROM="${FROM#v}"
echo "Build under test: passifyd $CANDIDATE ($(basename "$BIN")); CLI $("$CLI" version | sed -n 1p)"
echo "Machines: $MAIN, $NODE ($IMAGE); first install: ${FROM/none/the build under test}"

# ---------------------------------------------------------------- machines
step "Launching two clean Ubuntu machines"
launch "$MAIN"
launch "$NODE"
boot "$MAIN"
boot "$NODE"
MAIN_IP="$(ipv4 "$MAIN")"
NODE_IP="$(ipv4 "$NODE")"
ok "$MAIN at $MAIN_IP, $NODE at $NODE_IP"

# ----------------------------------------------------------------- install
{
if [ "$FROM" = none ]; then
  step "Installing the build under test with this checkout's install.sh"
  "$INCUS" file push "$ROOT/scripts/install.sh" "$MAIN/root/install.sh" -q
  "$INCUS" file push "$BIN" "$MAIN/root/passifyd" -q
  vm "$MAIN" env PASSIFY_LISTEN=0.0.0.0:7171 bash /root/install.sh /root/passifyd
else
  # This checkout's install.sh is what releases/latest/download/install.sh
  # serves once this build is released; it installs the previous release.
  step "Installing Passify $FROM with install.sh (the README one-liner)"
  "$INCUS" file push "$ROOT/scripts/install.sh" "$MAIN/root/install.sh" -q
  vm "$MAIN" env PASSIFY_LISTEN=0.0.0.0:7171 PASSIFY_GITHUB_TOKEN="${GITHUB_TOKEN:-}" PASSIFY_REPO="$REPO" \
    bash /root/install.sh --version "$FROM"
fi
} 2>&1 | tee "$WORK/install.log"
grep -qF "Panel:     http://$MAIN_IP:7171" "$WORK/install.log" || fail "install.sh didn't print the panel's address (http://$MAIN_IP:7171)"
vm "$MAIN" systemctl is-active --quiet passify || fail "passify.service isn't running"
vm "$MAIN" docker info >/dev/null || fail "Docker doesn't run on $MAIN"
export PASSIFY_SERVER="http://$MAIN_IP:7171"
PASSIFY_TOKEN="$(vm "$MAIN" cat /opt/passify/data/api-token)"
export PASSIFY_TOKEN
retry 60 p status || fail "the API doesn't answer at $PASSIFY_SERVER"
RUNNING="$(p --json api GET /system | json "j['version']")"
WANT="$CANDIDATE"; [ "$FROM" = none ] || WANT="$FROM"
[ "$RUNNING" = "$WANT" ] || fail "main runs $RUNNING, expected $WANT"
ok "Passify $RUNNING answers at $PASSIFY_SERVER"
curl -fsS --max-time 5 "http://$MAIN_IP:7171/" | grep -qi '<html' || fail "the panel doesn't load"
ok "the panel loads"

# ------------------------------------------------------------------ deploy
step "Deploying a stack with passify up (Dockerfile app, static site, Postgres)"
STACK="$WORK/fresh"
mkdir -p "$STACK/web" "$STACK/site"
cat > "$STACK/passify.json" <<'JSON'
{
  "name": "fresh",
  "services": {
    "db": { "database": { "engine": "postgres", "version": "17" } },
    "web": {
      "build": { "builder": "dockerfile", "context": "web", "dockerfile": "web/Dockerfile" },
      "env": { "DATABASE_URL": "${{db.url}}" },
      "domains": [{ "host": "web.fresh.test", "port": 80, "https": false }]
    },
    "site": {
      "kind": "static",
      "build": { "builder": "none", "context": "site" },
      "domains": [{ "host": "site.fresh.test", "https": false }]
    }
  }
}
JSON
cat > "$STACK/web/Dockerfile" <<'DOCKER'
FROM nginx:alpine
RUN echo "fresh-web-ok" > /usr/share/nginx/html/index.html
DOCKER
echo '<!doctype html><title>site</title><p>fresh-site-ok</p>' > "$STACK/site/index.html"
p up "$STACK" --project fresh --env production
retry 90 answers web.fresh.test fresh-web-ok || fail "web.fresh.test doesn't answer through the proxy"
ok "the app answers through the proxy"
retry 60 answers site.fresh.test fresh-site-ok || fail "site.fresh.test doesn't answer through the proxy"
ok "the static site answers through the proxy"

# ctr MACHINE NAME: the running container of service fresh.production.NAME.
ctr() { vm "$1" docker ps --filter label=dev.passify.project=fresh --filter "label=dev.passify.name=$2" --format '{{.Names}}' | sed -n 1p; }
# psql runs SQL in the database container on the machine it runs on.
psql() {
  local on="$1" sql="$2" c
  c="$(ctr "$on" db)"
  [ -n "$c" ] || { echo "no database container on $on" >&2; return 1; }
  vm "$on" docker exec "$c" sh -c "psql -tA -U \"\${POSTGRES_USER:-postgres}\" -d \"\${POSTGRES_DB:-\${POSTGRES_USER:-postgres}}\" -c \"$sql\""
}
retry 60 psql "$MAIN" "select 1" || fail "the database doesn't take queries"
psql "$MAIN" "create table e2e(v text); insert into e2e values ('kept-across-update');" >/dev/null
ok "wrote a row to Postgres"

# ------------------------------------------------------------------ update
if [ "$FROM" != none ]; then
  step "Updating $FROM → $CANDIDATE with passify update --file"
  p update --file "$BIN"
  RUNNING="$(p --json api GET /system | json "j['version']")"
  [ "$RUNNING" = "$CANDIDATE" ] || fail "after the update main runs $RUNNING"
  vm "$MAIN" test ! -e /opt/passify/passifyd.pending || fail "passifyd.pending is still there after a good start"
  vm "$MAIN" test -x /opt/passify/passifyd.prev || fail "the previous binary wasn't kept"
  ok "running $CANDIDATE, $FROM kept as passifyd.prev"
  answers web.fresh.test fresh-web-ok || fail "the app stopped answering after the update"
  answers site.fresh.test fresh-site-ok || fail "the static site stopped answering after the update"
  [ "$(psql "$MAIN" "select v from e2e")" = kept-across-update ] || fail "the database row is gone after the update"
  ok "services kept running and the data is there"
fi

# -------------------------------------------------------------- 2nd server
step "Joining $NODE as a second server (install.sh --agent, WireGuard mesh)"
ADD="$(p --json api POST /servers --body '{"name":"node2"}')"
AGENT_TOKEN="$(echo "$ADD" | json "j['token']")"
[ -n "$AGENT_TOKEN" ] || fail "servers.add returned no token: $ADD"
# The one-liner Servers → Add server prints: main serves install.sh itself.
INSTALL="$(echo "$ADD" | json "j['install']")"
case "$INSTALL" in "curl -fsSL $PASSIFY_SERVER/install.sh | sudo bash -s -- --agent "*) ;; *) fail "unexpected install line: $INSTALL";; esac
vm "$NODE" bash -c "${INSTALL/sudo /}"
vm "$NODE" systemctl is-active --quiet passify-agent || fail "passify-agent isn't running on $NODE"
node() { p --json machines | json "next(m for m in j if m['name']=='node2')"; }
connected() {
  node | python3 -c "import json,sys; m=json.load(sys.stdin); h=(m.get('mesh') or {}).get('handshake'); sys.exit(0 if m['status']=='online' and h is not None and 0 <= h < 180 else 1)"
}
retry 120 connected || { p machines || true; fail "node2 didn't come online with a WireGuard handshake"; }
p machines
# The agent reports its WireGuard mode with its next report (every 15 s).
modes() { [ "$(p --json machines | json "sum(1 for m in j if (m.get('mesh') or {}).get('mode'))")" -ge 2 ]; }
retry 45 modes || true
MODE="$(node | json "(j.get('mesh') or {}).get('mode','')")"
MAIN_MODE="$(p --json machines | json "(j[0].get('mesh') or {}).get('mode','')")"
if [ "$WG_MODE" != any ]; then
  [ "$MODE" = "$WG_MODE" ] || fail "node2's WireGuard runs in ${MODE:-unknown} mode, expected $WG_MODE"
  [ "$MAIN_MODE" = "$WG_MODE" ] || fail "main's WireGuard runs in ${MAIN_MODE:-unknown} mode, expected $WG_MODE"
fi
ok "node2 online, mesh connected (main: $MAIN_MODE, node2: $MODE)"
[ "$(vm "$NODE" /opt/passify/passifyd --version)" = "$CANDIDATE" ] || fail "the agent isn't $CANDIDATE"
ok "the agent runs $CANDIDATE, as main does"

# The environment follows the uploaded passify.json, so the move goes
# through the file (passify move is refused there: managed_by_file).
step "Moving the app to node2 (\"server\": \"node2\" in passify.json, passify up)"
python3 - "$STACK/passify.json" <<'PY'
import json, sys
f = sys.argv[1]; j = json.load(open(f)); j["services"]["web"]["server"] = "node2"
json.dump(j, open(f, "w"), indent=2)
PY
p up "$STACK" --project fresh --env production
WEB="$(ctr "$NODE" web)"
[ -n "$WEB" ] || fail "no web container on node2"
[ -z "$(ctr "$MAIN" web)" ] || fail "web still runs on main after the move"
ok "web runs on node2"
retry 90 answers web.fresh.test fresh-web-ok || fail "web.fresh.test doesn't answer through main's proxy after the move"
ok "it answers through the main server's proxy, over the mesh"
retry 60 vm "$NODE" docker exec "$WEB" nc -z -w 3 db 5432 || fail "web on node2 can't reach db on main by name"
ok "web on node2 reaches db on main by name"
answers site.fresh.test fresh-site-ok || fail "the static site stopped answering"
p status
