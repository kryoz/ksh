GOTOOLCHAIN ?= auto
export GOTOOLCHAIN

.PHONY: build generate lint test vet tidy

build:
	go build ./...
	mkdir -p bin
	go build -o bin/ksh ./cmd/ksh
# The web page is committed as it is assembled, so build stays free of generation.
generate:
	go generate ./...

lint:
	golangci-lint run --timeout 10m

test:
	go test ./...

vet:
	go vet ./...

tidy:
	go mod tidy
