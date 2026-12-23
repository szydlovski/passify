#!/usr/bin/env bash
# Two real Passify servers on this machine, each in a container with a
# Docker of its own (docker:29-dind): "main" runs passifyd, "node2" runs
# passifyd agent, and the WireGuard mesh joins them. The link between them
# can be cut and healed, and either side killed, stopped or frozen.
#
#   fleet.sh up <passifyd> [image…]   start both and wait for the mesh;
#                                     the images are copied into both Dockers
#   eval "$(fleet.sh env)"            PASSIFY_SERVER and PASSIFY_TOKEN for the
#                                     passify CLI, MAIN_IP and NODE_IP, and
#                                     MAIN and NODE (the container names)
#
#   fleet.sh cut mesh    drop WireGuard only: node2 keeps reporting, so it
#                        still looks online, but its Docker can't be reached
#   fleet.sh cut report  drop only the agent's reports; the mesh stays up
#   fleet.sh cut all     drop everything between the two
#   fleet.sh heal        undo any cut
#   fleet.sh mesh-up [seconds]  wait for a fresh WireGuard handshake
#
#   fleet.sh kill <main|node2>        kill -9 passifyd; it starts again at once
#   fleet.sh stop|start <main|node2>  stop passifyd and keep it stopped / start it
#   fleet.sh freeze|thaw <main|node2> pause the whole server, Docker included
#   fleet.sh swap <main|node2> <passifyd>  replace the binary and restart it
#   fleet.sh load <image…>            copy more images from this Docker
#   fleet.sh exec <main|node2> cmd…   run a command there
#   fleet.sh logs <main|node2>        passifyd's log
#   fleet.sh down
#
#   FLEET       name prefix (default passify-fleet); several can run at once
#   FLEET_NODES 1 starts main only (default 2)
#   FLEET_DISK  give each server a disk of its own of this many MiB, which
#               Docker's data and /data share, so that it can be filled
#               (needs root)
#
# Passify's data is /data on main. passifyd runs under a small loop that
# stands in for systemd: it restarts it, and puts passifyd.prev back when a
# new version fails to start, like passify-rollback.service. INVOCATION_ID
# tells passifyd that something restarts it, so it can update itself.
# Needs Docker, leave to run privileged containers, curl and jq.
set -euo pipefail

FLEET="${FLEET:-passify-fleet}"
MAIN="$FLEET-main"
NODE="$FLEET-node2"
IMAGE="${FLEET_IMAGE:-docker:29-dind}"
# What Passify itself starts: its proxy, and the registry that hands images
# to other servers. The Dockers inside may have no way to download.
BASE_IMAGES=(caddy:2 registry:3)

die() { echo "fleet: $*" >&2; exit 1; }
usage() { sed -n '2,/^set -euo/p' "$0" | sed '$d; s/^# \{0,1\}//'; }
box() {
  case "${1:-}" in
    main) echo "$MAIN" ;;
    node2) echo "$NODE" ;;
    *) die "which server? main or node2, not '${1:-}'" ;;
  esac
}
ip_of() { docker inspect -f "{{(index .NetworkSettings.Networks \"$FLEET\").IPAddress}}" "$1"; }
# wait_for SECONDS WHAT CMD…
wait_for() {
  local until=$((SECONDS + $1)) what="$2"; shift 2
  until "$@" >/dev/null 2>&1; do
    [ $SECONDS -lt $until ] || die "timed out waiting for $what"
    sleep 0.5
  done
}
exists() { docker inspect "$1" >/dev/null 2>&1; }

api() { # api METHOD PATH [BODY]
  curl -fsS --noproxy '*' --max-time 30 -X "$1" -H "Authorization: Bearer $(token)" \
    ${3:+-H 'Content-Type: application/json' -d "$3"} "http://$(ip_of "$MAIN"):7171/api/v1$2"
}
token() { docker exec "$MAIN" cat /data/api-token; }

load() {
  local img
  for img in "$@"; do
    docker image inspect "$img" >/dev/null 2>&1 || docker pull -q "$img" >/dev/null
  done
  local b pids=()
  for b in "$MAIN" "$NODE"; do
    exists "$b" || continue
    docker save "$@" | docker exec -i "$b" docker load -q >/dev/null &
    pids+=($!)
  done
  local p; for p in "${pids[@]}"; do wait "$p" || die "couldn't copy the images"; done
}

# supervise BOX: start the loop that runs /opt/passify/cmd.
supervise() {
  docker exec -i "$1" sh -c 'cat > /opt/passify/supervise && chmod +x /opt/passify/supervise' <<'SUP'
#!/bin/sh
cd /opt/passify
fails=0
while :; do
  while [ -e stopped ]; do sleep 0.2; done
  began=$(date +%s)
  sh ./cmd >> log 2>&1 &
  echo $! > pid
  wait $!
  echo "supervise: passifyd exited with $?" >> log
  if [ $(($(date +%s) - began)) -lt 10 ]; then fails=$((fails + 1)); else fails=0; fi
  if [ $fails -ge 5 ] && [ -f passifyd.pending ] && [ -f passifyd.prev ]; then
    mv -f passifyd passifyd.failed; mv -f passifyd.prev passifyd; rm -f passifyd.pending; fails=0
    echo "supervise: put the previous version back" >> log
  fi
  sleep 0.5
done
SUP
  docker exec -d "$1" /opt/passify/supervise
}

# disk_for BOX: a file system of FLEET_DISK MiB, as the volume BOX-disk.
disk_for() {
  local img dev; img="$(mktemp)"
  truncate -s "${FLEET_DISK}M" "$img"
  mkfs.ext4 -q -m 0 "$img"
  dev="$(losetup -f --show "$img")"
  rm "$img" # the loop device keeps it until down
  docker volume create -o type=ext4 -o device="$dev" "$1-disk" >/dev/null
}

up() {
  local bin="${1:-}"; [ -n "$bin" ] || die "usage: fleet.sh up <passifyd> [image…]"
  shift
  [ -x "$bin" ] || die "$bin isn't an executable file (build it with CGO_ENABLED=0)"
  exists "$MAIN" && die "$FLEET is already up (fleet.sh down first)"
  trap 'code=$?; [ $code -eq 0 ] || { echo "fleet: kept for a look; fleet.sh down removes it" >&2; }; exit $code' EXIT
  docker network create "$FLEET" >/dev/null
  local b boxes=("$MAIN")
  [ "${FLEET_NODES:-2}" = 1 ] || boxes+=("$NODE")
  local disk=()
  for b in "${boxes[@]}"; do
    if [ -n "${FLEET_DISK:-}" ]; then disk_for "$b"; disk=(-v "$b-disk:/var/lib/docker"); fi
    docker run -d --privileged --name "$b" --hostname "${b#"$FLEET"-}" --network "$FLEET" "${disk[@]}" \
      -e DOCKER_TLS_CERTDIR= "$IMAGE" dockerd --host=unix:///var/run/docker.sock >/dev/null
    docker exec "$b" mkdir -p /opt/passify /data
    if [ -n "${FLEET_DISK:-}" ]; then
      losetup -d "$(docker volume inspect -f '{{.Options.device}}' "$b-disk")" # goes with the last mount
      docker exec "$b" sh -c 'mkdir -p /var/lib/docker/passify && mount --bind /var/lib/docker/passify /data'
    fi
    docker cp -q "$bin" "$b:/opt/passify/passifyd"
  done
  for b in "${boxes[@]}"; do wait_for 60 "Docker on $b" docker exec "$b" docker info; done
  load "${BASE_IMAGES[@]}" "$@"

  docker exec -i "$MAIN" sh -c 'cat > /opt/passify/cmd' <<'CMD'
export PASSIFY_DATA=/data PASSIFY_LISTEN=0.0.0.0:7171 INVOCATION_ID=fleet
exec /opt/passify/passifyd
CMD
  supervise "$MAIN"
  wait_for 60 "Passify on main" api GET /system
  [ "${FLEET_NODES:-2}" = 1 ] && return
  local tok; tok="$(api POST /servers '{"name":"node2"}' | jq -r .token)"
  docker exec -i "$NODE" sh -c 'cat > /opt/passify/cmd' <<CMD
export INVOCATION_ID=fleet
exec /opt/passify/passifyd agent -server http://$(ip_of "$MAIN"):7171 -token $tok
CMD
  supervise "$NODE"
  mesh_up 120
}

handshake() { # seconds since the last one; fails when node2 isn't online
  api GET /servers | jq -e '.[] | select(.name=="node2" and .status=="online") | .mesh.handshake | select(. != null and . >= 0)'
}
fresh() { local h; h="$(handshake)" && [ "$h" -le "${1:-150}" ]; }
# After a cut the last handshake is old but still counted; only one made
# since this call started proves the link is back.
mesh_up() {
  local began=$SECONDS limit="${1:-120}" h
  while [ $((SECONDS - began)) -lt "$limit" ]; do
    h="$(handshake 2>/dev/null || echo none)"
    if [ "$h" != none ] && { [ "$h" -le $((SECONDS - began + 1)) ] || reach; }; then return 0; fi
    sleep 1
  done
  api GET /servers | jq -c '.[] | {name,status,mesh}' >&2 || true
  die "no WireGuard link after ${limit}s"
}
# reach: main gets an answer over the mesh from node2's mesh address.
reach() {
  local addr; addr="$(api GET /servers | jq -r '.[] | select(.name=="node2") | .mesh.address')"
  docker exec "$MAIN" ping -c1 -W2 "$addr" >/dev/null 2>&1
}

rules() { # rules OP: the cut's rules live in node2, in a chain of their own
  docker exec "$NODE" sh -c "$1"
}
heal() {
  rules 'iptables -D INPUT -j FLEETCUT; iptables -D OUTPUT -j FLEETCUT; iptables -F FLEETCUT; iptables -X FLEETCUT' >/dev/null 2>&1 || true
}
cut_link() {
  local match main_ip; main_ip="$(ip_of "$MAIN")"
  case "${1:-}" in
    mesh) match="-p udp" ;;
    report) match="-p tcp" ;;
    all) match="" ;;
    *) die "cut what? mesh, report or all" ;;
  esac
  heal
  # Only packets that really cross the wire to main: mesh traffic has mesh
  # addresses, so "report" leaves it alone.
  rules "iptables -N FLEETCUT && iptables -A FLEETCUT $match -s $main_ip -j DROP && iptables -A FLEETCUT $match -d $main_ip -j DROP && iptables -I INPUT -j FLEETCUT && iptables -I OUTPUT -j FLEETCUT"
}

pid_kill() { # pid_kill BOX SIGNAL (cmd execs passifyd, so the pid is its own)
  docker exec "$1" sh -c "kill -$2 \$(cat /opt/passify/pid)" 2>/dev/null || true
}
gone() { ! docker exec "$1" sh -c 'kill -0 $(cat /opt/passify/pid)' 2>/dev/null; }
stop_() { docker exec "$1" touch /opt/passify/stopped; pid_kill "$1" TERM; wait_for 60 "passifyd to stop" gone "$1"; }
start_() {
  docker exec "$1" rm -f /opt/passify/stopped
  if [ "$1" = "$MAIN" ]; then wait_for 60 "Passify on main" api GET /system; fi
}

down() {
  docker rm -f -v "$MAIN" "$NODE" >/dev/null 2>&1 || true
  docker volume rm "$MAIN-disk" "$NODE-disk" >/dev/null 2>&1 || true
  docker network rm "$FLEET" >/dev/null 2>&1 || true
}

cmd="${1:-help}"; [ $# -gt 0 ] && shift
case "$cmd" in
  up) up "$@" ;;
  down) down ;;
  env)
    main_ip="$(ip_of "$MAIN")"; node_ip=""
    exists "$NODE" && node_ip="$(ip_of "$NODE")"
    cat <<ENV
export PASSIFY_SERVER=http://$main_ip:7171 PASSIFY_TOKEN=$(token)
export MAIN=$MAIN NODE=$NODE MAIN_IP=$main_ip NODE_IP=$node_ip
export NO_PROXY="$main_ip,$node_ip,\${NO_PROXY:-}" no_proxy="$main_ip,$node_ip,\${no_proxy:-}"
ENV
    ;;
  cut) cut_link "$@" ;;
  heal) heal ;;
  mesh-up) mesh_up "$@" ;;
  kill) pid_kill "$(box "${1:-}")" KILL ;;
  stop) stop_ "$(box "${1:-}")" ;;
  start) start_ "$(box "${1:-}")" ;;
  freeze) docker pause "$(box "${1:-}")" >/dev/null ;;
  thaw) docker unpause "$(box "${1:-}")" >/dev/null ;;
  swap)
    b="$(box "${1:-}")"; [ -x "${2:-}" ] || die "usage: fleet.sh swap <main|node2> <passifyd>"
    stop_ "$b"
    docker cp -q "$2" "$b:/opt/passify/passifyd"
    start_ "$b"
    ;;
  load) load "$@" ;;
  exec) b="$(box "${1:-}")"; shift; docker exec -i "$b" "$@" ;;
  logs) docker exec "$(box "${1:-}")" cat /opt/passify/log ;;
  help|-h|--help) usage ;;
  *) die "unknown command '$cmd' (fleet.sh help)" ;;
esac
