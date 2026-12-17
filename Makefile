# Everyday commands. CI (.github/workflows/ci.yml) runs the same checks.
GO    ?= go
TOOLS := $(shell $(GO) env GOPATH)/bin

.PHONY: all build panel test race e2e cover fmt lint vuln tools acme

all: lint test build

build:
	$(GO) build -o passifyd ./cmd/passifyd
	$(GO) build -o passify ./cmd/passify

# The panel, embedded with -tags embedpanel (see release.yml).
panel:
	cd web && pnpm install --frozen-lockfile && pnpm run build

test:
	$(GO) test ./...

race:
	$(GO) test -race ./...

# Against a real Docker: restore drills, the proxy's private admin socket,
# edge-network isolation.
# On a machine that runs Passify, or to run every one of them:
# scripts/e2e-docker/run.sh
e2e:
	PASSIFY_E2E_DOCKER=1 $(GO) test -p 1 -count=1 -run '^(TestDrill|TestE2E)' -v ./internal/engine/ ./internal/e2e/

cover:
	$(GO) test -coverprofile=cover.out ./...
	$(GO) tool cover -func=cover.out | tail -1

fmt:
	gofmt -w cmd internal scripts

lint:
	@test -z "$$(gofmt -l cmd internal scripts)" || (gofmt -l cmd internal scripts; echo "run make fmt"; exit 1)
	$(GO) vet ./...
	$(TOOLS)/staticcheck ./...

vuln:
	$(TOOLS)/govulncheck ./...

tools:
	$(GO) install honnef.co/go/tools/cmd/staticcheck@latest
	$(GO) install golang.org/x/vuln/cmd/govulncheck@latest

# The wildcard certificate flow against Pebble, Let's Encrypt's test server.
acme:
	rm -rf /tmp/pebble && git clone -q --depth 1 https://github.com/letsencrypt/pebble /tmp/pebble
	cd /tmp/pebble && $(GO) build -o pebble ./cmd/pebble
	PEBBLE=/tmp/pebble/pebble PEBBLE_DIR=/tmp/pebble $(GO) test -count=1 -run TestObtainWithPebble -v ./internal/wildcard/
