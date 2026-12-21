#!/usr/bin/env bash
# Decides whether the ner CI job has to run. Writes run=true or run=false to
# $GITHUB_OUTPUT. Pushes always run. A pull request runs when it touches the
# helper, its docs, the corpus it measures against, the VoidLLM side of the
# integration (internal/pii/ner, model.go and its integration test), the -ner
# image (Dockerfile.ner and the healthcheck it runs), this gate or the
# workflow. When the diff cannot be computed, the job runs: failing safe means
# running, never skipping.
set -euo pipefail

out="${GITHUB_OUTPUT:?GITHUB_OUTPUT is required}"
pattern='^(ner/|docs/pii-ner\.md$|internal/pii/testdata/eval/|internal/pii/ner/|internal/pii/model\.go$|internal/pii/ner_integration_test\.go$|Dockerfile\.ner$|cmd/voidllm/healthcheck(_test)?\.go$|\.github/workflows/ci\.yml$)'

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
