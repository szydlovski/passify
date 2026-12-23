#!/usr/bin/env bash
# Fault tests for Passify: kill -9 at every step of what it does, and other
# trouble (Docker hanging, a power cut, a full disk at many moments, the proxy
# removed, the second server lost), each followed by checks: it starts, the
# version that worked still serves, no data is lost, and the next try works.
# The kills also check that nothing piles up. A site that stays down fails the case, and so do
# faults that mostly come too late to interrupt anything.
#
#   run.sh <passifyd> [case…]     all cases, or the named ones
#   run.sh --help                 lists them
#
# Every case gets a fresh server (see ../e2e-fleet/fleet.sh); --jobs cases
# run side by side. Needs Docker, leave to run privileged containers, root
# (it kills passifyd from outside, and makes small disks), Go, curl and jq.
# Build passifyd with CGO_ENABLED=0.
set -euo pipefail
HERE="$(cd "$(dirname "$0")" && pwd)"
TOOL="$(mktemp -d)"
trap 'rm -rf "$TOOL"' EXIT
(cd "$HERE" && go build -o "$TOOL/faults" . && go build -o "$TOOL/passify" ../../cmd/passify)
"$TOOL/faults" --cli "$TOOL/passify" --fleet "$HERE/../e2e-fleet/fleet.sh" "$@"
