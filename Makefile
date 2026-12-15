.PHONY: build build-linux build-all test clean

BINARY=plugin
PLATFORMS=linux/amd64 linux/arm64 darwin/arm64 freebsd/amd64 freebsd/arm64
VERSION ?= $(shell jq -r .version manifest.json 2>/dev/null)
LDFLAGS=-s -w -X main.version=$(VERSION)

build:
	go build -trimpath -ldflags="$(LDFLAGS)" -o $(BINARY) .

# A linux/amd64 binary to upload to a Silo server by hand.
build-linux:
	GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -ldflags="$(LDFLAGS)" -o dist/plugin-linux-amd64 .

# The release workflow builds these itself; this mirrors it locally.
build-all:
	@mkdir -p dist
	@set -e; for platform in $(PLATFORMS); do \
		GOOS=$${platform%%/*} GOARCH=$${platform##*/} CGO_ENABLED=0 \
		go build -trimpath -ldflags="$(LDFLAGS)" -o dist/$(BINARY)-$${platform%%/*}-$${platform##*/} .; \
	done

test:
	go test ./...

clean:
	rm -rf $(BINARY) dist
