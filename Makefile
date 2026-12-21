BIN_DIR       := bin
BINARY        := $(BIN_DIR)/signal-relay
WEBDIST_EMBED := internal/api/webdist
PKG           := ./cmd/signal-relay
GO_BUILD      := CGO_ENABLED=0 go build -trimpath

PLATFORMS        := darwin-arm64 linux-amd64 linux-arm64 windows-amd64
PLATFORM_TARGETS := $(addprefix build-,$(PLATFORMS))

.PHONY: all build build-web build-go build-all $(PLATFORM_TARGETS) test test-go test-web dev clean

all: build

$(BIN_DIR):
	mkdir -p $@

build-web:
	cd web && ./node_modules/.bin/vite build
	rm -rf $(WEBDIST_EMBED)/*
	touch $(WEBDIST_EMBED)/.gitkeep
	cp -R web/dist/. $(WEBDIST_EMBED)/

build-go: | $(BIN_DIR)
	$(GO_BUILD) -o $(BINARY) $(PKG)

build: build-web build-go

$(PLATFORM_TARGETS): build-%: build-web | $(BIN_DIR)
	$(eval TARGET_OS := $(word 1,$(subst -, ,$*)))
	$(eval TARGET_ARCH := $(word 2,$(subst -, ,$*)))
	$(eval EXT := $(if $(filter windows,$(TARGET_OS)),.exe,))
	GOOS=$(TARGET_OS) GOARCH=$(TARGET_ARCH) $(GO_BUILD) -o $(BINARY)-$(TARGET_OS)-$(TARGET_ARCH)$(EXT) $(PKG)

build-all: $(PLATFORM_TARGETS)

test-go:
	go test -race ./...

test-web:
	cd web && ./node_modules/.bin/tsc --noEmit && ./node_modules/.bin/vitest run

test: test-go test-web

dev:
	@echo "Start backend in one terminal: go run $(PKG) serve --dev-insecure-cookie --debug"
	@echo "Start Vite dev server in another: cd web && npm run dev"

clean:
	rm -rf $(BIN_DIR) web/dist $(WEBDIST_EMBED)/*
	touch $(WEBDIST_EMBED)/.gitkeep
