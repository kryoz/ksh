GOTOOLCHAIN ?= auto
export GOTOOLCHAIN

.PHONY: build lint test vet tidy

build:
	go build ./...

lint:
	golangci-lint run --timeout 10m

test:
	go test ./...

vet:
	go vet ./...

tidy:
	go mod tidy
