.PHONY: all build build-web build-go build-darwin-arm64 build-linux-amd64 build-linux-arm64 build-windows-amd64 build-all test test-go test-web dev clean

BIN_DIR := bin
BINARY := $(BIN_DIR)/signal-relay
WEBDIST_EMBED := internal/api/webdist

all: build

build-web:
	cd web && ./node_modules/.bin/vite build
	rm -rf $(WEBDIST_EMBED)/*
	touch $(WEBDIST_EMBED)/.gitkeep
	cp -R web/dist/. $(WEBDIST_EMBED)/

build-go:
	mkdir -p $(BIN_DIR)
	CGO_ENABLED=0 go build -trimpath -o $(BINARY) ./cmd/signal-relay

build: build-web build-go

build-darwin-arm64: build-web
	mkdir -p $(BIN_DIR)
	CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 go build -trimpath -o $(BIN_DIR)/signal-relay-darwin-arm64 ./cmd/signal-relay

build-linux-amd64: build-web
	mkdir -p $(BIN_DIR)
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -o $(BIN_DIR)/signal-relay-linux-amd64 ./cmd/signal-relay

build-linux-arm64: build-web
	mkdir -p $(BIN_DIR)
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -o $(BIN_DIR)/signal-relay-linux-arm64 ./cmd/signal-relay

build-windows-amd64: build-web
	mkdir -p $(BIN_DIR)
	CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -trimpath -o $(BIN_DIR)/signal-relay-windows-amd64.exe ./cmd/signal-relay

build-all: build-web
	mkdir -p $(BIN_DIR)
	CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 go build -trimpath -o $(BIN_DIR)/signal-relay-darwin-arm64 ./cmd/signal-relay
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -o $(BIN_DIR)/signal-relay-linux-amd64 ./cmd/signal-relay
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -o $(BIN_DIR)/signal-relay-linux-arm64 ./cmd/signal-relay
	CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -trimpath -o $(BIN_DIR)/signal-relay-windows-amd64.exe ./cmd/signal-relay

test-go:
	go test -race ./...

test-web:
	cd web && ./node_modules/.bin/tsc --noEmit && ./node_modules/.bin/vitest run

test: test-go test-web

dev:
	@echo "Start backend in one terminal: go run ./cmd/signal-relay serve --dev-insecure-cookie --debug"
	@echo "Start Vite dev server in another: cd web && npm run dev"

clean:
	rm -rf $(BIN_DIR) web/dist $(WEBDIST_EMBED)/*
	touch $(WEBDIST_EMBED)/.gitkeep
