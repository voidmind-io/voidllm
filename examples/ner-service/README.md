# Name detection as a service of its own

Examples for running `voidllm-ner`, the name detection helper, in its own
container. This needs an Enterprise license and is beta. The three ways to run
the helper are described in [NER detection helper](../../docs/pii-ner.md).

| File | What it shows |
|---|---|
| `docker-compose.yml`, `voidllm.yaml` | VoidLLM and a remote helper over TLS |
| `docker-compose.helper-only.yml` | The helper alone, called with `curl` |
| `kubernetes.yaml` | A central helper as Deployment and Service |

There is no GPU example: the helper runs inference on the CPU only.

## Prepare

```bash
cp .env.example .env    # fill in the values
mkdir -p certs
openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:prime256v1 -nodes -days 365 \
  -subj /CN=ner -addext 'subjectAltName=DNS:ner,DNS:localhost,IP:127.0.0.1' \
  -keyout certs/tls.key -out certs/tls.crt
chmod 644 certs/tls.key
```

The helper runs as user 101 and has to read the key, hence the mode. The
helper logs a warning about it. To avoid that, give the key to the image user
instead (`sudo chown 101:102 certs/tls.key && sudo chmod 400 certs/tls.key`).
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
`license_required`, and requests that need PII protection are refused.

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
