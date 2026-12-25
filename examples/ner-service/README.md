# Name detection as a service of its own

Examples for running `voidllm-ner`, the name detection helper, in its own
container. This needs an Enterprise license and is beta. The three ways to run
the helper are described in [NER detection helper](../../docs/pii-ner.md).

| File | What it shows |
|---|---|
| `docker-compose.yml`, `voidllm.yaml` | VoidLLM and a remote helper over TLS |
| `docker-compose.helper-only.yml` | The helper alone, called with `curl` |
| `Dockerfile.gpu`, `docker-compose.gpu.yml` | The helper on an NVIDIA GPU, built by you |
| `voidllm.managed-gpu.yaml` | VoidLLM with the helper it starts itself, on a GPU |
| `kubernetes.yaml` | A central helper as Deployment and Service |

## Images

An alpha pre-release publishes container images only, and its `-ner` and
`voidllm-ner` images are linux/amd64 only. To run the helper on the CPU of an
arm64 host, use the images of a beta or later.

## Prepare

```bash
cp .env.example .env    # fill in the values
mkdir -p certs
openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:prime256v1 -nodes -days 365 \
  -subj /CN=ner -addext 'subjectAltName=DNS:ner,DNS:localhost,IP:127.0.0.1' \
  -keyout certs/tls.key -out certs/tls.crt
sudo chown 101:102 certs/tls.key
sudo chmod 400 certs/tls.key
```

The helper runs as user 101, group 102, and has to read the key. With these
commands only that user and root can.

Without root on the host, the fallback is `chmod 644 certs/tls.key`. Every
local user who can reach the directory can then read the private key, and with
it pose as the helper to VoidLLM, which would send it the texts and the token.
Use it only for a trial on a machine you share with nobody; the helper logs a
warning.

The files are mounted one by one, so restart the containers after replacing
them.

## VoidLLM with a remote helper

```bash
docker compose up -d
docker compose logs voidllm | grep -A4 "BOOTSTRAP COMPLETE"
curl -s http://localhost:8080/readyz
```

`/readyz` shows `"pii_detector":"down"` while the helper loads the model (the
first start downloads it) and `"ok"` afterwards. Without a license it shows
`license_required`, and requests that need PII protection are refused. With a
remote helper `/readyz` answers `200` also while the helper is down, so watch
`pii_detector` there or the metric `voidllm_pii_ner_up`.

A helper whose model hangs ends itself. The compose files and the Kubernetes
Deployment restart it (`restart: unless-stopped`, the restart policy of a
Deployment), see [A model run that
hangs](../../docs/pii-ner.md#a-model-run-that-hangs).

## On an NVIDIA GPU

VoidLLM publishes no GPU image. `Dockerfile.gpu` adds the CUDA build of ONNX
Runtime and the NVIDIA libraries to the published image (linux/amd64, about
1.8 GB to download, 2.9 GB on disk). The host needs an NVIDIA driver 525 or
newer and the NVIDIA Container Toolkit.

```bash
docker compose -f docker-compose.yml -f docker-compose.gpu.yml up -d --build
docker compose logs ner | grep "model loaded"   # names "device":"cuda"
```

The GPU needs a model that is not quantized, so this serves
`gliner-multi-pii-v1`. The helper starts on the GPU or ends with an error that
says why; it never falls back to the CPU.

The base image has to be version 1.0.0 or later (1.0.0-alpha.8 for
pre-releases). An older helper does not switch off the telemetry of ONNX
Runtime, so the build fails on it.

### The helper VoidLLM starts itself, on a GPU

The same file builds the `-ner` image, which needs no license.
`voidllm.managed-gpu.yaml` is a complete configuration for it:

```bash
set -a; . ./.env; set +a    # VOIDLLM_VERSION, the two keys and UPSTREAM_BASE_URL
docker build -f Dockerfile.gpu \
  --build-arg BASE_IMAGE=ghcr.io/voidmind-io/voidllm:${VOIDLLM_VERSION}-ner \
  -t voidllm:${VOIDLLM_VERSION}-ner-gpu .
docker run -d --name voidllm --gpus all \
  -e VOIDLLM_ADMIN_KEY -e VOIDLLM_ENCRYPTION_KEY -e UPSTREAM_BASE_URL \
  --add-host host.docker.internal:host-gateway \
  -v "$PWD/voidllm.managed-gpu.yaml:/etc/voidllm/voidllm.yaml:ro" \
  -v voidllm_data:/data -p 127.0.0.1:8080:8080 \
  voidllm:${VOIDLLM_VERSION}-ner-gpu --config /etc/voidllm/voidllm.yaml
docker logs voidllm | grep -A4 "BOOTSTRAP COMPLETE"
curl -s http://localhost:8080/readyz    # "pii_detector":"ok" after the download
```

See [GPU](../../docs/pii-ner.md#gpu).

## The helper alone

```bash
docker compose -f docker-compose.helper-only.yml up -d
set -a; . ./.env; set +a
curl --cacert certs/tls.crt https://localhost:8443/readyz
curl --cacert certs/tls.crt https://localhost:8443/v1/detect \
  -H "Authorization: Bearer ${VOIDLLM_NER_TOKEN}" \
  -H 'Content-Type: application/json' \
  -d '{"texts":["Sehr geehrte Frau Schwarzkopf aus München"]}'
```

`/readyz` needs no token. `/v1/detect` is beta. Without a license it answers
`403` with `{"error":"license_required"}`.

## Kubernetes

Fill in `<version>`, create the two Secrets named at the top of
`kubernetes.yaml` and apply it, here into the namespace `ner`. Then point the
VoidLLM chart at it, with the certificate that signs `voidllm-ner-tls` in a
Secret or ConfigMap of the VoidLLM namespace:

```yaml
pii:
  ner:
    mode: remote
    remote:
      url: https://voidllm-ner.ner.svc:8443
      ca:
        configMapName: voidllm-ner-ca   # key ca.crt
secrets:
  nerToken: "<the token of the Secret voidllm-ner>"
  license: "<Enterprise license key>"
# Only with networkPolicy.enabled:
networkPolicy:
  egress:
    ner:
      to:
        - namespaceSelector:
            matchLabels:
              kubernetes.io/metadata.name: ner
          podSelector:
            matchLabels:
              app: voidllm-ner
```
