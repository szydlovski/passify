# Everyday commands. CI (.github/workflows/ci.yml) runs the same checks.
GO    ?= go
TOOLS := $(shell $(GO) env GOPATH)/bin

.PHONY: all build panel test race e2e cover fmt lint vuln tools acme try

all: lint test build

build:
	$(GO) build -o passifyd ./cmd/passifyd
	$(GO) build -o passify ./cmd/passify

# A server build to try on a real server before releasing it:
#   make try && passify --server <url> update --file dist/passifyd-linux-amd64
# Then release, and `passify update <version>` puts the released build back.
TRY_VERSION ?= $(shell git describe --tags --abbrev=0 | sed 's/^v//')-try.$(shell git rev-parse --short HEAD)
try: panel
	CGO_ENABLED=0 GOOS=linux GOARCH=$(or $(ARCH),amd64) $(GO) build -trimpath -tags embedpanel \
		-ldflags "-s -w -X main.version=$(TRY_VERSION) -X passify/internal/mcp.Version=$(TRY_VERSION)" \
		-o dist/passifyd-linux-$(or $(ARCH),amd64) ./cmd/passifyd

# The panel, embedded with -tags embedpanel (see release.yml).
panel:
	cd web && pnpm install --frozen-lockfile && pnpm run build

test:
	$(GO) test ./...
	cd web && pnpm install --frozen-lockfile && pnpm test

race:
	$(GO) test -race ./...

# Against a real Docker: restore drills, the proxy's private admin socket,
# edge-network isolation, and the CLI and MCP (TestClients, which CI leaves to
# releases because they take minutes).
# On a machine that runs Passify, or to run every one of them:
# scripts/e2e-docker/run.sh
e2e:
	PASSIFY_E2E_DOCKER=1 $(GO) test -timeout 40m -p 1 -count=1 -run '^(TestDrill|TestE2E|TestClients)' -v ./internal/engine/ ./internal/e2e/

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

# Two real servers in containers on this machine: a cut link, killed daemons,
# the update from the last release (OLD, downloaded with gh), and moves with
# data. About 12 minutes.
OLD ?= 1.6.4
.PHONY: e2e-fleet
e2e-fleet: panel
	mkdir -p dist
	CGO_ENABLED=0 $(GO) build -tags embedpanel -ldflags "-X main.version=99.0.0" -o dist/passifyd-fleet ./cmd/passifyd
	CGO_ENABLED=0 $(GO) build -o dist/passify-fleet ./cmd/passify
	scripts/e2e-fleet/run.sh dist/passifyd-fleet dist/passify-fleet
	scripts/e2e-fleet/update.py dist/passifyd-fleet dist/passify-fleet --from $(OLD)
	scripts/e2e-fleet/move.sh dist/passifyd-fleet dist/passify-fleet

# The panel in a real browser against a real Passify (web/e2e).
.PHONY: e2e-panel
e2e-panel: panel
	mkdir -p dist
	CGO_ENABLED=0 $(GO) build -tags embedpanel -ldflags "-X main.version=99.0.0" -o dist/passifyd-fleet ./cmd/passifyd
	web/e2e/run.sh dist/passifyd-fleet
