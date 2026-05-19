package main

import (
	"context"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
)

func main() {
	// Structured JSON logs — parseable by Fluent Bit / Vector without a parser rule.
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{
		Level: slog.LevelInfo,
	})))

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()

	endpoint := os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT")
	if endpoint == "" {
		endpoint = "localhost:4317"
	}

	exp, err := NewOTLPExporter(endpoint)
	if err != nil {
		slog.Error("exporter init failed", "err", err)
		os.Exit(1)
	}
	defer exp.Close()

	pipeline := NewPipeline(exp)

	var collectors []Collector

	gpuC, err := NewGPUCollector()
	if err != nil {
		// Non-fatal: VMs without a GPU driver still collect system metrics.
		slog.Warn("GPU collector unavailable (no NVML driver?)", "err", err)
	} else {
		collectors = append(collectors, gpuC)
	}

	sysC, err := NewSystemCollector()
	if err != nil {
		slog.Error("system collector failed", "err", err)
		os.Exit(1)
	}
	collectors = append(collectors, sysC)

	a := NewAgent(collectors, pipeline)
	a.Start(ctx)

	slog.Info("observability agent running",
		"collectors", len(collectors),
		"otlp_endpoint", endpoint,
		"ring_cap", RingCap,
		"batch_size", BatchSize,
	)

	<-ctx.Done()
	slog.Info("signal received; shutting down")
	a.Stop()
	slog.Info("agent stopped")
}
