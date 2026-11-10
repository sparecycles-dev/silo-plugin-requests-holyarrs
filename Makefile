.PHONY: build build-linux test clean

BINARY=plugin
VERSION ?= 0.1.0
LDFLAGS=-s -w -X main.version=$(VERSION)

build:
	go build -trimpath -ldflags="$(LDFLAGS)" -o $(BINARY) .

# The binary to upload to Silo (linux/amd64).
build-linux:
	GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -ldflags="$(LDFLAGS)" -o dist/plugin-linux-amd64 .

test:
	go test ./...

clean:
	rm -rf $(BINARY) dist
