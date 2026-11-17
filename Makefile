VERSION ?= 0.1.0
LDFLAGS := -s -w -X downit/internal/cli.Version=$(VERSION)

.PHONY: build install test clean

build:
	go build -trimpath -ldflags "$(LDFLAGS)" -o bin/downit ./cmd/downit

install: build
	mkdir -p $(HOME)/.local/bin
	cp bin/downit $(HOME)/.local/bin/downit

test:
	go vet ./...
	go test ./...

clean:
	rm -rf bin
