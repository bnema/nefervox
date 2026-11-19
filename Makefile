.PHONY: build test check mocks install go-install

build:
	CGO_ENABLED=0 go build -o bin/nefervox ./cmd/nefervox

test:
	go test ./...

check:
	go vet ./...
	go test -race ./...

mocks:
	mockery

install: build
	install -Dm755 bin/nefervox $(HOME)/.local/bin/nefervox

go-install:
	CGO_ENABLED=0 go install ./cmd/nefervox
