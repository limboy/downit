VERSION ?= 0.1.0
LDFLAGS := -s -w -X downit/internal/cli.Version=$(VERSION)

# Signs the updates that installed apps accept; losing it strands them.
UPDATE_KEY ?= $(HOME)/Library/Application Support/mygo/update-keys/downit/mygo-update.key
SIGN_IDENTITY ?= Developer ID Application

.PHONY: build app release install test clean

build:
	go build -trimpath -ldflags "$(LDFLAGS)" -o bin/downit ./cmd/downit

app:
	go tool mygo build -skip-notarize

# Signs, notarizes and uploads the version in mygo.json as a draft release.
release: test
	MYGO_UPDATER_PRIVATE_KEY="$$(cat "$(UPDATE_KEY)")" go tool mygo build -sign "$(SIGN_IDENTITY)" -upload

install: build
	mkdir -p $(HOME)/.local/bin
	cp bin/downit $(HOME)/.local/bin/downit

test:
	go tool mygo vet .
	go vet ./...
	go test ./...

clean:
	rm -rf bin build
