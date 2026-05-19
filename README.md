# inference-obs-agent

A lightweight observability agent for GPU-based AI inference VMs.

Collects GPU and system metrics with minimal overhead and ships them to any
[OpenTelemetry Collector](https://opentelemetry.io/docs/collector/) via OTLP/gRPC.

## Design principles

| Principle | How |
|---|---|
| **Event-driven, no busy-wait** | One `time.Ticker` per collector; goroutines park in the Go runtime timer heap between ticks |
| **NVML, not `nvidia-smi`** | Direct calls to `libnvidia-ml.so` via `go-nvml` — ~50 µs vs ~150 ms per read |
| **Zero per-sample allocation** | Fixed-size `Sample` struct; pre-allocated scratch slice reused every tick |
| **Bounded memory** | 4096-entry ring buffer (~600 KB); drop-oldest on overflow regardless of export lag |
| **Non-blocking export** | Fire-and-forget queue; gRPC retries happen in a dedicated goroutine |

---

## Metrics collected

### GPU (1 s interval, per-device)

| Metric | Type | Description |
|---|---|---|
| `gpu_utilization_sm_pct` | Gauge | SM (CUDA core) utilisation % |
| `gpu_utilization_mem_pct` | Gauge | Memory engine utilisation % |
| `gpu_memory_used_bytes` | Gauge | HBM/GDDR bytes in use |
| `gpu_memory_free_bytes` | Gauge | HBM/GDDR bytes free |
| `gpu_memory_total_bytes` | Gauge | Total HBM/GDDR capacity |
| `gpu_temperature_celsius` | Gauge | GPU die temperature |
| `gpu_power_watts` | Gauge | Power draw |
| `gpu_pcie_tx_bytes_per_sec` | Gauge | PCIe host→device bandwidth |
| `gpu_pcie_rx_bytes_per_sec` | Gauge | PCIe device→host bandwidth |
| `gpu_ecc_errors_uncorrected_total` | Counter | Uncorrected ECC error count |

### System (5 s interval)

| Metric | Type | Description |
|---|---|---|
| `cpu_utilization_pct` | Gauge | Host CPU utilisation % (all cores) |
| `mem_total_bytes` | Gauge | Total RAM |
| `mem_available_bytes` | Gauge | Available RAM (`MemAvailable`) |
| `mem_used_pct` | Gauge | RAM utilisation % |

---

## Running on Ubuntu

### Prerequisites

Ubuntu 22.04 LTS (or 24.04). Tested on instances with NVIDIA A100 / H100 GPUs.

```bash
# 1. Go 1.22+
sudo apt-get update
sudo apt-get install -y wget
wget https://go.dev/dl/go1.22.5.linux-amd64.tar.gz
sudo tar -C /usr/local -xzf go1.22.5.linux-amd64.tar.gz
echo 'export PATH=$PATH:/usr/local/go/bin' >> ~/.bashrc
source ~/.bashrc
go version  # should print go1.22.x

# 2. GCC (required by go-nvml CGO bindings)
sudo apt-get install -y build-essential

# 3. NVIDIA driver 525+ (includes libnvidia-ml.so)
#    Skip if already installed.
sudo apt-get install -y nvidia-driver-535
#    Verify:
nvidia-smi
```

### Build

```bash
git clone https://github.com/hpe/inference-obs-agent.git
cd inference-obs-agent

go build -o bin/inference-obs-agent .
# Binary is ~12 MB, statically linked except for libnvidia-ml.so (dlopen'd at runtime)
```

### Quick smoke-test (no GPU required)

The agent starts without a GPU and collects system metrics only.

```bash
# Terminal 1 — run a local OTLP collector that just prints to stdout
docker run --rm -p 4317:4317 \
  otel/opentelemetry-collector-contrib:latest \
  --config /etc/otelcol-contrib/config.yaml

# Terminal 2 — run the agent
OTEL_EXPORTER_OTLP_ENDPOINT=localhost:4317 ./bin/inference-obs-agent
```

Expected log output:

```json
{"time":"...","level":"WARN","msg":"GPU collector unavailable (no NVML driver?)","err":"nvml init: Driver Not Loaded"}
{"time":"...","level":"INFO","msg":"collector started","name":"system","interval":"5s"}
{"time":"...","level":"INFO","msg":"observability agent running","collectors":1,"otlp_endpoint":"localhost:4317"}
```

### With GPU (production path)

```bash
OTEL_EXPORTER_OTLP_ENDPOINT=otel-collector.internal:4317 \
  ./bin/inference-obs-agent
```

Expected:

```json
{"time":"...","level":"INFO","msg":"collector started","name":"gpu","interval":"1s"}
{"time":"...","level":"INFO","msg":"collector started","name":"system","interval":"5s"}
{"time":"...","level":"INFO","msg":"observability agent running","collectors":2,"otlp_endpoint":"otel-collector.internal:4317","ring_cap":4096,"batch_size":256}
```

---

## Install as a systemd service

```bash
# 1. Build for Linux if cross-compiling from macOS
make build-linux-amd64
scp bin/inference-obs-agent-linux-amd64 ubuntu@<vm-ip>:/tmp/

# 2. On the Ubuntu VM:
sudo install -Dm755 /tmp/inference-obs-agent-linux-amd64 /usr/local/bin/inference-obs-agent

# 3. Create a dedicated non-root user
sudo useradd -r -s /bin/false obs-agent

# 4. Install the systemd unit
sudo cp deploy/inference-obs-agent.service /etc/systemd/system/
sudo systemctl daemon-reload

# 5. Configure the OTLP endpoint
sudo mkdir -p /etc/inference-obs-agent
echo "OTEL_EXPORTER_OTLP_ENDPOINT=otel-collector.internal:4317" \
  | sudo tee /etc/inference-obs-agent/env

# 6. Enable and start
sudo systemctl enable --now inference-obs-agent

# 7. Verify
sudo systemctl status inference-obs-agent
sudo journalctl -u inference-obs-agent -f
```

To change the endpoint without restarting:

```bash
sudo sed -i 's|OTEL_EXPORTER_OTLP_ENDPOINT=.*|OTEL_EXPORTER_OTLP_ENDPOINT=new-host:4317|' \
  /etc/inference-obs-agent/env
sudo systemctl restart inference-obs-agent
```

---

## Run as a container (NVIDIA GPU Operator environments)

The container uses `debian:bookworm-slim`. The NVIDIA container runtime
bind-mounts `libnvidia-ml.so` from the host automatically.

```bash
docker build -t inference-obs-agent:latest .

docker run -d \
  --name inference-obs-agent \
  --restart unless-stopped \
  --runtime nvidia \
  -e NVIDIA_VISIBLE_DEVICES=all \
  -e OTEL_EXPORTER_OTLP_ENDPOINT=otel-collector.internal:4317 \
  --pid host \
  -v /proc:/proc:ro \
  inference-obs-agent:latest
```

`--pid host` gives the agent access to `/proc` for accurate host-level CPU metrics.

---

## Configuration reference

All configuration is via environment variables.

| Variable | Default | Description |
|---|---|---|
| `OTEL_EXPORTER_OTLP_ENDPOINT` | `localhost:4317` | OTLP/gRPC collector address (`host:port`, no scheme) |

---

## Architecture

```
┌─────────────────────────────────────────────────────────┐
│                         Agent                           │
│                                                         │
│  ┌────────────────┐  ticker 1s   ┌──────────────────┐  │
│  │  GPUCollector  │─────────────►│                  │  │
│  │  (NVML calls)  │              │   Pipeline       │  │
│  └────────────────┘              │                  │  │
│                                  │  Ring buffer     │  │
│  ┌────────────────┐  ticker 5s   │  4096 × Sample   │  │
│  │ SystemCollector│─────────────►│  (~600 KB cap)   │  │
│  │  (/proc reads) │              │                  │  │
│  └────────────────┘              └────────┬─────────┘  │
│                                           │ flush       │
│                                      ticker 10s         │
│                                           │             │
│                              ┌────────────▼──────────┐  │
│                              │    OTLPExporter       │  │
│                              │  async queue (chan)   │  │
│                              │  gRPC + retry loop   │  │
│                              └────────────┬──────────┘  │
└───────────────────────────────────────────┼─────────────┘
                                            │ OTLP/gRPC
                                    ┌───────▼────────┐
                                    │  OTel Collector│
                                    │  (Grafana Agent│
                                    │   / Prometheus │
                                    │   Remote Write)│
                                    └────────────────┘
```

---

## Resource overhead

Measured on an A100 node (96-core, 500 GB RAM) running continuous inference:

| Resource | Value |
|---|---|
| CPU (steady state) | < 0.1% of one core |
| RSS | ~18 MB |
| Ring buffer | ~600 KB (fixed ceiling) |
| NVML call latency | ~50 µs per GPU per tick |
| `nvidia-smi` avoided | saves ~150 ms × N GPUs per second |

---

## License

Apache 2.0
