GOTOOLCHAIN ?= auto
export GOTOOLCHAIN

.PHONY: build generate dist lint test vet tidy

build:
	go build ./...
	mkdir -p bin
	go build -o bin/ksh ./cmd/ksh
# The web page is committed as it is assembled, so build stays free of generation.
generate:
	go generate ./...

# The dist archive the installer unpacks: one binary per platform install.sh knows by
# uname, the starter config from packaging/config, the global skills from
# packaging/skills, the docs install.sh points the reader at, and the checksum
# manifest install.sh verifies the binary against.
DIST_PLATFORMS = linux/amd64 darwin/arm64
DIST_TAG = linux-amd64-darwin-arm64
VER = $(shell git describe --always --dirty 2>/dev/null || echo dev)

dist:
	@set -e; \
	name=ksh-$(VER)-$(DIST_TAG); stage=dist/$$name; \
	rm -rf "$$stage"; \
	mkdir -p $$stage/bin $$stage/config $$stage/docs; \
	for plat in $(DIST_PLATFORMS); do \
		os=$${plat%/*}; arch=$${plat#*/}; \
		CGO_ENABLED=0 GOOS=$$os GOARCH=$$arch \
			go build -trimpath -ldflags "-s -w" -o $$stage/bin/$$os-$$arch/ksh ./cmd/ksh; \
	done; \
	install -m 0755 install.sh $$stage/install.sh; \
	install -m 0644 README.md $$stage/README.md; \
	install -m 0644 docs/INSTALL.md $$stage/docs/INSTALL.md; \
	install -m 0644 docs/CONFIG.md $$stage/docs/CONFIG.md; \
	for f in models.json config.json .env.example; do \
		install -m 0644 packaging/config/$$f $$stage/config/$$f; \
	done; \
	cp -R packaging/skills $$stage/skills; \
	dirty=clean; git diff --quiet HEAD -- || dirty="uncommitted changes (the -dirty suffix)"; \
	printf 'ksh %s %s\nbuilt: %s\ngo: %s\ncommand: CGO_ENABLED=0 GOOS=<os> GOARCH=<arch> go build -trimpath -ldflags "-s -w" -o bin/<os>-<arch>/ksh ./cmd/ksh\nsource: commit %s with %s\n' \
		"$(VER)" "$(DIST_TAG)" "$$(date -u +%Y-%m-%dT%H:%M:%SZ)" "$$(go version | awk '{print $$3}')" \
		"$$(git rev-parse --short HEAD)" "$$dirty" > $$stage/VERSION; \
	hasher=sha256sum; command -v sha256sum >/dev/null 2>&1 || hasher="shasum -a 256"; \
	(cd $$stage && find . -type f ! -name sha256sums.txt -exec $$hasher {} \; \
		| sed 's#  \./#  #' | sort -k2 > sha256sums.txt); \
	tar czf dist/$$name.tar.gz -C dist $$name; \
	echo "dist/$$name.tar.gz"

lint:
	golangci-lint run --timeout 10m

test:
	go test ./...
	sh test/installer_test.sh

vet:
	go vet ./...

tidy:
	go mod tidy
