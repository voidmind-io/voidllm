---
title: "Docker Deployment"
description: "Deploy VoidLLM with Docker and Docker Compose"
section: deployment
order: 1
---
# Docker Deployment

## Minimal Setup

```bash
export VOIDLLM_ADMIN_KEY=$(openssl rand -base64 32)
export VOIDLLM_ENCRYPTION_KEY=$(openssl rand -base64 32)

docker run -d --name voidllm \
  -p 8080:8080 \
  -e VOIDLLM_ADMIN_KEY -e VOIDLLM_ENCRYPTION_KEY \
  -v voidllm_data:/data \
  ghcr.io/voidmind-io/voidllm:latest
```

On first start, VoidLLM prints your credentials once, to stderr:

```
========================================
 BOOTSTRAP COMPLETE - COPY THESE NOW
========================================
  API Key:    vl_uk_a3f2...
  Email:      admin@voidllm.local
  Password:   <random>
========================================
```

Check the logs: `docker logs voidllm`

The **email and password** are for logging into the UI at `http://localhost:8080`. The **API key** (`vl_uk_...`) is for SDK calls. These are shown once - save them.

## With a Config File

```bash
docker run -d --name voidllm \
  -p 8080:8080 \
  -e VOIDLLM_ADMIN_KEY -e VOIDLLM_ENCRYPTION_KEY \
  -v "$(pwd)/voidllm.yaml":/etc/voidllm/voidllm.yaml:ro \
  -v voidllm_data:/data \
  ghcr.io/voidmind-io/voidllm:latest
```

When `settings.admin_key`, `settings.encryption_key` or `settings.license` is
missing or empty in the YAML, the matching environment variable
(`VOIDLLM_ADMIN_KEY`, `VOIDLLM_ENCRYPTION_KEY`, `VOIDLLM_LICENSE`) is used
instead, and one log line names each setting filled this way. A value set in
the YAML always wins, and `VOIDLLM_LICENSE` is ignored when `settings.license_file`
is set. The database is not read from the environment when you use a config
file: set `database.dsn` and `database.driver` in the YAML, or reference
`${VOIDLLM_DATABASE_DSN}` there.

See [Configuration Reference](../configuration.md) for all YAML options.

## Docker Compose

```bash
cp voidllm.yaml.example voidllm.yaml
# Edit voidllm.yaml - configure your models

export VOIDLLM_ADMIN_KEY=$(openssl rand -base64 32)
export VOIDLLM_ENCRYPTION_KEY=$(openssl rand -base64 32)
docker-compose up -d
```

## Persistence

The `-v voidllm_data:/data` mount keeps your SQLite database across container restarts. Without it, you lose all users, keys, and usage data when the container stops.

You can also use a bind mount to a local directory:

```bash
docker run -d --name voidllm -p 8080:8080 \
  -e VOIDLLM_ADMIN_KEY -e VOIDLLM_ENCRYPTION_KEY \
  -v "$(pwd)/data":/data \
  ghcr.io/voidmind-io/voidllm:latest
```

This makes the database file visible at `./data/voidllm.db` - easier to back up and inspect.

The image runs as the non-root user `voidllm` (UID 101, GID 102). A bind-mounted directory must be writable by that user, otherwise VoidLLM refuses to start and reports the directory, the process ids and the directory owner and mode. Fix it with:

```bash
mkdir -p data && sudo chown 101:102 data
```

or use a named volume (`-v voidllm_data:/data`), which Docker initializes with the right owner. In Kubernetes the Helm chart sets `runAsUser` and `fsGroup` to 1000 for the pod, which overrides the image user; the mounted volume is made writable through `fsGroup`.

The Docker image sets `VOIDLLM_DATABASE_DSN=/data/voidllm.db` by default. Override this environment variable to change the database location.

Do not copy `voidllm.db` while VoidLLM runs, see [Backup](database.md#backup).

## Upgrading

Stop VoidLLM and [back up](database.md#backup) first. If you come from a 0.0.x version, follow [Upgrading to 1.0](upgrading.md).

## License texts

The images hold `LICENSE`, `LICENSE-ENTERPRISE`, `NOTICE` and `THIRD_PARTY_NOTICES` in `/usr/share/doc/voidllm/`. `THIRD_PARTY_NOTICES` has the license texts of the third-party code in the binary and the web UI and, in the default image, lists the Alpine packages with their license texts and the address of their sources. The `-ner` image also holds those of the helper in `/usr/share/doc/voidllm-ner/`, where the helper image `voidllm-ner` has them too, with the notices of ONNX Runtime in `onnxruntime/`. The distroless base of the `-ner` and helper images ships the texts of its own packages under `/usr/share/doc`; `THIRD_PARTY_NOTICES` does not repeat them. To copy a file out of an image:

```bash
docker create --name voidllm-doc ghcr.io/voidmind-io/voidllm:latest
docker cp voidllm-doc:/usr/share/doc/voidllm/THIRD_PARTY_NOTICES .
docker rm -v voidllm-doc
```

## Environment Variables

| Variable | Required | Description |
|---|---|---|
| `VOIDLLM_ADMIN_KEY` | First start only | Bootstrap admin key (min 32 chars). Ignored after first start. |
| `VOIDLLM_ENCRYPTION_KEY` | Yes | AES-256-GCM key for upstream API key encryption. |
| `VOIDLLM_DATABASE_DSN` | No | Override the database path (default: `/data/voidllm.db`). |
| `VOIDLLM_DATABASE_DRIVER` | No | Override the database driver (default: `sqlite`, alternative: `postgres`). |
| `VOIDLLM_LICENSE` | No | Enterprise license JWT. |

## Health Check

```bash
curl http://localhost:8080/healthz
# {"status":"ok","uptime_seconds":42,"version":"0.0.39"}
```

Both images declare a Docker `HEALTHCHECK` that runs `voidllm healthcheck`. It sends `GET /healthz` to `127.0.0.1` on the proxy port with a 3 second timeout, does not follow redirects, prints one status line and exits 0 (healthy) or 1. It does not load or validate the configuration, so a missing encryption key or license file cannot make it fail. The port is, in this order: `-port`, else `server.proxy.port` read from the config file given with `-config`, `VOIDLLM_CONFIG`, `./voidllm.yaml` or `/etc/voidllm/voidllm.yaml` (a `${VAR}` reference in the port is expanded), else 8080. You can run it yourself: `docker exec voidllm voidllm healthcheck`.

A Docker `HEALTHCHECK` cannot see the arguments the server was started with. If you run with a non-default port that is not in a config file at one of those paths (for example `-config /other.yaml`), give the probe the port in your own health check: `--health-cmd` needs a shell, so use Compose `test: ["CMD", "/usr/local/bin/voidllm", "healthcheck", "-port", "9090"]` or `docker run --health-cmd` on the default image.

## Image with the NER helper (`-ner`)

This image is for the helper that VoidLLM starts itself (managed mode). For a helper in its own container (sidecar or remote, Enterprise) there is `ghcr.io/voidmind-io/voidllm-ner`, see [As a service of its own](../pii-ner.md#as-a-service-of-its-own).

`ghcr.io/voidmind-io/voidllm:<version>-ner` (and `:ner` for the latest stable release, `:alpha-ner`, `:beta-ner` or `:rc-ner` for the latest pre-release of that channel) is the variant to use when you turn on model-based name detection (`settings.pii.ner`, see [NER detection helper](../pii-ner.md)). It holds the same `voidllm` binary plus the `voidllm-ner` helper and the ONNX Runtime library, on a distroless glibc base (`gcr.io/distroless/cc-debian13`) for linux/amd64 and linux/arm64 (alpha pre-releases: linux/amd64 only). It is about 230 MB uncompressed. The default image does not contain the helper; use it when you do not need NER. The model is not part of either image: VoidLLM downloads it once at run time.

```bash
docker run -d --name voidllm \
  -p 8080:8080 \
  -e VOIDLLM_ADMIN_KEY -e VOIDLLM_ENCRYPTION_KEY \
  -v "$(pwd)/voidllm.yaml":/etc/voidllm/voidllm.yaml:ro \
  -v voidllm_data:/data \
  ghcr.io/voidmind-io/voidllm:0.0.39-ner
```

Activate NER in `voidllm.yaml`. The helper binary and the ONNX Runtime directory are found without any setting, and with a config file the database must point into the volume:

```yaml
database:
  dsn: /data/voidllm.db
settings:
  pii:
    enabled: true
    ner:
      enabled: true
      model: distilbert-multilingual-ner-int8
```

- **Model cache.** The model is downloaded from `ghcr.io/voidmind-io/models` on the first start and cached in `/data/ner-models`, so keep the volume. The image sets `VOIDLLM_SETTINGS_PII_NER_MODEL_CACHE_DIR=/data/ner-models`, which is used when `settings.pii.ner.model_cache_dir` is empty, so this also holds with PostgreSQL. Until it is ready, `/readyz` reports `pii_detector: down`. Later starts verify the cached files and need no network.
- **Memory.** DistilBERT needs about 0.3 to 1.5 GB of RAM depending on the number of workers (set `workers` and `threads`); GLiNER about 2 to 3 GB. Plan the container limit with that on top of VoidLLM itself.
- **Health check.** The image has no shell, `wget` or `curl`, so its `HEALTHCHECK` is the exec-form `voidllm healthcheck`. Docker always runs a `--health-cmd` given on the command line through `/bin/sh`, which this image does not have.
- **Unraid and Compose users:** remove your own health check commands that use `wget` or `curl` (for example `--health-cmd "wget -qO- http://127.0.0.1:8080/healthz || exit 1"` in the Unraid extra parameters, or `healthcheck: test: [...]` in a Compose file) when you switch to the `-ner` image. They fail there and mark the container unhealthy. Use the image's own health check, or in Compose `test: ["CMD", "/usr/local/bin/voidllm", "healthcheck"]`.
- **Read-only root file system.** `docker run --read-only` works with `/data` as a volume (tested with SQLite). With PostgreSQL the helper socket directory falls back to the temporary directory, so add `--tmpfs /tmp` or set `settings.pii.ner.socket_dir` to a directory in the volume.
- **Version.** `Dockerfile.ner` takes the version only from the `VERSION` build arg and reports `dev` when it is not given; there is no default to bump. The released images are built with the release version.
- **Tags.** The tags are `<version>-ner`, `ner`, `alpha-ner`, `beta-ner` and `rc-ner`. A pre-release `X.Y.Z-alpha.N`, `-beta.N` or `-rc.N` moves the floating tag of its channel; any other pre-release identifier gets only the version tag. There is no `latest`. An alpha publishes container images only (no GitHub release, archives, checksums or SBOM files), and its `-ner` image is linux/amd64 only; beta and later publish everything, see [Supply Chain Security](../security/supply-chain.md#what-is-published-per-release). The release workflow only accepts tags of the form `v<major>.<minor>.<patch>[-<pre-release>]` and rejects those ending in `-ner`, so a tag of the default image can never equal a `-ner` tag. The `-ner` tags are set only after the image passed the ONNX Runtime check and was signed.
- **User and volume.** It runs as UID 101, GID 102 like the default image, and `/data` is created with that owner. The same rules for bind mounts apply (see Persistence).
- **GPU.** The image is CPU only. For an NVIDIA GPU, build your own image from [`examples/ner-service/Dockerfile.gpu`](../../examples/ner-service/Dockerfile.gpu), run it with `--gpus all` and set `settings.pii.ner.device: cuda` with `model: gliner-multi-pii-v1`; see [GPU](../pii-ner.md#gpu).
- **Supply chain.** The image is signed and carries an SBOM and provenance, see [Supply Chain Security](../security/supply-chain.md).
