#!/usr/bin/env bash
# Prints what a release tag builds, as GitHub Actions step outputs, for a
# release version (without the leading v).
#
# Alpha tags are tested in Docker only, so they build container images and
# nothing else, and the images with the NER helper (whose arm64 build runs
# under emulation) only for amd64. Every other version, and everything that
# cannot be told apart from one, gets the full build.
# Alpha is whatever moves the :alpha image tag, so 1.0.0-alpha counts too.
# Usage: release-scope.sh 1.2.3-alpha.1
set -euo pipefail

channel="$(bash "$(dirname "${BASH_SOURCE[0]}")/release-channel.sh" "${1:-}")" || channel=""

alpha=false
ner_platforms=linux/amd64,linux/arm64
if [[ "$channel" == "alpha" ]]; then
  alpha=true
  ner_platforms=linux/amd64
fi

printf 'alpha=%s\n' "$alpha"
printf 'ner_platforms=%s\n' "$ner_platforms"
