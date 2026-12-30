#!/usr/bin/env bash
# Decides whether the ner CI job has to run. Writes run=true or run=false to
# $GITHUB_OUTPUT. Pushes always run. A pull request runs when it touches the
# helper, the packages of the main module it links (license, recovery,
# storedtime, transporterr, the model store below internal/pii/ner) and their versions in
# go.mod and go.sum, its docs, the corpus it measures against, the VoidLLM side of the
# integration (internal/pii/ner, model.go and its integration test), the -ner
# image (Dockerfile.ner, the Dockerfile whose stages it shares, the self-built
# GPU image that has to keep its ONNX Runtime version, the
# healthcheck and the main.go that dispatches it, the license files the images
# ship, the NER wiring and config
# code and .dockerignore), the license text generator, this gate, the CI and release workflows or the
# scripts the release workflow runs. When the
# diff cannot be computed, the job runs: failing safe means running, never
# skipping.
set -euo pipefail

out="${GITHUB_OUTPUT:?GITHUB_OUTPUT is required}"
pattern='^(ner/|go\.(mod|sum)$|internal/(license|licensetest|recovery|storedtime|transporterr)/|docs/pii-ner\.md$|internal/pii/testdata/eval/|internal/pii/ner/|internal/pii/model\.go$|internal/pii/ner_integration_test\.go$|Dockerfile\.ner$|examples/ner-service/Dockerfile\.gpu$|cmd/voidllm/(main|healthcheck|healthcheck_test)\.go$|Dockerfile$|scripts/(check-dockerfile-stages|check-image-notices|check-third-party-notices|check-release-tag|release-channel|release-scope)\.sh$|scripts/notices/|internal/app/pii_ner(_remote)?\.go$|internal/config/[^/]*\.go$|\.dockerignore$|LICENSE$|LICENSE-ENTERPRISE$|NOTICE$|\.github/workflows/release\.yml$|\.github/workflows/ci\.yml$)'

if [ "${EVENT_NAME:-}" != "pull_request" ]; then
  echo "run=true" >> "$out"
  exit 0
fi
if ! git fetch --no-tags --depth=1 origin "${BASE_SHA:?BASE_SHA is required}"; then
  echo "run=true" >> "$out"
  exit 0
fi
# Capture the listing first: piping it into grep -q lets grep exit early and
# kill git with SIGPIPE, which pipefail turns into a "no match".
if ! changed=$(git diff --name-only --no-renames "$BASE_SHA" HEAD); then
  echo "run=true" >> "$out"
  exit 0
fi
if grep -qE "$pattern" <<<"$changed"; then
  echo "run=true" >> "$out"
else
  echo "run=false" >> "$out"
fi
