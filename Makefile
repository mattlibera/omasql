.PHONY: build test test-integration testdb-up testdb-down install uninstall package

VERSION := $(shell git describe --always --dirty 2>/dev/null || echo dev)
PREFIX  ?= $(HOME)/.local

build:
	go build -ldflags "-X main.version=$(VERSION)" -o bin/omasql ./cmd/omasql

test:
	go test ./cmd/... ./internal/...

testdb-up:
	scripts/testdb.sh up

testdb-down:
	scripts/testdb.sh down

test-integration: testdb-up
	go test -tags integration ./cmd/... ./internal/...

# Per-user install (no root): binary in ~/.local/bin, launcher entry in ~/.local/share/applications.
install: build
	install -Dm755 bin/omasql $(PREFIX)/bin/omasql
	install -Dm644 packaging/omasql.desktop $(PREFIX)/share/applications/omasql.desktop

uninstall:
	rm -f $(PREFIX)/bin/omasql $(PREFIX)/share/applications/omasql.desktop

# System package via makepkg (installs with pacman).
package:
	cd packaging/arch && makepkg -sif
