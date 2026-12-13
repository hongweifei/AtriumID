GO ?= go
BIN := bin

.PHONY: all fmt vet test build build-installer build-windows build-linux migrate run-identityd run-syncsd tidy

all: fmt vet test build build-installer build-archiver

fmt:
	$(GO) fmt ./...

vet:
	$(GO) vet ./...

test:
	$(GO) test ./...

build:
	$(GO) build -o $(BIN)/identityd ./cmd/identityd
	$(GO) build -o $(BIN)/syncsd ./cmd/syncsd

build-installer:
	$(GO) build -o $(BIN)/atrium-install ./cmd/atrium-install

build-linux:
	mkdir -p dist/atrium-linux-amd64/matrix
	$(GO) build -trimpath -ldflags="-s -w" -o dist/atrium-linux-amd64/identityd ./cmd/identityd
	$(GO) build -trimpath -ldflags="-s -w" -o dist/atrium-linux-amd64/syncsd ./cmd/syncsd
	cp deploy/matrix/appservice.yaml dist/atrium-linux-amd64/matrix/
	cp deploy/install-service.sh dist/atrium-linux-amd64/
	cp deploy/uninstall-service.sh dist/atrium-linux-amd64/
	cp deploy/backup-native.sh dist/atrium-linux-amd64/
	cp deploy/restore-native.sh dist/atrium-linux-amd64/
	cp deploy/restore.sh dist/atrium-linux-amd64/
	cp deploy/upgrade.sh dist/atrium-linux-amd64/
	cd archiver && cargo build --release
	cp archiver/target/release/archiver dist/atrium-linux-amd64/archiver

build-windows:
	mkdir -p dist/atrium-windows-amd64/matrix
	GOOS=windows GOARCH=amd64 $(GO) build -trimpath -ldflags="-s -w" -o dist/atrium-windows-amd64/identityd.exe ./cmd/identityd
	GOOS=windows GOARCH=amd64 $(GO) build -trimpath -ldflags="-s -w" -o dist/atrium-windows-amd64/syncsd.exe ./cmd/syncsd
	cp deploy/matrix/appservice.yaml dist/atrium-windows-amd64/matrix/
	cp deploy/install-service.ps1 dist/atrium-windows-amd64/
	cp deploy/uninstall-service.ps1 dist/atrium-windows-amd64/
	cp deploy/backup-native.ps1 dist/atrium-windows-amd64/
	cp deploy/restore-native.ps1 dist/atrium-windows-amd64/

build-archiver:
	cd archiver && cargo build --release

test-archiver:
	cd archiver && cargo test

migrate:
	$(GO) run ./cmd/identityd migrate

run-identityd:
	$(GO) run ./cmd/identityd

run-syncsd:
	$(GO) run ./cmd/syncsd

tidy:
	$(GO) mod tidy
