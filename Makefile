.PHONY: build test test-integration testdb-up testdb-down install

VERSION := $(shell git describe --always --dirty 2>/dev/null || echo dev)

build:
	go build -ldflags "-X main.version=$(VERSION)" -o bin/omasql ./cmd/omasql

test:
	go test ./...

testdb-up:
	scripts/testdb.sh up

testdb-down:
	scripts/testdb.sh down

test-integration: testdb-up
	go test -tags integration ./...

install: build
	install -Dm755 bin/omasql $(HOME)/.local/bin/omasql
