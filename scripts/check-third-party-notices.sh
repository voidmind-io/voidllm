#!/usr/bin/env bash
# Runs the license text check of the default build without publishing anything:
# the binary for all release platforms, the web UI and the packages of the
# Alpine base image. It builds only the runtime-base stage of Dockerfile and
# fails as the release build would (scripts/notices).
# Needs Go, npm and Docker. Run from the repository root.
set -euo pipefail

image="voidllm-runtime-base:notices-$$"
work=""
container=""
cleanup() {
  if [ -n "$container" ]; then docker rm -f -v "$container" >/dev/null 2>&1 || true; fi
  docker rmi "$image" >/dev/null 2>&1 || true
  if [ -n "$work" ]; then rm -rf "$work"; fi
}
trap cleanup EXIT
work="$(mktemp -d)"

docker build --target runtime-base -t "$image" .
container="$(docker create "$image")"
docker cp "${container}:/lib/apk/db/installed" "$work/apk-installed"

# The Go packages embed the built UI; listing them only needs the directory to
# hold a file.
if [ ! -e ui/dist/index.html ]; then
  mkdir -p ui/dist
  echo '<!doctype html>' > ui/dist/index.html
fi
(cd ui && npm ci)
go run ./scripts/notices \
  -platforms linux/amd64,linux/arm64,windows/amd64,windows/arm64,darwin/amd64,darwin/arm64 \
  -ui ui -apk "$work/apk-installed" -o "$work/THIRD_PARTY_NOTICES" ./cmd/voidllm
