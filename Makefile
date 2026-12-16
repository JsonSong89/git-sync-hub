APP_VERSION ?= 0.1.1
BUILD_TIME  ?= $(shell date -u +"%Y-%m-%dT%H:%M:%SZ" 2>/dev/null || echo "-")
LDFLAGS     := -s -w -X main.version=$(APP_VERSION) -X main.buildTime=$(BUILD_TIME)
DIST_DIR    := dist

.PHONY: test vet build-all build-server build-agent build-desktop clean

test:
	CGO_ENABLED=0 go test ./...

vet:
	go vet ./...
	go tool mygo vet .

build-server:
	mkdir -p $(DIST_DIR)
	CGO_ENABLED=0 GOOS=linux   GOARCH=amd64 go build -ldflags "$(LDFLAGS)" -o $(DIST_DIR)/git-relay-server-linux-amd64   ./cmd/server
	CGO_ENABLED=0 GOOS=darwin  GOARCH=arm64 go build -ldflags "$(LDFLAGS)" -o $(DIST_DIR)/git-relay-server-darwin-arm64  ./cmd/server
	CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -ldflags "$(LDFLAGS)" -o $(DIST_DIR)/git-relay-server-windows-amd64.exe ./cmd/server

build-agent:
	mkdir -p $(DIST_DIR)
	CGO_ENABLED=0 GOOS=linux   GOARCH=amd64 go build -ldflags "$(LDFLAGS)" -o $(DIST_DIR)/git-sync-agent-linux-amd64   ./cmd/agent
	CGO_ENABLED=0 GOOS=darwin  GOARCH=arm64 go build -ldflags "$(LDFLAGS)" -o $(DIST_DIR)/git-sync-agent-darwin-arm64  ./cmd/agent
	CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -ldflags "$(LDFLAGS)" -o $(DIST_DIR)/git-sync-agent-windows-amd64.exe ./cmd/agent

build-desktop:
	GOFLAGS="-tags=mygo_nowebview" MYGO_LDFLAGS="-X main.buildTime=$(BUILD_TIME)" go tool mygo build -platform windows/amd64

build-all: build-server build-agent

clean:
	rm -rf $(DIST_DIR) build
