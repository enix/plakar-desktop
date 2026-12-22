VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -s -w -X main.version=$(VERSION)

.PHONY: build test test-short lint run clean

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

clean:
	rm -rf bin
