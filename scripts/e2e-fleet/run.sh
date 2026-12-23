#!/usr/bin/env bash
# Two-server end-to-end test on this machine (see fleet.sh, which does the
# servers): a stack spread over both, then a cut link, a frozen server and
# killed daemons. Every check runs even when an earlier one failed; the end
# lists what didn't hold.
#
# Usage: scripts/e2e-fleet/run.sh <passifyd> <passify CLI>
#
#   KEEP=1     leave the servers running afterwards (fleet.sh env, fleet.sh down)
#   FLEET      name prefix (default passify-fleet-<pid>)
#
# Build both with CGO_ENABLED=0. About two minutes.
set -euo pipefail

[ $# -eq 2 ] || { sed -n '2,/^set -euo/p' "$0" | sed '$d; s/^# \{0,1\}//'; exit 2; }
BIN="$(realpath "$1")"
CLI="$(realpath "$2")"
HERE="$(cd "$(dirname "$0")" && pwd)"
export FLEET="${FLEET:-passify-fleet-$$}"
WORK="$(mktemp -d)"
export PASSIFY_CONFIG="$WORK/cli.json"
START=$SECONDS
FAILED=()

fleet() { "$HERE/fleet.sh" "$@"; }
p() { "$CLI" "$@"; }
step() { printf '\n\033[1m▸ %s\033[0m  (%ds)\n' "$*" "$((SECONDS - START))"; }
# check WHAT CMD…: passes when CMD does; the run goes on either way.
check() {
  local what="$1"; shift
  if "$@"; then echo "  ✓ $what"; else echo "  ✗ $what"; FAILED+=("$what"); fi
}
# within SECONDS CMD…: CMD succeeds before the time is up.
within() {
  local until=$((SECONDS + $1)); shift
  until "$@" >/dev/null 2>&1; do [ $SECONDS -lt $until ] || return 1; sleep 0.3; done
}
cleanup() {
  local code=$?
  [ ${#FAILED[@]} -eq 0 ] || code=1
  if [ $code -ne 0 ]; then
    echo; echo "── main's log ──"; fleet logs main 2>/dev/null | tail -40 || true
    echo "── node2's log ──"; fleet logs node2 2>/dev/null | tail -20 || true
  fi
  if [ "${KEEP:-}" = 1 ]; then echo "Kept: FLEET=$FLEET $HERE/fleet.sh env|down"; else fleet down; fi
  rm -rf "$WORK"
  if [ $code -eq 0 ]; then printf '\n✓ Two-server test passed in %ds\n' "$((SECONDS - START))"
  else printf '\n✗ Failed after %ds\n' "$((SECONDS - START))"; [ ${#FAILED[@]} -eq 0 ] || printf '  - %s\n' "${FAILED[@]}"; fi
  exit $code
}
trap cleanup EXIT

step "Starting two servers"
fleet up "$BIN" nginx:alpine postgres:17-alpine
eval "$(fleet env)"

# get HOST: a page through main's proxy.
get() { curl -fsS --max-time 5 -H "Host: $1" "http://$MAIN_IP/"; }
says() { get "$1.fleet.test" 2>/dev/null | grep -q "$2"; }
# quick SECONDS PATH: the API answers, whatever the status, in that time.
quick() { curl -sS -o /dev/null --max-time "$1" -H "Authorization: Bearer $PASSIFY_TOKEN" "$PASSIFY_SERVER/api/v1$2" 2>/dev/null; }
ctr() { fleet exec "$1" docker ps -q --filter label=dev.passify.project=fleet --filter "label=dev.passify.name=$2" | sed -n 1p; }
# from SERVER SERVICE CMD: run CMD in a service's container.
from() { local c; c="$(ctr "$1" "$2")"; [ -n "$c" ] && fleet exec "$1" docker exec "$c" sh -c "$3"; }

step "Deploying a stack over both"
mkdir -p "$WORK/st/app" "$WORK/st/site"
printf 'FROM nginx:alpine\nRUN echo built-ok > /usr/share/nginx/html/index.html\n' > "$WORK/st/app/Dockerfile"
echo '<p>site-ok</p>' > "$WORK/st/site/index.html"
cat > "$WORK/st/passify.json" <<'JSON'
{
  "name": "fleet",
  "services": {
    "db": { "database": { "engine": "postgres", "version": "17-alpine" } },
    "here": {
      "image": "nginx:alpine",
      "domains": [{ "host": "here.fleet.test", "port": 80, "https": false }]
    },
    "built": {
      "server": "node2",
      "build": { "builder": "dockerfile", "context": "app", "dockerfile": "app/Dockerfile" },
      "domains": [{ "host": "built.fleet.test", "port": 80, "https": false }]
    },
    "site": {
      "server": "node2",
      "kind": "static",
      "build": { "builder": "none", "context": "site" },
      "domains": [{ "host": "site.fleet.test", "https": false }]
    }
  }
}
JSON
p up "$WORK/st" --project fleet --env production > "$WORK/up.log" 2>&1 || { cat "$WORK/up.log"; exit 1; }
check "an app on main answers" within 20 says here nginx
check "an app built on main and run on node2 answers through main" within 20 says built built-ok
check "a static site on node2 answers through main" within 20 says site site-ok
check "node2 reaches a database on main by name" within 20 from node2 built "nc -z -w 3 db 5432"
check "main reaches an app on node2 by name" within 20 from main here "wget -T 3 -qO- http://built/ | grep -q built-ok"
check "node2 reaches an app on main by name, on port 80" within 10 from node2 built "wget -T 3 -qO- http://here/ | grep -q nginx"

PROJECT="$(p --json api GET /projects | jq -r '.[] | select(.name=="fleet") | .id')"
BUILT="$(p --json api GET /services | jq -r '.[] | select(.name=="built") | .id')"
p api POST /projects --body '{"name":"scratch"}' >/dev/null
p api POST /services --body '{"project":"scratch","name":"away","spec":{"kind":"app","image":"nginx:alpine","server":"node2"}}' >/dev/null
p deploy scratch.production.away >/dev/null
AWAY="$(p --json api GET /services | jq -r '.[] | select(.name=="away") | .id')"
runs_away() { fleet exec node2 docker ps -q --filter "label=dev.passify.service=$AWAY" | grep -q .; }
no_away() { [ -z "$(fleet exec node2 docker ps -aq --filter "label=dev.passify.service=$AWAY")" ]; }
check "a service created through the API runs on node2" within 60 runs_away

# pages: what the panel loads must not wait for a server that doesn't answer.
pages() {
  local path
  for path in /servers /projects /services "/projects/$PROJECT" "/services/$BUILT"; do
    check "$1: $(sed "s/$PROJECT/<project>/; s/$BUILT/<service there>/" <<<"$path") answers within 2 s" quick 2 "$path"
  done
  check "$1: stats of a service there answer within 10 s" quick 10 "/services/$BUILT/stats"
  check "$1: logs of a service there answer within 10 s" quick 10 "/services/$BUILT/logs?tail=5"
  check "$1: the app on main still answers" says here nginx
}

step "Cutting WireGuard; node2 keeps reporting"
fleet cut mesh
pages "cut link"
status() { p --json api GET /servers | jq -e --arg s "$1" '.[] | select(.name=="node2") | .status == $s and (($s == "online") or (.problem // "") != "")'; }
check "cut link: node2 shows as unreachable, with the reason" within 60 status unreachable
pages "known to be unreachable"
check "cut link: deleting a service there needs force" bash -c "! '$CLI' api DELETE '/services/$AWAY' >/dev/null 2>&1"
force_delete() { timeout 20 "$CLI" api DELETE "/services/$AWAY?force=1" >/dev/null; }
check "cut link: deleting it with force works" force_delete
deploys() { timeout 60 "$CLI" deploy fleet.production.here >/dev/null; }
check "cut link: a service on main deploys" deploys
fleet heal
fleet mesh-up 90
check "node2 shows as online again" within 30 status online
check "the app on node2 answers again after the cut" within 20 says built built-ok
check "what the deleted service left on node2 is removed" within 60 no_away

step "Freezing node2"
fleet freeze node2
pages "frozen server"
fleet thaw node2
fleet mesh-up 90
check "the app on node2 answers again after the freeze" within 20 says built built-ok

# watch HOST FILE: ask for a page until the file "stop" appears, and record
# each answer that isn't the page.
watch() {
  while [ ! -e "$WORK/stop" ]; do
    curl -s -o /dev/null --max-time 5 -w '%{http_code}\n' -H "Host: $1.fleet.test" "http://$MAIN_IP/" | grep -v '^200$' >> "$2" || true
    sleep 0.05
  done
}

step "Killing passifyd on main"
rm -f "$WORK/stop"; : > "$WORK/here"; : > "$WORK/built"
watch here "$WORK/here" & W1=$!
watch built "$WORK/built" & W2=$!
fleet kill main
sleep 1
within 60 p status || true
fleet mesh-up 60
within 30 says built built-ok || true
touch "$WORK/stop"; wait $W1 $W2
check "no failed request to the app on main ($(sort "$WORK/here" | uniq -c | xargs))" test ! -s "$WORK/here"
# The mesh runs in passifyd here (no kernel WireGuard), so requests to node2
# may break off while it restarts. A 404 would mean the route was dropped.
check "main never says the app on node2 doesn't exist" bash -c "! grep -q '^404$' '$WORK/built'"
check "the app on node2 answers again" says built built-ok

step "Killing passifyd on node2"
fleet kill node2
check "the app on main still answers" says here nginx
fleet mesh-up 90
check "the app on node2 answers again" within 30 says built built-ok
check "nothing runs twice on node2" test "$(fleet exec node2 docker ps -q --filter label=dev.passify.name=built | wc -l)" = 1
