#!/usr/bin/env bash
# Decides whether the ner CI job has to run and whether the -ner image smoke
# test has to download the model from the registry. Writes run=true|false and
# download=true|false to $GITHUB_OUTPUT. Pushes always run and download. A pull
# request runs when it touches the helper, the packages of the main module it
# links (license, recovery, storedtime, transporterr, the model store below
# internal/pii/ner) and their versions in go.mod and go.sum, its docs, the
# corpus it measures against, the VoidLLM side of the integration
# (internal/pii/ner, model.go and its integration test), the -ner image
# (Dockerfile.ner, the Dockerfile whose stages it shares, the self-built GPU
# image that has to keep its ONNX Runtime version, the healthcheck, the main.go
# that dispatches it, the ner subcommand, the license files the images ship, the
# NER wiring and config code and .dockerignore), the license text generator,
# this gate, the CI and release workflows or the scripts the release workflow
# runs. A pull request downloads only when it touches the model store, the ner
# subcommand or the main.go that dispatches it, Dockerfile.ner, this gate, the
# image smoke test or the model fetch script; otherwise the smoke test uses the
# model files the job has cached. When the diff cannot be computed or matched,
# the job runs and downloads: failing safe means running, never skipping.
set -euo pipefail

out="${GITHUB_OUTPUT:?GITHUB_OUTPUT is required}"
pattern='^(ner/|go\.(mod|sum)$|internal/(license|licensetest|recovery|storedtime|transporterr)/|docs/pii-ner\.md$|internal/pii/testdata/eval/|internal/pii/ner/|internal/pii/model\.go$|internal/pii/ner_integration_test\.go$|Dockerfile\.ner$|examples/ner-service/Dockerfile\.gpu$|cmd/voidllm/(main|ner|healthcheck|healthcheck_test)\.go$|Dockerfile$|scripts/(check-dockerfile-stages|check-image-notices|check-third-party-notices|check-release-tag|release-channel|release-scope)\.sh$|scripts/notices/|internal/app/pii_ner(_remote)?\.go$|internal/config/[^/]*\.go$|\.dockerignore$|LICENSE$|LICENSE-ENTERPRISE$|NOTICE$|\.github/workflows/release\.yml$|\.github/workflows/ci\.yml$)'
download_pattern='^(internal/pii/ner/modelstore/|cmd/voidllm/(main|ner)\.go$|Dockerfile\.ner$|ner/ci/(changed|smoke-image|fetch-model)\.sh$)'

# emit <run> <download>
emit() {
  printf 'run=%s\ndownload=%s\n' "$1" "$2" >> "$out"
}

if [ "${EVENT_NAME:-}" != "pull_request" ]; then
  emit true true
  exit 0
fi
if ! git fetch --no-tags --depth=1 origin "${BASE_SHA:?BASE_SHA is required}"; then
  emit true true
  exit 0
fi
# Capture the listing first: piping it into grep -q lets grep exit early and
# kill git with SIGPIPE, which pipefail turns into a "no match".
if ! changed=$(git -c core.quotePath=false diff --name-only --no-renames "$BASE_SHA" HEAD); then
  emit true true
  exit 0
fi
# git still quotes names with control characters or quotes. No pattern matches
# those, so they count as doubt.
if [[ $'\n'$changed == *$'\n"'* ]]; then
  emit true true
  exit 0
fi

# matches <pattern> prints true or false, and fails when grep itself fails.
matches() {
  local rc=0
  grep -qE "$1" <<<"$changed" || rc=$?
  case $rc in
    0) echo true ;;
    1) echo false ;;
    *) return 1 ;;
  esac
}
if ! run=$(matches "$pattern") || ! download=$(matches "$download_pattern"); then
  emit true true
  exit 0
fi
emit "$run" "$download"
