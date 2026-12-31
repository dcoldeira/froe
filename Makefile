GO      ?= go
VERSION := $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -ldflags "-X main.version=$(VERSION)"

.PHONY: build test vet fmt install dist clean doctor

build:
	$(GO) build $(LDFLAGS) -o froe ./cmd/froe

test:
	$(GO) test ./...

vet:
	$(GO) vet ./...

fmt:
	$(GO) fmt ./...

install: build
	install -Dm755 froe $(HOME)/.local/bin/froe
	install -Dm755 scripts/froe-colibri $(HOME)/.local/bin/froe-colibri
	install -Dm755 scripts/froe-llamacpp $(HOME)/.local/bin/froe-llamacpp

# The release archive, in dist/. Tag the commit first.
dist:
	GO=$(GO) scripts/dist.sh

doctor: build
	./froe doctor

clean:
	rm -f froe
