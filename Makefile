# simplgent build automation.
#
# Everything runs against vendored dependencies: GOFLAGS is exported so
# go run and any nested go invocation inherit -mod=vendor, and the
# build/test/vet recipes pass it explicitly as well.

export GOFLAGS ?= -mod=vendor

BIN_DIR := bin

.PHONY: all build test vet tui cli serve example-sync clean

# Default: build all binaries, then run the test suite.
all: build test

build:
	@mkdir -p $(BIN_DIR)
	go build -mod=vendor -o $(BIN_DIR)/simplgent-tui ./cmd/simplgent-tui
	go build -mod=vendor -o $(BIN_DIR)/cli ./cmd/cli
	go build -mod=vendor -o $(BIN_DIR)/serve ./cmd/serve
	go build -mod=vendor -o $(BIN_DIR)/run-tool ./cmd/run-tool

test:
	go test -mod=vendor -race -count=1 ./internal/...

vet:
	go vet -mod=vendor ./cmd/... ./internal/...

tui:
	go run ./cmd/simplgent-tui

cli:
	go run ./cmd/cli

serve:
	go run ./cmd/serve

# Refresh the example/ snapshot from the live agents/ + tools/ config
# (live config is the source of truth; example/ is generated from it).
# WARNING: example/ currently holds fixes the live config does not —
# running this overwrites them. Use it only to re-generate the snapshot.
example-sync:
	rsync -a agents/ example/agents/
	rsync -a tools/ example/tools/

clean:
	rm -rf $(BIN_DIR)
