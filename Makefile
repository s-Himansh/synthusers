BIN := bin
GO := go
COMPOSE := docker compose -f deploy/docker-compose.yml

# Pinned so CI and local runs agree.
STATICCHECK := honnef.co/go/tools/cmd/staticcheck@v0.8.2
ACTIONLINT := github.com/rhysd/actionlint/cmd/actionlint@v1.7.12
GOVULNCHECK := golang.org/x/vuln/cmd/govulncheck@v1.11.0

.PHONY: build test vet lint vuln smoke run run-demo up down tidy

build:
	mkdir -p $(BIN)
	$(GO) build -o $(BIN)/synthusersd ./cmd/synthusersd
	$(GO) build -o $(BIN)/brokensite ./cmd/brokensite

vet:
	$(GO) vet ./...

test:
	$(GO) test ./... -timeout 10m

lint:
	@out=$$(git ls-files '*.go' | xargs gofmt -l); test -z "$$out" || { echo "run gofmt -w on:"; echo "$$out"; exit 1; }
	$(GO) mod tidy -diff
	$(GO) vet ./...
	$(GO) run $(STATICCHECK) ./...
	$(GO) run $(ACTIONLINT)

vuln:
	$(GO) run $(GOVULNCHECK) ./...

# Build the images and check the demo login journey passes in Chrome.
smoke:
	./deploy/smoke.sh

tidy:
	$(GO) mod tidy

# Your own sites: copy configs/example.yaml to configs/local.yaml (git-ignored).
run: build
	./$(BIN)/synthusersd -config configs/local.yaml

# Demo: broken site on :6060/:6161, daemon on :8080 (in-memory store).
run-demo: build
	./$(BIN)/brokensite -http :6060 -https :6161 &
	sleep 1
	./$(BIN)/synthusersd -config configs/example.yaml

# Full stack: daemon + Postgres + headless Chrome + demo site.
up:
	$(COMPOSE) up -d --build

down:
	$(COMPOSE) down
