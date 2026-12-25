#!/usr/bin/env bash
# Smoke test of the -ner image: starts it read-only with NER enabled on a local
# model directory, waits until the container is healthy and /readyz reports the
# detector ok, sends one chat request through a fake upstream and checks that
# the upstream received pseudonyms instead of the names, then runs the
# helper's ONNX Runtime check. The sentence holds a surname and a city that
# only the model can find (the name rules are off), so a helper that returns no
# spans fails the test. A second phase pulls the catalog model into the volume
# (this needs the registry) and starts the image again with no network at all,
# so the cache path with its verification at start is exercised.
# Usage: smoke-image.sh <image> <model-dir>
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
    rules:
      names: false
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
  -d '{"model":"fake","messages":[{"role":"user","content":"Gestern traf ich Peter Müller in Graz."}]}')"
if [ "$code" != 200 ]; then
  echo "::error::chat request returned ${code}"
  exit 1
fi
echo "upstream received:"
cat "$work/received.jsonl"
if grep -q -e "Peter" -e "Müller" -e "Graz" "$work/received.jsonl"; then
  echo "::error::the upstream received a name or place in clear text"
  exit 1
fi
if ! grep -Eq 'PII_(NM|PN)_[0-9a-f]{8,}' "$work/received.jsonl"; then
  echo "::error::the upstream received no name pseudonym"
  exit 1
fi
if ! grep -Eq 'PII_(LO|CT)_[0-9a-f]{8,}' "$work/received.jsonl"; then
  echo "::error::the upstream received no location pseudonym"
  exit 1
fi

# The image has no shell, so the license texts are checked by copying them out.
for file in LICENSE LICENSE-ENTERPRISE NOTICE; do
  docker cp "$name:/usr/share/doc/voidllm/$file" - >/dev/null
done
docker exec "$name" /usr/local/bin/voidllm healthcheck
docker exec "$name" /usr/local/bin/voidllm-ner -check-runtime 2>/dev/null | grep -qx ok

# Phase 2: catalog model from the cache, no network.
model_id=distilbert-multilingual-ner-int8
docker rm -f "$name" >/dev/null
docker run --rm --read-only -v "$volume:/data" "$image" \
  ner pull --model "$model_id" --dir /data/ner-models >/dev/null
cat > "$work/catalog.yaml" <<YAML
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
      model: ${model_id}
YAML
chmod 644 "$work/catalog.yaml"
docker run -d --name "$name" --read-only --network none \
  -v "$volume:/data" \
  -v "$work/catalog.yaml:/etc/voidllm/voidllm.yaml:ro" \
  -e VOIDLLM_ADMIN_KEY="$(openssl rand -hex 24)" \
  -e VOIDLLM_ENCRYPTION_KEY="$(openssl rand -base64 32)" \
  "$image" >/dev/null
status=starting
for _ in $(seq 1 60); do
  status="$(docker inspect --format '{{.State.Health.Status}}' "$name")"
  [ "$status" = healthy ] && break
  sleep 3
done
if [ "$status" != healthy ]; then
  echo "::error::cache phase: container did not become healthy (status: ${status})"
  exit 1
fi
for _ in $(seq 1 30); do
  docker logs "$name" 2>&1 | grep -q '"ner helper ready"' && break
  sleep 2
done
logs="$(docker logs "$name" 2>&1)"
if ! grep -q 'ner model verified from cache' <<<"$logs" || ! grep -q '"ner helper ready"' <<<"$logs"; then
  echo "::error::cache phase: the model was not verified from the cache and started"
  exit 1
fi
if grep -q 'ner model download started' <<<"$logs"; then
  echo "::error::cache phase: the model was downloaded"
  exit 1
fi
echo "smoke test passed"
