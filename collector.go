package main

import "time"

// MetricKind distinguishes point-in-time readings from monotonically
// increasing counters. The exporter maps these to OTLP Gauge / Sum.
type MetricKind uint8

const (
	Gauge   MetricKind = iota
	Counter            // raw monotonic value; backend computes rate
)

// Label is a single key=value tag stored inline — no heap allocation.
type Label struct {
	Key [16]byte
	Val [32]byte
}

// Sample is the atomic unit flowing through the pipeline.
// All fields are fixed-size so the ring buffer has a deterministic
// memory ceiling and no per-sample allocation occurs.
type Sample struct {
	Name      [48]byte   // e.g. "gpu_ecc_errors_uncorrected_total"
	Value     float64
	Timestamp int64      // Unix nanoseconds
	Kind      MetricKind
	LabelN    uint8      // populated slots in Labels (max 2)
	Labels    [2]Label   // gpu=<uuid>, host=<hostname>
}

// Collector is implemented by each metric source.
// Collect is called by the Agent on the registered ticker — it must be
// non-blocking and must not retain dst after returning.
type Collector interface {
	Name() string
	Interval() time.Duration
	Collect(dst []Sample) []Sample
	Close() error
}

// appendSample appends one Sample to dst without allocating.
// It is the only path through which samples enter the pipeline.
func appendSample(dst []Sample, name string, val float64,
	kind MetricKind, ts int64, labels ...Label) []Sample {

	var s Sample
	copy(s.Name[:], name)
	s.Value = val
	s.Kind = kind
	s.Timestamp = ts
	s.LabelN = uint8(copy(s.Labels[:], labels))
	return append(dst, s)
}

// labelStr constructs a Label from two plain strings.
func labelStr(k, v string) Label {
	var l Label
	copy(l.Key[:], k)
	copy(l.Val[:], v)
	return l
}
