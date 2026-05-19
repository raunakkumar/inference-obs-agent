package main

// OTLPExporter ships metric batches to an OpenTelemetry Collector over gRPC.
//
// Export() is fire-and-forget: it copies the batch into a buffered channel
// and returns immediately. The pipeline flush timer is never stalled by
// network latency, TLS handshakes, or downstream backpressure.
//
// A single background goroutine owns the gRPC connection and handles
// retries with exponential backoff up to 30 s. If the retry queue fills
// (16 pending batches) the excess is dropped with a log warning — the ring
// buffer's drop-oldest policy ensures we still have the most recent data.

import (
	"context"
	"log/slog"
	"strings"
	"time"

	collectorv1 "go.opentelemetry.io/proto/otlp/collector/metrics/v1"
	commonv1 "go.opentelemetry.io/proto/otlp/common/v1"
	metricsv1 "go.opentelemetry.io/proto/otlp/metrics/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
)

// Exporter is the interface the Pipeline ships batches to.
type Exporter interface {
	Export(samples []Sample)
	Close() error
}

// OTLPExporter implements Exporter over gRPC / OTLP.
type OTLPExporter struct {
	client collectorv1.MetricsServiceClient
	conn   *grpc.ClientConn
	queue  chan []Sample // buffered async queue
	done   chan struct{}
}

func NewOTLPExporter(endpoint string) (*OTLPExporter, error) {
	conn, err := grpc.NewClient(endpoint,
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	)
	if err != nil {
		return nil, err
	}
	e := &OTLPExporter{
		client: collectorv1.NewMetricsServiceClient(conn),
		conn:   conn,
		queue:  make(chan []Sample, 16),
		done:   make(chan struct{}),
	}
	go e.exportLoop()
	return e, nil
}

// Export copies samples and enqueues them for async delivery.
// Returns immediately; never blocks the caller.
func (e *OTLPExporter) Export(samples []Sample) {
	cp := make([]Sample, len(samples))
	copy(cp, samples)
	select {
	case e.queue <- cp:
	default:
		slog.Warn("exporter queue full; dropping batch", "size", len(samples))
	}
}

// exportLoop is the single goroutine that owns the gRPC connection and
// performs retries. Exponential backoff resets on every successful export.
func (e *OTLPExporter) exportLoop() {
	backoff := time.Second
	for {
		select {
		case <-e.done:
			return
		case batch := <-e.queue:
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			_, err := e.client.Export(ctx, samplesToOTLP(batch))
			cancel()
			if err != nil {
				slog.Error("export failed", "err", err, "retry_in", backoff)
				time.Sleep(backoff)
				if backoff < 30*time.Second {
					backoff *= 2
				}
				// Re-queue once; drop silently if queue is full.
				select {
				case e.queue <- batch:
				default:
				}
			} else {
				backoff = time.Second // reset on success
			}
		}
	}
}

func (e *OTLPExporter) Close() error {
	close(e.done)
	return e.conn.Close()
}

// samplesToOTLP converts our internal Sample slice to an OTLP
// ExportMetricsServiceRequest. Samples with the same name are grouped
// into a single Metric so the collector sees well-formed time-series.
func samplesToOTLP(samples []Sample) *collectorv1.ExportMetricsServiceRequest {
	type group struct {
		points []*metricsv1.NumberDataPoint
		kind   MetricKind
	}
	byName := make(map[string]*group, len(samples))

	for i := range samples {
		s := &samples[i]
		name := strings.TrimRight(string(s.Name[:]), "\x00")

		g, ok := byName[name]
		if !ok {
			g = &group{kind: s.Kind}
			byName[name] = g
		}

		// Build OTLP attributes from inline labels.
		attrs := make([]*commonv1.KeyValue, s.LabelN)
		for j := 0; j < int(s.LabelN); j++ {
			k := strings.TrimRight(string(s.Labels[j].Key[:]), "\x00")
			v := strings.TrimRight(string(s.Labels[j].Val[:]), "\x00")
			attrs[j] = &commonv1.KeyValue{
				Key: k,
				Value: &commonv1.AnyValue{
					Value: &commonv1.AnyValue_StringValue{StringValue: v},
				},
			}
		}

		g.points = append(g.points, &metricsv1.NumberDataPoint{
			Attributes:   attrs,
			TimeUnixNano: uint64(s.Timestamp),
			Value:        &metricsv1.NumberDataPoint_AsDouble{AsDouble: s.Value},
		})
	}

	metrics := make([]*metricsv1.Metric, 0, len(byName))
	for name, g := range byName {
		m := &metricsv1.Metric{Name: name}
		if g.kind == Counter {
			// Counters → OTLP Sum (monotonic, cumulative).
			// The backend computes rate() — the agent never does arithmetic.
			m.Data = &metricsv1.Metric_Sum{Sum: &metricsv1.Sum{
				DataPoints:             g.points,
				AggregationTemporality: metricsv1.AggregationTemporality_AGGREGATION_TEMPORALITY_CUMULATIVE,
				IsMonotonic:            true,
			}}
		} else {
			m.Data = &metricsv1.Metric_Gauge{
				Gauge: &metricsv1.Gauge{DataPoints: g.points},
			}
		}
		metrics = append(metrics, m)
	}

	return &collectorv1.ExportMetricsServiceRequest{
		ResourceMetrics: []*metricsv1.ResourceMetrics{{
			ScopeMetrics: []*metricsv1.ScopeMetrics{{
				Metrics: metrics,
			}},
		}},
	}
}
