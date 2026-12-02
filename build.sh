#!/bin/sh
# Builds and tests wa-router inside the official Go Docker image, so the
# machine running this script needs Docker but no Go installation.
#
#   ./build.sh test               go vet, then go test -race on every package
#                                 (without -race where the kernel cannot run it)
#   ./build.sh load [seconds]     load smoke test: 1,000 requests per second for
#                                 60 seconds (or the given number)
#   ./build.sh release [version]  static binaries for linux/amd64 and linux/arm64
#                                 in dist/, with SHA-256 checksums
#   ./build.sh tidy               refresh go.mod and go.sum
set -eu

GO_IMAGE=golang:1.27.4
cd "$(dirname "$0")"

# Named volumes keep downloaded modules and the build cache between runs.
go_run() {
	docker run --rm \
		-v "$PWD":/src -w /src \
		-v wa-router-gomod:/go/pkg/mod \
		-v wa-router-gocache:/root/.cache/go-build \
		-e GOFLAGS=-buildvcs=false \
		"$@"
}

case "${1:-}" in
test)
	# The race detector needs a 48-bit address space on ARM64; kernels with
	# 47-bit addresses (Raspberry Pi 5 with 16K pages) cannot run it.
	go_run "$GO_IMAGE" sh -c '
		go vet ./... || exit 1
		if go test -race -run "^$" . >/dev/null 2>&1; then
			go test -race -count=1 ./...
		else
			echo "note: the race detector cannot run on this kernel; testing without it"
			go test -count=1 ./...
		fi'
	;;
load)
	go_run -e WA_ROUTER_LOAD=1 -e WA_ROUTER_LOAD_SECONDS="${2:-60}" "$GO_IMAGE" \
		go test -run '^TestLoad$' -count=1 -v .
	;;
release)
	version=${2:-dev}
	rm -rf dist
	mkdir -p dist
	for arch in amd64 arm64; do
		go_run -e CGO_ENABLED=0 -e GOOS=linux -e GOARCH="$arch" "$GO_IMAGE" \
			go build -trimpath -ldflags "-s -w -X main.version=$version" -o "dist/wa-router-linux-$arch" .
	done
	(cd dist && sha256sum wa-router-linux-* > SHA256SUMS && cat SHA256SUMS)
	;;
tidy)
	go_run "$GO_IMAGE" go mod tidy
	;;
*)
	echo "usage: $0 test | load [seconds] | release [version] | tidy" >&2
	exit 2
	;;
esac
