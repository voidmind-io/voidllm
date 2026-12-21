#!/usr/bin/env bash
# Smoke test of the -ner image: starts it read-only with NER enabled on a local
# model directory, waits until the container is healthy and /readyz reports the
# detector ok, sends one chat request through a fake upstream and checks that
# the upstream received pseudonyms instead of the names, then runs the
# helper's ONNX Runtime check. Usage: smoke-image.sh <image> <model-dir>
set -euo pipefail

image="${1:?usage: smoke-image.sh <image> <model-dir>}"
model_dir="$(cd "${2:?usage: smoke-image.sh <image> <model-dir>}" && pwd)"
here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
work="$(mktemp -d)"
name="voidllm-ner-smoke-$$"
volume="$name-data"
upstream_port=18999
upstream_pid=""

cleanup() {
  docker logs "$name" 2>&1 | tail -n 40 || true
  docker rm -f "$name" >/dev/null 2>&1 || true
  docker volume rm "$volume" >/dev/null 2>&1 || true
  if [ -n "$upstream_pid" ]; then kill "$upstream_pid" 2>/dev/null || true; fi
  rm -rf "$work"
}
trap cleanup EXIT

cat > "$work/voidllm.yaml" <<YAML
database:
  dsn: /data/voidllm.db
settings:
  admin_key: \${VOIDLLM_ADMIN_KEY}
  encryption_key: \${VOIDLLM_ENCRYPTION_KEY}
  pii:
    enabled: true
    action: pseudonymize
    ner:
      enabled: true
      model_dir: /model
      model_file: onnx/model_quantized.onnx
      model_kind: tokcls
models:
  - name: fake
    provider: vllm
    base_url: http://host.docker.internal:${upstream_port}/v1
    pii_filter: true
YAML
chmod 644 "$work/voidllm.yaml"
: > "$work/received.jsonl"
python3 -I "$here/fake_upstream.py" "$work/received.jsonl" "$upstream_port" &
upstream_pid=$!

docker volume create "$volume" >/dev/null
docker run -d --name "$name" --read-only \
  --add-host=host.docker.internal:host-gateway \
  -p 127.0.0.1::8080 \
  -v "$volume:/data" \
  -v "$work/voidllm.yaml:/etc/voidllm/voidllm.yaml:ro" \
  -v "$model_dir:/model:ro" \
  -e VOIDLLM_ADMIN_KEY="$(openssl rand -hex 24)" \
  -e VOIDLLM_ENCRYPTION_KEY="$(openssl rand -base64 32)" \
  "$image" >/dev/null
addr="$(docker port "$name" 8080/tcp | head -n 1)"

status=starting
for _ in $(seq 1 60); do
  status="$(docker inspect --format '{{.State.Health.Status}}' "$name")"
  [ "$status" = healthy ] && break
  sleep 3
done
if [ "$status" != healthy ]; then
  echo "::error::container did not become healthy (status: ${status})"
  exit 1
fi

ready=""
for _ in $(seq 1 60); do
  ready="$(curl -s "http://${addr}/readyz" || true)"
  case "$ready" in *'"pii_detector":"ok"'*) break ;; esac
  sleep 2
done
case "$ready" in
  *'"pii_detector":"ok"'*) ;;
  *) echo "::error::pii detector not ready: ${ready}"; exit 1 ;;
esac

key="$(docker logs "$name" 2>&1 | sed -n 's/.*API Key: *\(vl_uk_[0-9a-f]*\).*/\1/p' | head -n 1)"
if [ -z "$key" ]; then
  echo "::error::bootstrap API key not found in the logs"
  exit 1
fi
code="$(curl -s -o "$work/resp.json" -w '%{http_code}' "http://${addr}/v1/chat/completions" \
  -H "Authorization: Bearer ${key}" -H 'Content-Type: application/json' \
  -d '{"model":"fake","messages":[{"role":"user","content":"Peter Müller braucht ein Auto. Kontakt: Frau Quastmeier in Wien"}]}')"
if [ "$code" != 200 ]; then
  echo "::error::chat request returned ${code}"
  exit 1
fi
if grep -q -e 'Quastmeier' -e 'Müller' "$work/received.jsonl"; then
  echo "::error::the upstream received a name in clear text"
  exit 1
fi
if ! grep -q 'PII_' "$work/received.jsonl"; then
  echo "::error::the upstream received no pseudonyms"
  exit 1
fi

docker exec "$name" /usr/local/bin/voidllm healthcheck
docker exec "$name" /usr/local/bin/voidllm-ner -check-runtime 2>/dev/null | grep -qx ok
echo "smoke test passed"
