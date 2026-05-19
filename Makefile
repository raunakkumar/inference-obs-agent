BINARY   := inference-obs-agent
VERSION  := $(shell git describe --tags --always --dirty 2>/dev/null || echo "dev")
LDFLAGS  := -ldflags "-X main.version=$(VERSION) -s -w"
GOFLAGS  := CGO_ENABLED=1

.PHONY: all build test lint clean install uninstall

all: build

## build: compile a statically linked binary for the current platform
build:
	$(GOFLAGS) go build $(LDFLAGS) -o bin/$(BINARY) .

## build-linux-amd64: cross-compile for Ubuntu x86-64 (e.g. from macOS)
build-linux-amd64:
	GOOS=linux GOARCH=amd64 $(GOFLAGS) go build $(LDFLAGS) -o bin/$(BINARY)-linux-amd64 .

## test: run all unit tests
test:
	go test -v -race ./...

## lint: run staticcheck
lint:
	staticcheck ./...

## install: copy binary to /usr/local/bin and install the systemd unit
install: build-linux-amd64
	install -Dm755 bin/$(BINARY)-linux-amd64 /usr/local/bin/$(BINARY)
	install -Dm644 deploy/inference-obs-agent.service /etc/systemd/system/$(BINARY).service
	systemctl daemon-reload
	@echo "Run: systemctl enable --now $(BINARY)"

## uninstall: remove binary and systemd unit
uninstall:
	systemctl disable --now $(BINARY) || true
	rm -f /usr/local/bin/$(BINARY)
	rm -f /etc/systemd/system/$(BINARY).service
	systemctl daemon-reload

## docker-build: build the container image
docker-build:
	docker build -t $(BINARY):$(VERSION) .

clean:
	rm -rf bin/
