#!/usr/bin/env bash
# Makes room on a GitHub-hosted runner for the tests that pull many images:
# removes toolkits Passify doesn't use. Only for such a runner, which is
# thrown away after the job.
set -euo pipefail
[ "${RUNNER_ENVIRONMENT:-}" = github-hosted ] || { echo "Not a GitHub-hosted runner: nothing removed."; exit 0; }
sudo rm -rf /usr/local/lib/android /usr/share/dotnet /opt/ghc /usr/local/.ghcup /opt/hostedtoolcache/CodeQL
df -h /
