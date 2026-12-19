# Build stage: static, stripped binary. Base images are pinned by digest;
# Dependabot proposes bumps.
FROM golang:1.27.5@sha256:69a66737734b5ce5a8fd0d5f4a6f2cfa052d4c5771d9617947b0603680551deb AS builder
ARG TARGETOS
ARG TARGETARCH
WORKDIR /workspace

COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download

COPY cmd/ cmd/
COPY api/ api/
COPY internal/ internal/

RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=${TARGETOS:-linux} GOARCH=${TARGETARCH} \
    go build -trimpath -ldflags="-s -w" -o manager ./cmd

# Runtime stage: distroless static, no shell or package manager, runs as the
# nonroot user (65532). There is no Docker HEALTHCHECK on purpose: the image
# only runs inside Kubernetes, where the Deployment's liveness and readiness
# probes hit /healthz and /readyz on :8081.
FROM gcr.io/distroless/static-debian13:nonroot@sha256:8ce6dd87e9823c5b48dcfb2c8604714ccb351ce59607327bcc4957448da279b5
LABEL org.opencontainers.image.source="https://github.com/Aleem8088/preview-env-operator" \
      org.opencontainers.image.description="Kubernetes operator for short-lived pull request preview environments" \
      org.opencontainers.image.licenses="MIT"
WORKDIR /
COPY --from=builder /workspace/manager /manager
USER 65532:65532
ENTRYPOINT ["/manager"]
