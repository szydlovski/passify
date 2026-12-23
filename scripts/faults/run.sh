#!/usr/bin/env bash
# Fault tests for Passify: kill -9 at every step of what it does, and other
# trouble (Docker gone, a full disk, the proxy removed), each followed by the
# same checks: it starts, the version that worked still serves, no data is
# lost, nothing piles up, and the next deploy works.
#
#   run.sh <passifyd> [case…]     all cases, or the named ones
#   run.sh --help                 lists them
#
# Every case gets a fresh server (see ../e2e-fleet/fleet.sh); --jobs cases
# run side by side. Needs Docker, leave to run privileged containers, root
# (it kills passifyd from outside), Go, curl and jq. Build passifyd with
# CGO_ENABLED=0.
set -euo pipefail
HERE="$(cd "$(dirname "$0")" && pwd)"
TOOL="$(mktemp -d)"
trap 'rm -rf "$TOOL"' EXIT
(cd "$HERE" && go build -o "$TOOL/faults" .)
"$TOOL/faults" --fleet "$HERE/../e2e-fleet/fleet.sh" "$@"
