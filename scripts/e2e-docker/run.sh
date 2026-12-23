#!/usr/bin/env bash
# Runs the end-to-end tests against a Docker server of their own, in a
# throwaway container. They need a machine without a Passify: on one that
# runs it they skip, so they never touch its proxy or databases. Here they
# may not skip: a skipped test fails the run.
#
# Usage: scripts/e2e-docker/run.sh [test name regexp]
#
# Needs Docker and leave to run a privileged container. Pulled images and
# Go's caches stay in the volumes passify-e2e-docker and passify-e2e-go;
# everything else is gone afterwards.
set -euo pipefail
cd "$(dirname "$0")/../.."
RUN="${1:-^(TestDrill|TestE2E|TestClients)}"
GO_VERSION="$(awk '$1 == "go" {print $2}' go.mod)"
NAME="passify-e2e-$$"
docker build -q --build-arg GO_VERSION="$GO_VERSION" -t passify-e2e scripts/e2e-docker >/dev/null
trap 'docker rm -f -v "$NAME" >/dev/null 2>&1 || true' EXIT
# One run at a time: the tests' own Docker keeps its data in one volume.
if [ -n "$(docker ps -q --filter volume=passify-e2e-docker)" ]; then
  echo "another end-to-end run is using the passify-e2e-docker volume" >&2
  exit 1
fi
docker run -d --privileged --name "$NAME" --tmpfs /tmp:exec \
  -v passify-e2e-docker:/var/lib/docker -v passify-e2e-go:/root/go \
  -e DOCKER_TLS_CERTDIR= -e GOCACHE=/root/go/build passify-e2e >/dev/null
for _ in $(seq 60); do docker exec "$NAME" docker info >/dev/null 2>&1 && break; sleep 1; done
# What an interrupted run left behind; images stay.
docker exec "$NAME" sh -c 'docker ps -aq | xargs -r docker rm -f -v; docker volume ls -q | xargs -r docker volume rm -f; docker network prune -f' >/dev/null
git ls-files -z --cached --others --exclude-standard -- go.mod go.sum ':(glob)*.go' CHANGELOG.md cmd internal web/*.go scripts examples |
  tar --null -T - -cf - | docker exec -i "$NAME" sh -c 'mkdir -p /src && tar -C /src -xf -'
docker exec -w /src -e PASSIFY_E2E_DOCKER=1 "$NAME" \
  go test -p 1 -count=1 -timeout 40m -run "$RUN" -v ./internal/engine/ ./internal/e2e/ | tee /tmp/"$NAME".log
skipped="$(grep -- '--- SKIP' /tmp/"$NAME".log || true)"
rm -f /tmp/"$NAME".log
if [ -n "$skipped" ]; then
  printf 'These tests did not run:\n%s\n' "$skipped" >&2
  exit 1
fi
