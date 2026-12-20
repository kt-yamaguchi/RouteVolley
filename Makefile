# Tags are vX.Y.Z; the version itself has no "v" (the Web UI adds it).
VERSION ?= $(patsubst v%,%,$(shell git describe --tags --always --dirty 2>/dev/null || echo 0.1.0-dev))
LDFLAGS := -s -w -X main.version=$(VERSION)

.PHONY: all build web test bench vet clean install release

all: build

# The Web UI is prebuilt into web/dist (committed), so `make build` needs only Go.
build:
	CGO_ENABLED=0 go build -trimpath -ldflags '$(LDFLAGS)' -o bin/routevolley ./cmd/routevolley
	CGO_ENABLED=0 go build -trimpath -ldflags '$(LDFLAGS)' -o bin/probe-bench ./cmd/probe-bench
	CGO_ENABLED=0 go build -trimpath -o bin/fakedut ./testenv/fakedut

# Rebuild the Web UI after editing web/src or web/static or changing dependencies
# (needs Node.js and Go; run `npm ci` in web/ once). Also collects third-party licenses.
web:
	web/build.sh

vet:
	go vet ./...

test:
	go test ./...

bench:
	go test -run XXX -bench . -benchmem ./internal/...

# Builds the files attached to a GitHub release into release/ (linux/amd64).
# Run it on a clean checkout of the release tag.
release:
	deploy/build-release.sh $(VERSION)

install: build
	install -m 0755 bin/routevolley /usr/local/bin/routevolley
	install -m 0755 bin/probe-bench /usr/local/bin/probe-bench
	install -d /etc/routevolley /var/lib/routevolley
	test -f /etc/routevolley/config.yaml || install -m 0644 deploy/config.example.yaml /etc/routevolley/config.yaml

clean:
	rm -rf bin release
