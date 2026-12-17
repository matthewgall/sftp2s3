.PHONY: all build build-static test clean run version repro

BINARY := sftp2s3
CONFIG := config.yaml

# Version/commit are derived from git so a given tree is stable. The build date
# is pinned to the last commit time (or SOURCE_DATE_EPOCH when set) instead of
# "now", so repeated builds of the same commit are byte-identical.
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
COMMIT ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo unknown)
BUILD_DATE ?= $(shell \
	if [ -n "$$SOURCE_DATE_EPOCH" ]; then \
		date -u -d "@$$SOURCE_DATE_EPOCH" +%Y-%m-%dT%H:%M:%SZ 2>/dev/null || echo unknown; \
	else \
		TZ=UTC git log -1 --date=format-local:%Y-%m-%dT%H:%M:%SZ --format=%cd 2>/dev/null || echo unknown; \
	fi)

# -trimpath removes filesystem paths; -buildvcs=false avoids the
# vcs.modified flag that otherwise flips a byte between clean/dirty trees.
GOFLAGS := -trimpath -buildvcs=false
LDFLAGS := -s -w -X main.Version=$(VERSION) -X main.Commit=$(COMMIT) -X main.BuildDate=$(BUILD_DATE)

all: build

build:
	go build $(GOFLAGS) -ldflags="$(LDFLAGS)" -o $(BINARY) ./cmd/sftp2s3

build-static:
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build $(GOFLAGS) -ldflags="$(LDFLAGS)" -o $(BINARY)-static ./cmd/sftp2s3

test:
	go test ./...

# repro verifies that two clean builds of the same commit are byte-identical.
repro:
	@$(MAKE) --no-print-directory build-static
	@cp $(BINARY)-static /tmp/$(BINARY)-repro-a
	@rm -f $(BINARY)-static
	@$(MAKE) --no-print-directory build-static
	@cp $(BINARY)-static /tmp/$(BINARY)-repro-b
	@if cmp -s /tmp/$(BINARY)-repro-a /tmp/$(BINARY)-repro-b; then \
		echo "reproducible: byte-identical ($(shell sha256sum $(BINARY)-static | cut -d' ' -f1))"; \
	else \
		echo "NOT reproducible"; cmp -l /tmp/$(BINARY)-repro-a /tmp/$(BINARY)-repro-b | head; exit 1; \
	fi
	@rm -f /tmp/$(BINARY)-repro-a /tmp/$(BINARY)-repro-b

clean:
	rm -f $(BINARY) $(BINARY)-static $(CONFIG) host_rsa_key

run: build
	./$(BINARY)

version:
	@go run $(GOFLAGS) -ldflags="$(LDFLAGS)" ./cmd/sftp2s3 -version
