#!/usr/bin/env bash
# Moves services with their data between two servers on this machine (see
# fleet.sh, which does the servers): an app, a Postgres and a compose stack
# there and back, a start that fails on the new server, and passifyd killed
# in the middle. Every check runs even when an earlier one failed.
#
# Usage: scripts/e2e-fleet/move.sh <passifyd> <passify CLI>
#
#   KEEP=1     leave the servers running afterwards (fleet.sh env, fleet.sh down)
#   FLEET      name prefix (default passify-move-<pid>)
#
# Build both with CGO_ENABLED=0. About three minutes.
set -euo pipefail

[ $# -eq 2 ] || { sed -n '2,/^set -euo/p' "$0" | sed '$d; s/^# \{0,1\}//'; exit 2; }
BIN="$(realpath "$1")"
CLI="$(realpath "$2")"
HERE="$(cd "$(dirname "$0")" && pwd)"
export FLEET="${FLEET:-passify-move-$$}"
WORK="$(mktemp -d)"
export PASSIFY_CONFIG="$WORK/cli.json"
START=$SECONDS
FAILED=()

fleet() { "$HERE/fleet.sh" "$@"; }
p() { "$CLI" "$@"; }
step() { printf '\n\033[1m▸ %s\033[0m  (%ds)\n' "$*" "$((SECONDS - START))"; }
check() {
  local what="$1"; shift
  if "$@"; then echo "  ✓ $what"; else echo "  ✗ $what"; FAILED+=("$what"); fi
}
within() {
  local until=$((SECONDS + $1)); shift
  until "$@" >/dev/null 2>&1; do [ $SECONDS -lt $until ] || return 1; sleep 0.3; done
}
cleanup() {
  local code=$?
  [ ${#FAILED[@]} -eq 0 ] || code=1
  if [ $code -ne 0 ]; then echo; echo "── main's log ──"; fleet logs main 2>/dev/null | tail -40 || true; fi
  if [ "${KEEP:-}" = 1 ]; then echo "Kept: FLEET=$FLEET $HERE/fleet.sh env|down"; else fleet down; fi
  rm -rf "$WORK"
  if [ $code -eq 0 ]; then printf '\n✓ Move test passed in %ds\n' "$((SECONDS - START))"
  else printf '\n✗ Failed after %ds\n' "$((SECONDS - START))"; [ ${#FAILED[@]} -eq 0 ] || printf '  - %s\n' "${FAILED[@]}"; fi
  exit $code
}
trap cleanup EXIT

step "Starting two servers"
fleet up "$BIN" nginx:alpine postgres:17-alpine alpine:3
eval "$(fleet env)"

page() { curl -fsS --max-time 5 -H "Host: $1.fleet.test" "http://$MAIN_IP/" 2>/dev/null; }
says() { page "$1" | grep -q "$2"; }
field() { p --json api GET "/services/acme.production.$1" | jq -r "$2"; }
server() { [ "$(field "$1" '.spec.server // "main"')" = "$2" ]; }
# only SERVICE SERVER: its containers are there and nowhere else.
only() {
  local id other=main; id="$(field "$1" .id)"
  [ "$2" = main ] && other=node2
  fleet exec "$2" docker ps -q --filter "label=dev.passify.service=$id" | grep -q . &&
    [ -z "$(fleet exec "$other" docker ps -aq --filter "label=dev.passify.service=$id")" ]
}
in_ctr() { fleet exec "$1" sh -c "docker exec \$(docker ps -q --filter label=dev.passify.service=$(field "$2" .id) | head -1) sh -c '$3'"; }
sql() { in_ctr "$1" db "psql -tA -h 127.0.0.1 -U \$POSTGRES_USER -d \$POSTGRES_DB -c \"$2\""; }
add() { p api POST /services --body "$1" >/dev/null; p deploy "acme.production.$2" > "$WORK/deploy.log" 2>&1 || { cat "$WORK/deploy.log"; exit 1; }; }
# After a move, the services around it are deployed again.
quiet() { sleep 1; p --json api GET /operations | jq -e 'all(.state != "running")' >/dev/null; }
move() { within 60 quiet; p move "acme.production.$1" "$2" --with-data --yes "${@:3}" > "$WORK/move.log" 2>&1; }
refused() { ! "$@" >/dev/null 2>&1; }

step "Deploying an app, a database, its caller and a stack on main"
p api POST /projects --body '{"name":"acme"}' >/dev/null
# The page is what the volume held at the first start.
WEB='[ -e /d/index.html ] || echo first-$(hostname) > /d/index.html; mkdir -p /d/sub; ln -sf ../index.html /d/sub/link; cp /d/index.html /usr/share/nginx/html/; exec nginx -g \"daemon off;\"'
add '{"project":"acme","name":"web","spec":{"kind":"app","image":"nginx:alpine","volumes":[{"name":"data","target":"/d"}],"command":["sh","-c","'"$WEB"'"],"domains":[{"host":"web.fleet.test","port":80,"https":false}]}}' web
add '{"project":"acme","name":"db","spec":{"kind":"database","database":{"engine":"postgres","version":"17-alpine"}}}' db
add '{"project":"acme","name":"caller","spec":{"kind":"app","image":"postgres:17-alpine","env":{"DB":"${{db.url}}"},"command":["sleep","100000"],"ports":[]}}' caller
add '{"project":"acme","name":"there","spec":{"kind":"app","server":"node2","image":"postgres:17-alpine","env":{"DB":"${{db.url}}"},"command":["sleep","100000"],"ports":[]}}' there
add '{"project":"acme","name":"st","spec":{"kind":"compose","compose":{"inline":"services:\n  front:\n    image: nginx:alpine\n    volumes: [\"www:/usr/share/nginx/html\"]\nvolumes:\n  www: {}\n"},"domains":[{"host":"st.fleet.test","port":80,"target":"front","https":false}]}}' st
in_ctr main st "echo from-the-stack > /usr/share/nginx/html/index.html"
within 60 sql main "create table t as select i, md5(i::text) from generate_series(1,50000) i"
SUM="$(sql main "select md5(string_agg(t::text,chr(44) order by i)) from t" | tail -1)"
PAGE="$(page web)"
check "the app, the database and the stack hold data" test -n "$PAGE" -a ${#SUM} -eq 32

same_db() { [ "$(sql "$1" "select md5(string_agg(t::text,chr(44) order by i)) from t" | tail -1)" = "$SUM" ]; }
calls() { [ "$(in_ctr main caller 'PGCONNECT_TIMEOUT=3 psql -tA "$DB" -c "select count(*) from t"')" = 50000 ]; }
calls_there() { [ "$(in_ctr node2 there 'PGCONNECT_TIMEOUT=3 psql -tA "$DB" -c "select count(*) from t"')" = 50000 ]; }

step "Moving them to node2"
plan() { ! p move acme.production.db node2 --with-data > "$WORK/plan" 2>&1 && grep -q "caller" "$WORK/plan"; }
check "the plan says which service is deployed again, and changes nothing" plan
check "still on main after the plan" server db main
for s in web db st; do
  check "$s moves" move "$s" node2
  check "$s runs on node2 and nowhere else" within 20 only "$s" node2
done
check "the app has its data" within 20 says web "$PAGE"
check "a link inside the volume came along" in_ctr node2 web "test -L /d/sub/link -a -s /d/sub/link"
check "the stack has its data" within 20 says st from-the-stack
check "the database has every row" same_db node2
check "a service on main finds it there" within 60 calls
check "a service that was on node2 already finds it too" within 60 calls_there
kept() { p --json api GET "/services/acme.production.$1/kept" | jq -e 'length > 0 and all(.kind == "move")' >/dev/null; }
check "the old copy is kept" kept db

step "Moving back over the old copy"
check "its data there isn't replaced without being asked to" refused move db main
check "it moves with --replace" move db main --replace
check "the database has every row on main" same_db main
check "a service on main finds it again" within 60 calls
check "a service on node2 finds it again" within 60 calls_there

step "A bind mount doesn't move"
add '{"project":"acme","name":"bind","spec":{"kind":"compose","compose":{"inline":"services:\n  a:\n    image: nginx:alpine\n    volumes: [\"/srv/x:/x\",\"vol:/v\"]\nvolumes:\n  vol: {}\n","host":true}}}' bind
check "a stack with a folder of the server is refused" refused move bind node2
check "and says why" grep -q "/srv/x" "$WORK/move.log"

step "A start that fails on the new server"
# Its first start on a volume works; any other container refuses.
ONCE='n=$(cat /d/n || echo 0); echo $((n+1)) > /d/n; [ $n -gt 0 ] && [ ! -e /mine ] && exit 1; touch /mine; exec nginx -g \"daemon off;\"'
add '{"project":"acme","name":"once","spec":{"kind":"app","image":"nginx:alpine","volumes":[{"name":"data","target":"/d"}],"command":["sh","-c","'"$ONCE"'"],"domains":[{"host":"once.fleet.test","port":80,"https":false}]}}' once
check "the move fails" refused move once node2
check "it runs on main again, and only there" within 30 only once main
check "it answers again" within 30 says once nginx
check "its settings say main" server once main
# The same, with passifyd killed while the service goes back.
within 60 quiet
p move acme.production.once node2 --with-data --yes --replace --no-wait >/dev/null
back() { fleet exec main docker ps -q --filter "label=dev.passify.service=$(field once .id)" | grep -q .; }
within 30 bash -c "! curl -fsS --max-time 1 -H 'Host: once.fleet.test' http://$MAIN_IP/"
within 90 back
fleet kill main
sleep 3
check "killed while it goes back: it answers again" within 120 says once nginx
settled() { [ "$(field once '.activeOperationId // ""')" = "" ] && server once main && only once main; }
check "killed while it goes back: it stays on main, and only there" within 60 settled
check "killed while it goes back: its live data isn't listed as an old copy" bash -c "! '$CLI' --json api GET /services/acme.production.once/kept | jq -e '.[] | select((.server // \"\") == \"\")' >/dev/null"

in_ctr node2 web "head -c 200000000 /dev/urandom > /d/big"

step "Losing the other server during a move"
move web main --replace
check "the app runs on main" within 20 only web main
within 60 quiet
p move acme.production.web node2 --with-data --yes --replace --no-wait >/dev/null
within 20 bash -c "! curl -fsS --max-time 1 -H 'Host: web.fleet.test' http://$MAIN_IP/"
sleep 1
fleet cut all
check "it starts again on main while node2 is away" within 120 says web "$PAGE"
fleet heal
fleet mesh-up 90
check "what the move left on node2 is removed" within 90 only web main
move web node2 --replace

step "Killing passifyd during a move"
BIG="$(in_ctr node2 web "sha256sum /d/big")"
idle() { [ "$(field web '.activeOperationId // ""')" = "" ] && [ "$(field web .status.state)" = running ]; }
to=main
for at in 1.5 4 9; do
  within 60 quiet
  p move acme.production.web $to --with-data --yes --replace --no-wait >/dev/null 2>&1 || true
  sleep "$at"
  fleet kill main
  sleep 3
  check "killed after ${at}s: it runs again" within 120 idle
  check "killed after ${at}s: it has its data" within 30 says web "$PAGE"
  now="$(field web '.spec.server // "main"')"
  check "killed after ${at}s: only one server runs it" within 60 only web "$now"
  check "killed after ${at}s: the big file is whole" test "$(in_ctr "$now" web "sha256sum /d/big")" = "$BIG"
  [ "$now" = main ] && to=node2 || to=main
done

step "Losing the old server for good during a move"
[ "$to" = node2 ] && { move web node2 --replace || true; }
check "the app runs on node2" within 20 only web node2
within 60 quiet
p move acme.production.web main --with-data --yes --replace --no-wait >/dev/null
within 20 bash -c "! curl -fsS --max-time 1 -H 'Host: web.fleet.test' http://$MAIN_IP/"
fleet cut all
gone() { [ "$(field web '.activeOperationId // ""')" = "" ]; }
within 90 gone
NODE="$(p --json api GET /servers | jq -r '.[] | select(.name=="node2") | .id')"
check "a deploy says what it waits for" bash -c "'$CLI' deploy acme.production.web 2>&1 | grep -q 'gone for good'"
p api DELETE "/services/$(field st .id)?force=1" >/dev/null; p api DELETE "/services/$(field there .id)?force=1" >/dev/null
within 30 quiet
check "the server can be removed with force" p api DELETE "/servers/$NODE?force=1"
again() { p move acme.production.web main --yes; p deploy acme.production.web; } >/dev/null 2>&1
check "the service can be deployed on main" within 100 again
check "it runs there" within 20 says web first
