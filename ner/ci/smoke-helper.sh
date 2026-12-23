#!/usr/bin/env bash
# Smoke test of the helper image (voidllm-ner:<version>) without a license. It
# runs with a read-only root file system and all capabilities dropped, once on
# TCP with TLS and once on a Unix socket, and checks both times that the
# container becomes healthy, that /readyz answers 503 license_required without authentication,
# and that /v1/detect answers 403 license_required with the right token and 401
# with a wrong one. The model is mounted, so nothing is downloaded and the
# ONNX Runtime of the image loads it.
# Usage: smoke-helper.sh <image> <model-dir>
set -euo pipefail

usage="usage: smoke-helper.sh <image> <model-dir>"
image="${1:?$usage}"
model_dir="$(cd "${2:?$usage}" && pwd)"
work="$(mktemp -d)"
name="voidllm-ner-helper-smoke-$$"

cleanup() {
  docker logs "$name" 2>&1 | tail -n 20 || true
  docker rm -f -v "$name" >/dev/null 2>&1 || true
  rm -rf "$work"
}
trap cleanup EXIT

openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:prime256v1 -nodes -days 1 \
  -subj /CN=localhost -addext 'subjectAltName=DNS:localhost,IP:127.0.0.1' \
  -keyout "$work/tls.key" -out "$work/tls.crt" 2>/dev/null
# The image user has to read both; the key exists only for this test.
chmod 644 "$work/tls.key" "$work/tls.crt"
token="$(openssl rand -hex 32)"

wait_healthy() {
  local status=starting
  for _ in $(seq 1 45); do
    status="$(docker inspect --format '{{.State.Health.Status}}' "$name")"
    [ "$status" = healthy ] && return 0
    sleep 2
  done
  echo "::error::helper did not become healthy (status: ${status})"
  return 1
}

wait_model() {
  for _ in $(seq 1 45); do
    if docker logs "$name" 2>&1 | grep -q '"model loaded"'; then return 0; fi
    sleep 2
  done
  echo "::error::the model was not loaded"
  return 1
}

run_helper() {
  docker run -d --name "$name" --read-only --cap-drop ALL \
    --security-opt no-new-privileges \
    --health-interval 2s \
    -v "$model_dir:/model:ro" \
    -e VOIDLLM_NER_TOKEN="$token" \
    -e VOIDLLM_NER_MODEL_DIR=/model \
    -e VOIDLLM_NER_ONNX=onnx/model_quantized.onnx \
    "$@" "$image" >/dev/null
}

run_helper -p 127.0.0.1::8443 \
  -v "$work/tls.crt:/certs/tls.crt:ro" -v "$work/tls.key:/certs/tls.key:ro" \
  -e VOIDLLM_NER_LISTEN=0.0.0.0:8443 \
  -e VOIDLLM_NER_TLS_CERT=/certs/tls.crt \
  -e VOIDLLM_NER_TLS_KEY=/certs/tls.key
wait_healthy
port="$(docker port "$name" 8443/tcp | head -n 1)"
url="https://localhost:${port##*:}"

call() { # call <expected status> <expected body> <curl arguments...>
  local want_code="$1" want_body="$2" code
  shift 2
  code="$(curl -sS --cacert "$work/tls.crt" -o "$work/body" -w '%{http_code}' "$@")"
  if [ "$code" != "$want_code" ] || ! grep -qF -- "$want_body" "$work/body"; then
    echo "::error::got ${code} $(cat "$work/body"), want ${want_code} ${want_body}"
    exit 1
  fi
  echo "${code} $(cat "$work/body")"
}

body='{"texts":["Peter Müller"]}'
call 503 '"license_required"' "$url/readyz"
call 403 '"license_required"' -H "Authorization: Bearer ${token}" -d "$body" "$url/v1/detect"
call 401 '"unauthorized"' -H "Authorization: Bearer $(openssl rand -hex 32)" -d "$body" "$url/v1/detect"
call 401 '"unauthorized"' -d "$body" "$url/v1/detect"

# The model loads without a license too.
wait_model
[ "$(docker inspect --format '{{.State.Running}}' "$name")" = true ]

# Unix socket, as a sidecar uses it: the health check finds it from the
# environment. The socket is on a host directory and the helper runs as the
# current user, so that curl can reach it (socket mode 0600).
docker rm -f -v "$name" >/dev/null
mkdir -m 700 "$work/sock" "$work/data"
run_helper --user "$(id -u):$(id -g)" \
  -v "$work/sock:/run/ner" -v "$work/data:/data" \
  -e VOIDLLM_NER_SOCKET=/run/ner/ner.sock
wait_healthy
url=http://voidllm-ner
sock=(--unix-socket "$work/sock/ner.sock")
call 503 '"license_required"' "${sock[@]}" "$url/readyz"
call 403 '"license_required"' "${sock[@]}" -H "Authorization: Bearer ${token}" -d "$body" "$url/v1/detect"
call 401 '"unauthorized"' "${sock[@]}" -H "Authorization: Bearer $(openssl rand -hex 32)" -d "$body" "$url/v1/detect"
wait_model
[ "$(docker inspect --format '{{.State.Running}}' "$name")" = true ]

docker run --rm --read-only --cap-drop ALL --network none \
  --entrypoint /usr/local/bin/voidllm-ner "$image" -check-runtime 2>/dev/null | grep -qx ok
echo "smoke test passed"
