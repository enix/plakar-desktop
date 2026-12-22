VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -s -w -X main.version=$(VERSION)

.PHONY: dist build test test-short lint run clean icon-preview

build:
	go build -trimpath -ldflags "$(LDFLAGS)" -o bin/plakar-desktop ./cmd/plakar-desktop

# Integration tests run the real plakar binary (if installed) against throwaway stores.
test:
	go test ./...

test-short:
	go test -short ./...

lint:
	@test -z "$$(gofmt -l .)" || (gofmt -l . && echo "run gofmt -w ." && exit 1)
	go vet ./...

run: build
	./bin/plakar-desktop -v run

# Writes bin/icon-preview.png: every tray icon at 64, 22 and 16 px on dark and light panels.
icon-preview:
	@mkdir -p bin
	ICON_PREVIEW=$(CURDIR)/bin/icon-preview.png go test -count=1 -run TestIconPreview ./internal/tray
	@echo bin/icon-preview.png

# Release files in dist/ (static binaries, deb, rpm), e.g. make dist VERSION=v0.1.0
dist:
	packaging/build.sh $(VERSION)

clean:
	rm -rf bin dist
