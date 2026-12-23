#!/usr/bin/env bash
# Load tests for Passify, each on a fresh server of its own (see
# ../e2e-fleet/fleet.sh): fills it, runs one scenario, prints a table and
# writes the numbers as JSON.
#
#   run.sh <passifyd> <scenario>               one build
#   run.sh --against <old> <passifyd> <scenario>
#                                              both in turns on the same data,
#                                              and what got slower
#
# Other flags go before the build: --rounds 3, --services 100, --cpus 1 (a
# small server), --out result.json, --keep. `run.sh --help` lists them and
# the scenarios.
#
# Needs Docker, leave to run privileged containers, Go, curl and jq. Build
# passifyd with CGO_ENABLED=0. Run nothing else meanwhile: a machine shared
# with other work gives numbers that mean little, which is why a comparison
# takes turns and only counts differences bigger than the spread.
set -euo pipefail
HERE="$(cd "$(dirname "$0")" && pwd)"
TOOL="$(mktemp -d)"
trap 'rm -rf "$TOOL"' EXIT
(cd "$HERE" && go build -o "$TOOL/stress" .)
"$TOOL/stress" --fleet "$HERE/../e2e-fleet/fleet.sh" "$@"
