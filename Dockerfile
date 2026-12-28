# Stage 1: Build UI (arch-independent, runs on build platform)
FROM --platform=$BUILDPLATFORM node:26-alpine@sha256:5f34ae846dc28d3666d2929d94301a3cf79ca946c36f467525ee869dfb171e33 AS ui-builder
WORKDIR /app/ui
COPY ui/package.json ui/package-lock.json ./
RUN npm ci
COPY ui/ ./
RUN npm run build

# Stage 2: The packages of the runtime image. It is a stage of its own so that
# the build stage can list them in THIRD_PARTY_NOTICES.
FROM alpine:3.25@sha256:69447917796609cfd4bc55d0e4989e311549510ca3c5ee4eb768e25dce5f78bc AS runtime-base
RUN apk upgrade --no-cache \
    && apk add --no-cache ca-certificates tzdata \
    && addgroup -S -g 102 voidllm && adduser -S -u 101 -G voidllm voidllm \
    && mkdir -p /data && chown voidllm:voidllm /data

# Stage 3: Build Go binary (cross-compiles on build platform)
FROM --platform=$BUILDPLATFORM golang:1.26.12-alpine@sha256:e48d0fb2a2d1aa6959b08cc4424ac6ec0f166af3812b6beec13b56dfc401c674 AS go-builder
ARG TARGETOS
ARG TARGETARCH
RUN apk add --no-cache git
WORKDIR /app
COPY go.mod go.sum ./
RUN go mod download
COPY . .
COPY --from=ui-builder /app/ui/dist ./ui/dist
ARG VERSION=0.0.39
RUN CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} go build \
    -ldflags="-s -w -X 'github.com/voidmind-io/voidllm/internal/api/health.Version=${VERSION}'" \
    -o /voidllm ./cmd/voidllm
# The license texts of everything built into the binary, for the same target.
COPY --from=ui-builder /app/ui/node_modules ./ui/node_modules
COPY --from=runtime-base /lib/apk/db/installed /tmp/apk-installed
RUN go run ./scripts/notices -platforms "${TARGETOS}/${TARGETARCH}" -ui ui \
    -apk /tmp/apk-installed -o /THIRD_PARTY_NOTICES ./cmd/voidllm

# Stage 4: Runtime
FROM runtime-base
LABEL org.opencontainers.image.licenses="Apache-2.0 AND LicenseRef-VoidLLM-Enterprise"
COPY --from=go-builder /voidllm /usr/local/bin/voidllm
COPY LICENSE LICENSE-ENTERPRISE NOTICE /usr/share/doc/voidllm/
COPY --from=go-builder /THIRD_PARTY_NOTICES /usr/share/doc/voidllm/
VOLUME ["/data"]
ENV VOIDLLM_DATABASE_DSN=/data/voidllm.db
EXPOSE 8080 8443
USER voidllm
HEALTHCHECK --interval=30s --timeout=5s --start-period=20s --retries=3 CMD ["/usr/local/bin/voidllm", "healthcheck"]
ENTRYPOINT ["voidllm"]
