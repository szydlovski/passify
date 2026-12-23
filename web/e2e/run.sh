#!/usr/bin/env bash
# The panel in a real browser against a real Passify, both on this machine.
#   web/e2e/run.sh <passifyd> [playwright arguments…]
# passifyd must be built with the panel in it (make e2e-panel does it all).
# Passify runs in a container with a Docker of its own (scripts/e2e-fleet), so
# this can run next to another Passify. KEEP=1 leaves it up afterwards; with
# one left up, REUSE=1 runs against it: the first-run test needs a fresh one,
# so pick others, e.g. REUSE=1 web/e2e/run.sh <passifyd> --no-deps backups
set -euo pipefail
cd "$(dirname "$0")/.."
[ $# -gt 0 ] || { sed -n '2,/^set -euo/p' "$0" | sed '$d; s/^# \{0,1\}//'; exit 1; }
bin="$(cd "$OLDPWD" && realpath "$1")"; shift
export FLEET="${FLEET:-passify-panel}" FLEET_NODES=1
fleet=../scripts/e2e-fleet/fleet.sh
if [ -z "${REUSE:-}" ]; then
  "$fleet" down
  [ -n "${KEEP:-}" ] || trap '"$fleet" down' EXIT
  "$fleet" up "$bin" nginx:alpine alpine:3 postgres:17-alpine postgres:18-alpine dxflrs/garage:v2.6.0
fi
eval "$("$fleet" env)"
pnpm exec playwright test --trace off "$@"
