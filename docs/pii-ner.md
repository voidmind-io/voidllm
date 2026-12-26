---
title: "NER detection helper"
description: "voidllm-ner: a separate program that finds names, organizations and locations with an ONNX model, run by VoidLLM, as a sidecar or as a central service"
section: security
order: 4
---
# NER detection helper (`voidllm-ner`)

`voidllm-ner` is a small, separate program that loads one ONNX named-entity model and answers detection requests. It is the model-based detector that sits behind the `/v1/detect` contract. It is not part of the `voidllm` binary. Name detection is **beta** in every mode.

## Three ways to run it

| Mode | Who starts the helper | How VoidLLM reaches it | License |
|---|---|---|---|
| `managed` (default) | VoidLLM, as a child process | private Unix socket | none, free in every edition |
| `sidecar` | you, next to VoidLLM (the Helm chart does it) | Unix socket in a shared directory | Enterprise |
| `remote` | you, as a central service | HTTPS | Enterprise |

`managed` is described in [Use from VoidLLM](#use-from-voidllm). `sidecar` and `remote` run the helper [as a service of its own](#as-a-service-of-its-own), which can also be used [without VoidLLM](#without-voidllm).

## What it does

- Loads a token-classification model (for example a multilingual DistilBERT NER) or a GLiNER model from a directory.
- Serves `POST /v1/detect` (detection, beta), `GET /healthz` and `GET /readyz` over a Unix socket, and as a service of its own also over TCP with TLS.
- Returns spans with UTF-8 byte offsets, a contract label and a score.

It runs inference with ONNX Runtime on the CPU, or on an [NVIDIA GPU](#gpu) when you set it up. The ONNX Runtime library is an input (the images contain it). In managed mode the model directory is an input too and the helper downloads nothing; as a service of its own it can fetch a catalog model itself.

## Security boundary

**The helper sees request text in plaintext.** It has to, because it reads the text to find entities. It therefore belongs in the same trust zone as VoidLLM: same host or pod, same operator, same access controls.

What the helper does to keep that boundary tight. This list describes the helper as VoidLLM starts it (managed mode); [what differs as a service](#what-differs-from-managed-mode) is listed further down.

- It listens only on a Unix socket, in a directory with mode `0700` owned by the user that runs it. The socket is created under umask `0177`, so it never exists with rights broader than `0600`. There is no TCP listener.
- It never takes over the socket of a running helper. Before binding it takes an exclusive `flock` on `<socket>.lock` (a file next to the socket, mode `0600`) and holds it until it exits. Only the holder may remove a leftover socket file and bind; a second helper on the same path fails with a clear error. On shutdown it removes only the socket file it created (checked by device and inode), while it still holds the lock. The lock file itself stays, because removing it would reopen the race.
- The process umask is set to `0177` once at start, before anything else runs, and the socket is checked to have mode `0600` after binding.
- Every detection request needs a bearer token. The token is required, at least 16 bytes, and compared in constant time. Prefer `-token-file`: the file is opened without following symlinks, and the open descriptor must be a regular file owned by the user that runs the helper, with mode `0600` or tighter and at most 4 KiB. The `VOIDLLM_NER_TOKEN` environment variable also works, but the process environment stays readable in `/proc/<pid>/environ` for the same user (and root), even though the helper removes the variable from its own environment after reading; so use the file where you can. The helper clears its copy of the token after hashing it.
- It never logs or stores request content. Log lines are static messages with counts (texts, bytes, spans) and latency. Panic values and inference errors are not logged.
- Core dumps are disabled (`RLIMIT_CORE=0`), so a crash does not write memory to disk.
- The helper opens no network connection of its own in managed mode. The official ONNX Runtime library it loads ships with Microsoft's telemetry switched on, so the helper sets `ORT_DISABLE_TELEMETRY=1` in its own process before the library is loaded, whatever the variable held, and does not start if it cannot; VoidLLM passes the same variable to every helper it starts, and the images set it too. The integration tests run the helper in an empty network namespace with a system call trace, without any variable that makes the runtime suppress telemetry by itself and for longer than the runtime waits before its first upload, and check that it creates no internet socket up to and including its stop.
- Pre-releases 1.0.0-alpha.1 to 1.0.0-alpha.7 with the name detection helper could contact Microsoft at start; setting `ORT_DISABLE_TELEMETRY=1` on the standalone `voidllm-ner` container (published as of alpha.7) stops that there, while the helper that VoidLLM starts itself needs a newer release.
- Those versions could also leave a random device id in `~/.cache/Microsoft/DeveloperTools/.onnxruntime/deviceid` (below `$XDG_CACHE_HOME` when that is set) of the user running the helper, which can be deleted.
- It changes into an explicit working directory (`/` by default) at start, so it does not depend on `$HOME` or the directory it was started from.
- The request size, the number of texts and the time per request are limited, and the number of requests admitted at once is capped. The time limit covers reading the body as well as the inference; a request that is not finished in time gets `504`, never a late `200`.
- On shutdown the helper waits for running requests, cancels the ones still running after the grace period, and closes the model only after every handler has returned.

`/healthz` and `/readyz` need no token, so that a supervisor can probe them. In managed mode they are reachable only through the socket.

## Use from VoidLLM

With `settings.pii.ner.enabled: true`, VoidLLM runs the helper as a child process (managed mode, no license needed) and adds the model spans to the PII rules. The details, the keys and the limits are in [PII Pseudonymization](security/pii.md#model-detection-ner-beta) and the [configuration reference](configuration.md#pii-pseudonymization). What VoidLLM does with the helper:

- It creates a private directory (mode `0700`, owned by the user running VoidLLM) for each helper start, writes a random 256 bit bearer token to a file in it (mode `0600`, created exclusively) and starts the helper with `-socket`, `-token-file`, `-model-dir` and `-kind` (plus `-onnx`, `-ort-dir`, `-workers` and `-threads` when configured, and `-device` and `-gpu-id` with `device: cuda`). The token never appears in the environment or in arguments.
- The helper gets an environment that holds `PATH` and `ORT_DISABLE_TELEMETRY=1` and nothing else (with `device: cuda` also `LD_LIBRARY_PATH`, `CUDA_VISIBLE_DEVICES`, `CUDA_DEVICE_ORDER` and `CUDA_CACHE_PATH` when they are set for VoidLLM; in both cases also `VOIDLLM_NER_STUCK_TIMEOUT` when it is set, see [A model run that hangs](#a-model-run-that-hangs)), runs in its own process group, and on Linux is killed by the kernel if VoidLLM dies. On shutdown it gets `SIGTERM`, then `SIGKILL` after 10 seconds, and its directory is removed. The helper also gets `-parent-pid` with the pid of VoidLLM and exits at its first check, and then every 2 seconds, when its parent has another id (this is what protects Unix systems other than Linux, which have no parent death signal).
- It waits for the `ready <sha256>` line and checks `GET /readyz` before it serves. The helper's standard output and error are never logged or kept. Startup errors are logged as a fixed status code (`model_load_failed`, `ort_unavailable`, `onnx_missing`, `onnx_ambiguous`, `socket_locked`, `socket_dir_invalid`, `token_invalid`, `stuck_timeout_invalid`, and with a GPU `gpu_unavailable`, `gpu_model_quantized`, `gpu_warmup_failed`).
- It probes `GET /readyz` every 10 seconds with a 5 second timeout. A helper that exits is restarted with backoff from 1 to 30 seconds; one that stops answering is marked down and restarted after three consecutive failed probes. A helper whose model hangs ends itself and is restarted the same way, logged with the reason `inference_stuck`, see [A model run that hangs](#a-model-run-that-hangs). The `/readyz` of VoidLLM reports that last known state and sends no probe.
- It asks for the configured labels that the model supports (from `/readyz`), validates every span of every response against the contract below, and fails the request on any violation.

The managed mode makes no network connection of its own. The one connection VoidLLM itself can make is the one-time download of a catalog model, described under [Models by id](#models-by-id).

## A model run that hangs

A call into the model runtime cannot be interrupted, and a helper whose model hangs still answers `/healthz` and `/readyz`. The helper therefore times every single run of its model, one batch and not a whole request. When one run takes longer than `-stuck-timeout` (`VOIDLLM_NER_STUCK_TIMEOUT`, default `3m`), it logs the code `inference_stuck` with the two durations, no content, and ends itself with exit status 1. Waiting for a free worker, loading the model and the first run on a GPU are not part of a run; preparing and decoding the texts of a request count towards its batches.

- **Who restarts it.** In managed mode VoidLLM does, with the backoff described above. As a [service of its own](#as-a-service-of-its-own), sidecar included, Kubernetes or the restart policy of the container does; the [examples](../examples/ner-service/README.md) set one. A helper you start yourself needs a supervisor.
- **Until then** requests run into their timeout and are refused. Nothing is sent without the detection that was asked for.
- **Changing the limit.** The default is several times the longest normal run: one full batch of `gliner-multi-pii-v1` on a Ryzen 9 7900X with one thread per session and all sessions busy took up to 27 s on a machine that also had other work, DistilBERT is much faster. Raise it on much slower hardware, when the log shows `inference_stuck` although the machine works. For the helper VoidLLM starts, set `VOIDLLM_NER_STUCK_TIMEOUT` in the environment of VoidLLM, which passes it on.
- **Not covered:** a process the system itself cannot end, for example when the GPU driver is blocked in the kernel. Such a process needs a restart of the machine or of the driver.

## GPU

With an NVIDIA GPU the accurate model `gliner-multi-pii-v1` answers faster than the default model on the CPU. GPU use is available in every edition: in managed mode without a license, as a service of its own with the Enterprise license the service needs anyway. Only NVIDIA on linux/amd64 is supported.

**Version.** GPU support is in VoidLLM 1.0.0 and later (1.0.0-alpha.7 for pre-releases). `Dockerfile.gpu` needs a base image of 1.0.0 or later (1.0.0-alpha.8 for pre-releases) and fails to build on an older one, whose helper does not switch off the telemetry of ONNX Runtime.

**Image.** VoidLLM publishes no GPU image. Build one with [`examples/ner-service/Dockerfile.gpu`](../examples/ner-service/Dockerfile.gpu), which adds the CUDA 12 build of ONNX Runtime and the NVIDIA libraries (CUDA runtime, cuBLAS, cuRAND, cuDNN, each checked by SHA-256) to the `voidllm:<version>-ner` or `voidllm-ner:<version>` image: about 1.8 GB to download, 2.9 GB on disk. The host needs an NVIDIA driver 525 or newer and, for containers, the NVIDIA Container Toolkit. The driver library `libcuda` comes from the host.

**Settings.** VoidLLM in managed mode:

```yaml
settings:
  pii:
    enabled: true
    ner:
      enabled: true
      device: cuda               # cpu (default) or cuda
      gpu_id: 0                  # number of the card
      model: gliner-multi-pii-v1
      timeout: 5s                # see Speed below
```

A complete file is [`voidllm.managed-gpu.yaml`](../examples/ner-service/voidllm.managed-gpu.yaml).

As a service of its own the helper takes `VOIDLLM_NER_DEVICE=cuda` and `VOIDLLM_NER_GPU_ID` (flags `-device`, `-gpu-id`) with `VOIDLLM_NER_MODEL=gliner-multi-pii-v1`. In `sidecar` and `remote` mode VoidLLM refuses `device` and `gpu_id`: they belong to the helper.

**The GPU or an error, never the CPU.** With `cuda` the helper

- checks that the card and the NVIDIA libraries can be used before a catalog model is downloaded,
- refuses a quantized (INT8) model (see *Own models* below for what is detected): it would load and then run partly on the CPU. The default model is INT8, so `cuda` needs an explicit `model`,
- runs one inference with invented text on the GPU before it reports ready,

and ends with an error when any of this fails. VoidLLM then refuses protected requests, as with any helper failure; with `model_dir` it does not start. `voidllm-ner -check-runtime -device cuda` shows why a GPU cannot be used.

**Defaults on a GPU**, for what you do not set: 1 worker (each worker holds its own copy of the model in GPU memory), at most 4 threads and 16 requests admitted at once.

**Speed** of one helper with `gliner-multi-pii-v1` on an RTX 5080, one request at a time and 8 at once (medians):

| Text per request | 1 KB | 10 KB | 50 KB |
|---|---|---|---|
| Alone | 25 ms | 85 ms | 0.4 s |
| 8 at once | 0.15 s | 0.66 s | 3.3 s |

Requests share one card and wait for each other, so the default `settings.pii.ner.timeout` of 2 s is too short for several long texts at once: 8 requests of 50 KB took 3.3 s, and VoidLLM refuses a request that exceeds the timeout. Set `timeout: 5s` with a GPU, more when more long requests arrive together (up to `1m`; the Helm value is `pii.ner.timeout`).

**Faster starts.** The CUDA driver caches compiled kernels in the home directory. The helper VoidLLM starts has none (its environment is described under [Use from VoidLLM](#use-from-voidllm)), so it compiles them at every start: about 15 s instead of 6 s on an RTX 5080. Requests are not slower. Set `CUDA_CACHE_PATH` to a writable directory that survives restarts to keep them, for example `CUDA_CACHE_PATH=/data/cuda-cache` for the images; VoidLLM passes it to the helper.

**Own models.** For a model of your own (`model_dir`) only known quantized operators are detected: those of the ONNX Runtime 1.32.0 [kernel table](https://github.com/microsoft/onnxruntime/blob/v1.32.0/docs/OperatorKernels.md) without a CUDA kernel, and `MatMulInteger`. A model with another operator that has no CUDA kernel loads and runs partly on the CPU. To check a model, run it once with `onnxruntime-gpu` in Python with `SessionOptions().enable_profiling = True`: the profile names the provider of every node. Only operators on shapes and single numbers (`Shape`, `Gather`, `Concat` and the like, with a few bytes of output) should be on `CPUExecutionProvider`.

**Limits.**

- The card needs about 3.5 GB of memory for the model, the helper about 2.5 GB of RAM. A card that also serves an LLM may not have that left.
- When the GPU fails while the helper runs, requests are refused, but `/readyz` can still report ready. A run that hangs ends the helper, see [A model run that hangs](#a-model-run-that-hangs); when runs fail with an error instead, restart the helper. A process that is blocked in the kernel by the GPU driver cannot be ended.
- AMD and Intel GPUs and arm64 with a GPU are not supported.

## As a service of its own

`voidllm-ner serve` runs the helper as its own container or process. It needs an **Enterprise license**, has its own small data directory and its own license heartbeat, and runs with or without VoidLLM. It is published as `ghcr.io/voidmind-io/voidllm-ner:<version>` (linux/amd64 and linux/arm64, plus `:latest` for stable releases and `:alpha`, `:beta` or `:rc` for the latest pre-release of that channel; the image of an alpha pre-release is linux/amd64 only), built on `gcr.io/distroless/cc-debian13` with ONNX Runtime, running as user 101, group 102, without a shell. The model is not part of the image. Use the same version as VoidLLM.

Examples (compose with and without VoidLLM, a Kubernetes Deployment) are in [`examples/ner-service`](../examples/ner-service/README.md).

### Settings

Every setting is a flag of `voidllm-ner serve` and an environment variable: `VOIDLLM_NER_` plus the flag name in upper case with underscores. A flag wins over the variable. **In a container use the variables:** the health check of the image (`voidllm-ner healthcheck`) is a second process that reads the same variables and cannot see the arguments of the server.

| Variable | Default | Meaning |
|---|---|---|
| `VOIDLLM_NER_SOCKET` | | Absolute path of the Unix socket. Its directory is created with mode `0700`; its parent must exist. Exactly one of this and `VOIDLLM_NER_LISTEN` is required |
| `VOIDLLM_NER_LISTEN` | | TCP address `host:port`. Without TLS only a loopback IP address is accepted |
| `VOIDLLM_NER_TLS_CERT`, `VOIDLLM_NER_TLS_KEY` | | PEM certificate and key. Changed files are loaded at the next handshake (cert-manager) |
| `VOIDLLM_NER_TOKEN` or `VOIDLLM_NER_TOKEN_FILE` | required | Bearer token, at least 32 characters (`openssl rand -hex 32`) |
| `VOIDLLM_LICENSE` or `VOIDLLM_NER_LICENSE_FILE` | | Enterprise license key, or a file holding it |
| `VOIDLLM_NER_DEVICE`, `VOIDLLM_NER_GPU_ID` | `cpu`, `0` | `cuda` runs the model on an NVIDIA [GPU](#gpu); the GPU number only with `cuda` |
| `VOIDLLM_NER_STUCK_TIMEOUT` | `3m` | Longest one run of the model may take before the helper ends itself, see [A model run that hangs](#a-model-run-that-hangs) |
| `VOIDLLM_NER_DATA_DIR` | `/data` | State and downloaded models |
| `VOIDLLM_NER_MODEL` | `distilbert-multilingual-ner-int8` | Catalog model id |
| `VOIDLLM_NER_REGISTRY` | `ghcr.io` | Mirror for the catalog models |
| `VOIDLLM_NER_MODEL_DIR` | | Local model directory instead of a catalog model, with `VOIDLLM_NER_ONNX`, `VOIDLLM_NER_KIND`, `VOIDLLM_NER_MODEL_NAME` and `VOIDLLM_NER_EXPECT_MODEL_SHA` |

The other flags of the [table below](#flags) (`workers`, `threads`, `max-texts`, `max-total-bytes`, `max-inflight`, `timeout`) work the same way; `workers` and `threads` follow the CPU limit of the container by default. The image sets none of these variables.

### Sidecar

The helper and VoidLLM share a directory that holds the socket, and run as the same user (the socket has mode `0600`). VoidLLM is configured with `settings.pii.ner.mode: sidecar`, `socket` and `token`, see [Helper as its own service](configuration.md#helper-as-its-own-service).

With the Helm chart:

```bash
helm upgrade --install voidllm voidllm/voidllm \
  --set pii.ner.mode=sidecar \
  --set secrets.nerToken="$(openssl rand -hex 32)" \
  --set secrets.license="<Enterprise license key>"
```

The license and the token come from the chart Secret (or `secrets.existingSecret`). The helper does not get the license from VoidLLM, so enter the key in `secrets.license` and not only in the UI. The probes of the helper use `/healthz`: without a license the pod stays ready, the UI stays reachable and requests that need PII protection are refused. See the [chart README](../chart/voidllm/README.md#name-detection-as-its-own-container).

### Remote

The helper listens with TLS, VoidLLM connects with `settings.pii.ner.mode: remote`, `url`, `token` and, for a private CA, `ca_file`. The certificate has to name the host in the URL.

### Without VoidLLM

The helper needs nothing from VoidLLM. Run it with a token and a license and call it:

```bash
curl --cacert ca.crt https://ner.example.internal:8443/v1/detect \
  -H "Authorization: Bearer $VOIDLLM_NER_TOKEN" -H 'Content-Type: application/json' \
  -d '{"texts":["Sehr geehrte Frau Schwarzkopf aus München"]}'
```

`/v1/detect` is **beta**: the [contract](#contract) can still change in a minor release.

### License

- Without a valid Enterprise license the helper starts and stays up. `/readyz` answers `503` with `license_required` and `/v1/detect` answers `403` with the same code. An expired license does the same.
- The key is verified offline. The helper also sends the daily license heartbeat, which renews the key; see [Network Egress](security/network-egress.md#connections-of-voidllm-ner-as-a-service). Without network access the key stays valid until it expires. The customer portal lists a helper under its license.
- **Replacing a key:** a license file (`VOIDLLM_NER_LICENSE_FILE`) is read again within a minute. A key in `VOIDLLM_LICENSE` needs a restart. An upgrade from Pro to Enterprise means entering the new key at the helper too, not only at VoidLLM.

### Data directory

`/data` holds the instance ID, the license key in force, the time of the last heartbeat (in `state.json`, mode `0600`) and the downloaded model. See [Removing a license](#removing-a-license). **It belongs to one helper alone:** do not mount the same volume into two. A helper that finds the directory locked waits up to 40 seconds for the one that is stopping, and then keeps its state in memory only. Without a writable volume the helper still runs, keeps the state in memory and says so in the log; a new container then downloads the model again, appears as a new helper in the portal and starts from the configured key.

### Removing a license

The helper keeps a copy of the key in force in `state.json` in its data directory, also a key it received as a renewal. **It uses that copy when no key is configured any more.** On a persistent volume the copy survives restarts, new containers and upgrades, and it is part of snapshots and backups of the volume. To remove a license from a helper, remove the configured key **and** delete `state.json` or the volume, then restart the helper. Treat the volume and its snapshots like the key itself.

### What differs from managed mode

- It listens on a Unix socket or on TCP with TLS, and does not exit with a parent process.
- The token must have at least 32 characters. Token, license and TLS files may belong to root and be reached through symlinks, as mounted Kubernetes secrets are.
- It opens connections of its own: the license server and, for a catalog model, the registry. It sends no text to either.
- `/healthz` and `/readyz` answer **without authentication** to everyone who can reach the listener. `/readyz` tells the license state and, when ready, the model id, hash and labels. Restrict who can reach the port.
- While the model is downloaded or loaded, `/readyz` answers `503` `loading`.

## Which model to choose

Both catalog models are listed under [Models by id](#models-by-id).

- **`distilbert-multilingual-ner-int8`** (default) is small, fast on a CPU and has few false positives. It can miss a surname that is also a common word, or an unusual first name with its surname.
- **`gliner-multi-pii-v1`** is for installations where a missed name matters more than a wrongly masked word. It finds more names, but it can miss some too. It is slow on a CPU for long texts and is meant for an [NVIDIA GPU](#gpu). It masks more words that are not names.

We compared the two with our own invented German and English texts, with the name rules and name lists switched on and at the default thresholds. These texts are synthetic and deliberately hard, so your numbers will differ.

| Measurement | DistilBERT | GLiNER |
|---|---|---|
| First name and surname both fully masked, 5,984 invented name combinations | 80.6 % | 99.4 % |
| Words wrongly masked as names per 1,000 words, texts written to provoke mistakes | 7.5 | 30.7 |

A wrongly masked word is put back into the answer like any other placeholder, but the model sees the placeholder instead of the word, so answers can get worse. In [text that cannot be rewritten](security/pii.md#tuning), such as object keys and signed reasoning, a hit rejects the request with `422` instead.

To switch the model:

```yaml
settings:
  pii:
    enabled: true
    ner:
      enabled: true
      model: gliner-multi-pii-v1   # default: distilbert-multilingual-ner-int8
```

Outside the [`-ner` image](#container-image) you may also need `ort_dir` (and `binary`). A model that is not cached yet is downloaded first, and until it is ready requests that need the PII filter are not sent through it. The same applies to a request that exceeds `timeout` (default 2 s), which long texts can do with GLiNER on a CPU. For a GPU also set `device: cuda`, see [GPU](#gpu). In `sidecar` and `remote` mode the helper loads the model, so set `VOIDLLM_NER_MODEL` there and the same `model` in VoidLLM. Measured speed: [DistilBERT on a CPU](security/pii.md#latency), [GLiNER on a GPU](#gpu).

**Tuning.** Raising `min_score` lowers false positives, but it applies to every type the model reports, so more organizations, places and names can be missed. `common_word_min_score` (default 0.9) must not be below `min_score`, otherwise VoidLLM does not start. Check changes on your own texts with the [Playground preview](security/pii.md#playground-preview). Words that are wrongly masked can go into `never_mask`; terms that must always be masked go into `settings.pii.gazetteer.terms` (with `settings.pii.gazetteer.enabled: true`), or into `always_mask` of an organization or team policy (Pro). See [Tuning](security/pii.md#tuning).

## Models by id

With `settings.pii.ner.model` VoidLLM resolves a model from its built-in catalog, so the helper gets a verified model directory without you assembling one:

| Id | Kind | License |
|---|---|---|
| `distilbert-multilingual-ner-int8` (default) | `tokcls`, INT8 | AFL-3.0 |
| `gliner-multi-pii-v1` | `gliner`, fp32 | Apache-2.0 |

```yaml
settings:
  pii:
    enabled: true
    ner:
      enabled: true
      model: distilbert-multilingual-ner-int8
      ort_dir: /opt/onnxruntime/lib
```

- **Download.** On first activation the model is fetched from the signed OCI artifact `ghcr.io/voidmind-io/models/<id>` by its pinned manifest digest, with the standard library HTTP client (it honors `HTTPS_PROXY` and `NO_PROXY`). Every blob is verified against its digest and against the SHA-256 and size in the catalog; file names come from the catalog only. The files go to a temporary directory in the cache and are renamed into `<cache>/<id>@sha256-<digest>/` in one step, so an aborted download leaves nothing behind.
- **Cache.** `model_cache_dir` (default: `ner-models` next to the SQLite file, else in the user cache directory, mode `0700`). The files are hashed again at every start (about 60 ms for DistilBERT, about 0.8 s for the 1.16 GB GLiNER file, warm cache); a changed, missing or extra file means the model is fetched again.
- **Until the model is ready** the helper is not started, `/readyz` reports `pii_detector: down`, and no request is sent to a destination the PII filter applies to. A destination without the filter, for example a fallback, can still receive the text unchanged; if there is none, the answer is `503`.
- **Mirror.** `registry: harbor.example.com` replaces `ghcr.io`; the repository path and digest stay the same.
- **Offline.** On a host with access run `voidllm ner pull --model <id> --dir <path>`, copy `<path>` to the offline host and set `model_cache_dir` to it. `--registry <host>` uses a mirror. The command prints the model directory and verifies it exactly as the server does.
- **Limits of the hash check.** The helper hashes the model files before and after it loads them, not the exact bytes the backend reads; this is acceptable because VoidLLM refuses cache directories with group- or world-writable ancestors.
- **Locking.** The per-entry lock that keeps two resolvers from working on the same cache entry is a no-op on non-Unix systems.
- **Custom model.** `model_dir`, `model_file` and `model_kind` still work and are exclusive with `model`. Nothing is downloaded or checked against the catalog.
- **Verify the artifact yourself:**

```bash
cosign verify \
  --certificate-identity-regexp '^https://github.com/voidmind-io/voidllm/\.github/workflows/models\.yml@' \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  ghcr.io/voidmind-io/models/<id>@sha256:<digest from internal/pii/ner/modelstore/catalog.json>
```

See [PII Pseudonymization](security/pii.md#model-detection-ner-beta) for the full description and [Supply Chain](security/supply-chain.md#ner-models) for how the artifacts are built and signed.

## Container image

The `voidllm:<version>-ner` image contains VoidLLM, the helper and ONNX Runtime, and finds both without configuration; see [Docker Deployment](deployment/docker.md#image-with-the-ner-helper--ner). You do not set `binary` or `ort_dir` there. It is meant for managed mode. The `voidllm-ner:<version>` image holds the helper alone, for [sidecar and remote](#as-a-service-of-its-own).

## Contract

`POST /v1/detect`, `Authorization: Bearer <token>`, `Content-Type: application/json`

```json
{"texts": ["Sehr geehrte Frau Schwarzkopf aus München"],
 "labels": ["PERSON", "ORG", "LOCATION", "ADDRESS"],
 "min_score": 0.5}
```

```json
{"model": "distilbert-ner@sha256:24a0b98f...",
 "spans": [{"index": 0, "start": 18, "end": 29, "type": "PERSON", "score": 0.999}]}
```

- `start` and `end` are UTF-8 byte offsets into `texts[index]`, half-open, always on character boundaries. Tokenizers sometimes report offsets inside a multi-byte character (seen with Chinese and Japanese text); the helper snaps them to character boundaries. It also grows a span that covers only part of a word to the whole word, except in scripts written without spaces between words. This applies to both model kinds. A word ends at the first character that is not a letter, digit or combining mark, so names with a hyphen or an apostrophe (`Müller-Schmidt`, `O'Brien`) are not grown across that character; when a model marks only one part, only that part is returned. This is a known limit; the tier-1 name rules cover such names.
- `labels` selects what to return. When it is empty, the helper uses `PERSON`, `ORG`, `LOCATION` and `ADDRESS`, limited to what the model supports. A label the model does not support is an error.
- `min_score` defaults to 0.5 and must be between 0 and 1. A GLiNER model decodes with a fixed floor (`-gliner-threshold`, default 0.05), so a lower `min_score` cannot return spans below that floor.
- The body limit is six times `-max-total-bytes`, because a text written entirely as `\uXXXX` escapes is six times larger in JSON; `-max-total-bytes` itself applies to the decoded text.
- Overlapping results of the same type are merged (they are duplicates from overlapping windows). Spans that only touch stay separate, so two adjacent locations are two spans. Spans of different types may overlap.
- Long texts are split into windows of at most `-chunk-tokens` tokens that overlap by `-overlap-tokens` tokens, classified separately, and merged. The overlap is a guarantee: any entity of at most `-overlap-tokens` tokens lies completely inside at least one window. To keep that true, a word longer than about `(chunk - overlap + 2) / 2` tokens is split at character boundaries (this happens for text without spaces, such as Chinese or Japanese). GLiNER chunks internally.
- The model id in every response is `<name>@sha256:<hex>`, where the hash covers every inference asset: the ONNX file (and its external weight file when there is one), the tokenizer and config files that exist in the model directory (`config.json`, `gliner_config.json`, `special_tokens_map.json`, `tokenizer.json`, `tokenizer_config.json`, sorted by name) and the decoding settings (kind, `-chunk-tokens`, `-overlap-tokens`, `-gliner-threshold`), each part length prefixed. VoidLLM keys its cache with this hash, so a changed tokenizer or label map never serves old results. `GET /readyz` returns the id, the hash, the supported labels and the device (`cpu` or `cuda`) once the model is loaded.

Every span is checked against the contract before it is sent (index in range, `0 <= start < end <= len(text)`, character boundaries, score in `[0, 1]`). A violation is an internal error, never a bad span.

Errors are JSON `{"error": "<code>"}` with a fixed code:

| Status | Code | Cause |
|---|---|---|
| 400 | `invalid_json` | The body is not exactly one valid JSON object |
| 401 | `unauthorized` | Missing or wrong bearer token |
| 403 | `license_required` | Only as a service of its own: no valid Enterprise license |
| 413 | `body_too_large`, `too_many_texts`, `texts_too_large` | A limit was exceeded |
| 422 | `texts_required`, `invalid_utf8`, `unsupported_label`, `no_labels`, `invalid_min_score` | The request is well-formed but not acceptable |
| 500 | `inference_failed`, `invalid_spans`, `internal_error` | The model failed |
| 503 | `loading` | Only as a service of its own: the model is not loaded yet |
| 503 | `busy` | The limit of admitted requests is reached; there is no queue beyond it, the answer is immediate. VoidLLM [waits and asks again](security/pii.md#busy-helper) |
| 504 | `timeout` | The request deadline passed (reading the body, waiting for a free worker, or inference) |

## Flags

These are the flags of the managed invocation (without a subcommand). `voidllm-ner serve` has its own set, see [Settings](#settings).

| Flag | Default | Meaning |
|---|---|---|
| `-socket` | required | Absolute path of the Unix socket. Its directory is created with mode `0700` if missing (its parent must exist) and must not be open to group or others |
| `-model-dir` | required | Model directory with `config.json`, `tokenizer.json` and the ONNX file |
| `-onnx` | the only `.onnx` file | ONNX file relative to the model directory (also looked up in `onnx/`) |
| `-kind` | `tokcls` | `tokcls` or `gliner` |
| `-model-name` | name of the model directory | Name in the model id |
| `-ort-dir` | `/usr/lib` (`/usr/lib/voidllm-ner/ort` in the `-ner` image, set at build time) | Directory that holds `libonnxruntime.so` |
| `-check-runtime` | off | Load the ONNX Runtime library from `-ort-dir` without a model, print `ok` and exit; `-socket` and `-model-dir` are not needed. With `-device cuda` it also checks that the GPU and cuDNN can be used |
| `-device` | `cpu` | `cpu` or `cuda` (NVIDIA [GPU](#gpu), never a fallback to the CPU) |
| `-gpu-id` | 0 | Number of the GPU, only with `-device cuda` |
| `-workers` | from CPU count; 1 on a GPU | Parallel inference sessions |
| `-threads` | from CPU count; at most 4 on a GPU | Intra-op threads per session |
| `-chunk-tokens` | 400 | Token budget per window (`tokcls`) |
| `-overlap-tokens` | 64 | Overlap between windows (`tokcls`). Must be 0 or at least 2; 1 is refused because it cannot guarantee anything |
| `-gliner-threshold` | 0.05 | GLiNER decode floor |
| `-max-texts` | 512 | Texts per request |
| `-max-total-bytes` | 4194304 | Summed text bytes per request |
| `-max-inflight` | 4 per worker; 16 with `-device cuda` | Requests admitted at once (running, or waiting for a free worker); the next one gets `503` immediately |
| `-timeout` | 30s | Deadline per request: body read, wait for a worker and inference |
| `-stuck-timeout` | `3m` | Longest one run of the model (one batch) may take before the helper ends itself, see [A model run that hangs](#a-model-run-that-hangs); also read from `VOIDLLM_NER_STUCK_TIMEOUT` |
| `-expect-model-sha` | | Model hash (the sha256 of the ready line) the loaded files must have. The helper hashes the files before and after it opens the model and refuses to start on a mismatch. VoidLLM sets it for catalog models |
| `-token-file` | | Token file (recommended); the alternative to `VOIDLLM_NER_TOKEN` |
| `-parent-pid` | parent at start | Process id of the supervisor. The helper checks at start and every 2 seconds that its parent still has this id and exits at once when it does not (no parent death signal exists outside Linux). VoidLLM passes its own pid |

Exactly one of `VOIDLLM_NER_TOKEN` and `-token-file` must be set.

When started, the helper prints `ready <sha256>` on standard output once the model is loaded and the socket is listening, and exits cleanly on `SIGINT` or `SIGTERM`, removing the socket.

### Workers and threads

Each worker is its own ONNX Runtime session with its own copy of the model weights and its own intra-op thread pool. At start the helper checks that the workers really hold distinct sessions and refuses to start otherwise. The default is `min(4, cpus/3)` workers (at least one) and `cpus/workers` threads each. Four sessions of three threads handle parallel requests better than one session of twelve threads, at the price of four copies of the model in memory. For a small INT8 model that is a few hundred megabytes; for a large model, lower `-workers`. On a GPU the default is 1 worker: more are not faster with the GLiNER model.

## Supported models

The helper loads a model directory, not a model name. It does not download models; VoidLLM does that for catalog models (see [Models by id](#models-by-id)).

- **Token classification (`-kind tokcls`)**: an ONNX export of a `*ForTokenClassification` model with `config.json` (including `id2label`) and `tokenizer.json`. Tags in BIO or BIOES form are recognized. These tags map to contract labels: `PER`/`PERSON` to `PERSON`, `ORG` to `ORG`, `LOC`/`LOCATION` to `LOCATION`, `DATE` to `DATE`, and the `private_*` tags of PII models. Tags that are not in the table are ignored. An INT8 DistilBERT multilingual NER model is the intended default.
- **GLiNER (`-kind gliner`)**: an ONNX export of a GLiNER model with `gliner_config.json` and `tokenizer.json`. The labels are given to the model as text (`person`, `organization`, `location`, `address`, `email`, `phone number`, `date`).

The model license is the model's own. Check it before you use or redistribute a model; the catalog models are attributed in the `NOTICE` file of the repository.

## Build

The helper is a separate Go module in `ner/`, so its dependencies do not touch the main module.

```bash
cd ner
CGO_ENABLED=1 go build -tags ORT -trimpath -o voidllm-ner ./cmd/voidllm-ner
```

It needs cgo and glibc. ONNX Runtime is loaded at run time from `-ort-dir`; version 1.29 or newer is needed, and the tests pin 1.32.0. Without the `ORT` tag the program builds but refuses to load a model, which is what the unit tests use.

The binary is about 56 MB (45 MB with `-ldflags "-s -w"`). Most of it is code from the model runtime library that is not used with ONNX Runtime (an embedded GPU kernel set of about 18 MB and a pure-Go inference backend); the library pulls it in unconditionally through its top-level package, so a build tag cannot remove it. Using the library's lower-level packages directly instead of its session type brings a test binary to about 23 MB, but means maintaining our own session and model lifecycle. That is not done here.

## Tests

```bash
cd ner
go vet ./... && go test -race ./...      # unit tests, no ONNX Runtime needed
```

The integration tests build and start the real binary. They need ONNX Runtime and a model:

```bash
export NER_ORT_DIR=/path/to/onnxruntime/lib
export NER_DISTIL_DIR=/path/to/distilbert-ner     # contains onnx/model_quantized.onnx
export NER_GLINER_DIR=/path/to/gliner             # optional
go test -tags ORT -count=1 -v ./integration
```

They check the contract on German, English and Chinese/Japanese text, chunking of long text, limits and authentication, that logs hold no content, the process hardening, a model-only NAME recall figure on the synthetic evaluation corpus, a 1 KB latency bound, and that the helper creates no internet socket inside an empty network namespace (needs `unshare` and `strace`). Without the environment variables the tests are skipped; with `NER_REQUIRE=1` a missing prerequisite fails instead. The GLiNER test is the exception: GLiNER models are over a gigabyte, so CI does not download one and that test skips unless `NER_GLINER_DIR` is set (a local run). The integration tests start the helper with a minimal environment (no inherited variables such as CI tokens).

## Running in a minimal container

The helper runs in `gcr.io/distroless/cc-debian13` with a read-only root file system and no network. Mount the binary, the ONNX Runtime library directory and the model read-only, and share the socket directory with the process that talks to it:

```bash
docker run --rm --read-only --network none --cap-drop ALL \
  --user "$(id -u):$(id -g)" \
  -e VOIDLLM_NER_TOKEN="$TOKEN" \
  -v "$SOCKDIR:/run/ner" -v "$ORT_LIB:/ort:ro" -v "$MODEL:/model:ro" \
  -v "$PWD/voidllm-ner:/voidllm-ner:ro" \
  gcr.io/distroless/cc-debian13:nonroot \
  /voidllm-ner -socket /run/ner/s.sock -model-dir /model -onnx model_quantized.onnx -ort-dir /ort
```

`$SOCKDIR` must be a directory with mode `0700` owned by that user.
