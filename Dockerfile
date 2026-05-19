# ── Stage 1: build ────────────────────────────────────────────────────────────
FROM golang:1.22-bookworm AS builder

WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download

COPY . .
RUN CGO_ENABLED=1 GOOS=linux go build \
      -ldflags "-s -w" \
      -o /inference-obs-agent .

# ── Stage 2: minimal runtime ──────────────────────────────────────────────────
# Uses Debian slim so libnvidia-ml.so (bind-mounted from the host by the
# NVIDIA container runtime) can be loaded via dlopen at startup.
FROM debian:bookworm-slim

RUN apt-get update && apt-get install -y --no-install-recommends \
      ca-certificates \
    && rm -rf /var/lib/apt/lists/*

COPY --from=builder /inference-obs-agent /usr/local/bin/inference-obs-agent

# Non-root user.
RUN useradd -r -s /bin/false obs-agent
USER obs-agent

ENV OTEL_EXPORTER_OTLP_ENDPOINT=localhost:4317

ENTRYPOINT ["/usr/local/bin/inference-obs-agent"]
