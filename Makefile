.PHONY: build test vet race lint check mocks mocks-check fakes-check install go-install e2e

VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -X main.version=$(VERSION)

build:
	CGO_ENABLED=0 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/nefervox ./cmd/nefervox

test:
	CGO_ENABLED=0 go test ./...

vet:
	CGO_ENABLED=0 go vet ./...
	CGO_ENABLED=0 go vet -tags e2e ./...

race:
	CGO_ENABLED=1 go test -race ./...

lint:
	CGO_ENABLED=0 staticcheck ./...
	CGO_ENABLED=0 staticcheck -tags e2e ./...

e2e:
	CGO_ENABLED=0 go test -tags e2e -count=1 -v ./internal/e2e

mocks:
	mockery

# The committed mocks must match the ports.
mocks-check: mocks
	git diff --exit-code -- internal/mocks
	@test -z "$$(git ls-files --others --exclude-standard -- internal/mocks)"

# Ports are tested with Mockery mocks, never hand-written doubles.
fakes-check:
	@rc=0; grep -rniE '^\s*type\s+\w*(fake|stub|spy|dummy|mock)\w*|^\s*\w*(fake|stub|spy|dummy|mock)\w*(\[[^]]*\])?\s+(struct|interface)\b' --include='*_test.go' internal cmd 2>/dev/null || rc=$$?; \
	[ $$rc -eq 1 ] || { [ $$rc -eq 0 ] && printf '%s\n' 'handwritten test double: generate with Mockery v3' >&2; exit 1; }

check: build vet test fakes-check lint

install: build
	install -Dm755 bin/nefervox $(HOME)/.local/bin/nefervox

go-install:
	CGO_ENABLED=0 go install -trimpath -ldflags "$(LDFLAGS)" ./cmd/nefervox
