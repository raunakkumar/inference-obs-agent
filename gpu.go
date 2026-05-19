package main

// GPUCollector collects GPU metrics via the NVML shared library.
//
// Why NVML instead of nvidia-smi:
//   nvidia-smi (fork+exec):  ~150 ms latency, ~50 MB RSS spike per call
//   NVML library call:       ~50 µs latency, zero RSS overhead
//
// go-nvml loads libnvidia-ml.so via dlopen at runtime, so the binary
// compiles on any platform; GPU metrics simply degrade gracefully when
// the driver is absent.

import (
	"fmt"
	"time"

	"github.com/NVIDIA/go-nvml/pkg/nvml"
)

// GPUCollector holds handles opened once at startup. Handle re-use
// avoids the per-call overhead of DeviceGetHandleByIndex.
type GPUCollector struct {
	devices []nvml.Device
	ids     []string // short UUID prefix used as the "gpu" label value
}

func NewGPUCollector() (*GPUCollector, error) {
	if ret := nvml.Init(); ret != nvml.SUCCESS {
		return nil, fmt.Errorf("nvml init: %s", nvml.ErrorString(ret))
	}

	count, ret := nvml.DeviceGetCount()
	if ret != nvml.SUCCESS {
		nvml.Shutdown() //nolint:errcheck
		return nil, fmt.Errorf("nvml device count: %s", nvml.ErrorString(ret))
	}

	c := &GPUCollector{
		devices: make([]nvml.Device, count),
		ids:     make([]string, count),
	}
	for i := 0; i < count; i++ {
		dev, ret := nvml.DeviceGetHandleByIndex(i)
		if ret != nvml.SUCCESS {
			nvml.Shutdown() //nolint:errcheck
			return nil, fmt.Errorf("nvml handle[%d]: %s", i, nvml.ErrorString(ret))
		}
		uuid, ret := dev.GetUUID()
		if ret != nvml.SUCCESS {
			nvml.Shutdown() //nolint:errcheck
			return nil, fmt.Errorf("nvml uuid[%d]: %s", i, nvml.ErrorString(ret))
		}
		c.devices[i] = dev
		// Trim UUID to 12 chars — still unique per host, fits in Label.Val.
		if len(uuid) > 12 {
			uuid = uuid[:12]
		}
		c.ids[i] = uuid
	}
	return c, nil
}

func (c *GPUCollector) Name() string            { return "gpu" }
func (c *GPUCollector) Interval() time.Duration { return 1 * time.Second }

func (c *GPUCollector) Collect(dst []Sample) []Sample {
	now := time.Now().UnixNano()

	for i, dev := range c.devices {
		lbl := labelStr("gpu", c.ids[i])

		// SM and memory engine utilization (%).
		if u, ret := dev.GetUtilizationRates(); ret == nvml.SUCCESS {
			dst = appendSample(dst, "gpu_utilization_sm_pct", float64(u.Gpu), Gauge, now, lbl)
			dst = appendSample(dst, "gpu_utilization_mem_pct", float64(u.Memory), Gauge, now, lbl)
		}

		// HBM / GDDR usage — critical for inference: OOM kills the serving process.
		if m, ret := dev.GetMemoryInfo(); ret == nvml.SUCCESS {
			dst = appendSample(dst, "gpu_memory_used_bytes", float64(m.Used), Gauge, now, lbl)
			dst = appendSample(dst, "gpu_memory_free_bytes", float64(m.Free), Gauge, now, lbl)
			dst = appendSample(dst, "gpu_memory_total_bytes", float64(m.Total), Gauge, now, lbl)
		}

		// Thermal — sustained throttling degrades p99 latency silently.
		if t, ret := dev.GetTemperature(nvml.TEMPERATURE_GPU); ret == nvml.SUCCESS {
			dst = appendSample(dst, "gpu_temperature_celsius", float64(t), Gauge, now, lbl)
		}

		// Power draw (NVML returns milliwatts → convert to watts).
		if p, ret := dev.GetPowerUsage(); ret == nvml.SUCCESS {
			dst = appendSample(dst, "gpu_power_watts", float64(p)/1000.0, Gauge, now, lbl)
		}

		// PCIe throughput — data-loading bottleneck for batched inference.
		// NVML returns KB/s; multiply by 1024 to get bytes/s.
		if tx, ret := dev.GetPcieThroughput(nvml.PCIE_UTIL_TX_BYTES); ret == nvml.SUCCESS {
			dst = appendSample(dst, "gpu_pcie_tx_bytes_per_sec", float64(tx)*1024, Gauge, now, lbl)
		}
		if rx, ret := dev.GetPcieThroughput(nvml.PCIE_UTIL_RX_BYTES); ret == nvml.SUCCESS {
			dst = appendSample(dst, "gpu_pcie_rx_bytes_per_sec", float64(rx)*1024, Gauge, now, lbl)
		}

		// Uncorrected ECC errors — silent source of inference result corruption.
		// Exported as a counter; alert fires when the rate goes non-zero.
		if e, ret := dev.GetTotalEccErrors(
			nvml.MEMORY_ERROR_TYPE_UNCORRECTED, nvml.AGGREGATE_ECC,
		); ret == nvml.SUCCESS {
			dst = appendSample(dst, "gpu_ecc_errors_uncorrected_total", float64(e), Counter, now, lbl)
		}
	}
	return dst
}

func (c *GPUCollector) Close() error {
	if ret := nvml.Shutdown(); ret != nvml.SUCCESS {
		return fmt.Errorf("nvml shutdown: %s", nvml.ErrorString(ret))
	}
	return nil
}
