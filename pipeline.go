package main

// Pipeline: ring buffer + export batcher.
//
// Design goals:
//   1. Hard memory ceiling — the ring holds at most RingCap samples
//      regardless of how long the exporter is stalled.
//   2. Drop-oldest overflow — under export lag we keep the most recent
//      samples, never the oldest. Recency matters more than completeness
//      for GPU inference observability.
//   3. Non-blocking Ingest — collectors are never slowed by the exporter.
//   4. Zero alloc per flush — the batch slice is pre-allocated and reused.
//
// Memory: 4096 × sizeof(Sample) ≈ 600 KB — negligible on a GPU VM.

import "sync"

const (
	// RingCap must be a power of two so slot = index & ringMask.
	RingCap  = 1 << 12 // 4096
	ringMask = RingCap - 1

	// BatchSize controls how many samples are handed to the exporter
	// per flush call. Larger = better compression; smaller = lower tail latency.
	BatchSize = 256
)

// Ring is a mutex-protected circular buffer.
// A sync.Mutex is used instead of atomics: the critical section is two
// integer increments — contention is negligible compared to NVML call cost.
type Ring struct {
	mu    sync.Mutex
	buf   [RingCap]Sample
	write uint64 // monotonically increasing; slot index = write & ringMask
	read  uint64 // monotonically increasing; slot index = read  & ringMask
}

// Push writes s into the ring.
// If the ring is full, the oldest unread sample is silently evicted.
func (r *Ring) Push(s Sample) {
	r.mu.Lock()
	if r.write-r.read == RingCap {
		r.read++ // evict oldest
	}
	r.buf[r.write&ringMask] = s
	r.write++
	r.mu.Unlock()
}

// Drain copies up to BatchSize samples into dst and advances the read
// cursor. Returns the number of samples copied.
func (r *Ring) Drain(dst []Sample) int {
	r.mu.Lock()
	n := int(r.write - r.read)
	if n > BatchSize {
		n = BatchSize
	}
	for i := 0; i < n; i++ {
		dst[i] = r.buf[(r.read+uint64(i))&ringMask]
	}
	r.read += uint64(n)
	r.mu.Unlock()
	return n
}

// Len returns the number of samples currently in the ring.
func (r *Ring) Len() int {
	r.mu.Lock()
	n := int(r.write - r.read)
	r.mu.Unlock()
	return n
}

// Pipeline owns the ring and drives the export cycle.
type Pipeline struct {
	ring     Ring
	exporter Exporter
	batch    [BatchSize]Sample // pre-allocated; reused every flush
}

func NewPipeline(exp Exporter) *Pipeline {
	return &Pipeline{exporter: exp}
}

// Ingest queues samples produced by a collector. Non-blocking.
func (p *Pipeline) Ingest(samples []Sample) {
	for _, s := range samples {
		p.ring.Push(s)
	}
}

// flush drains the entire ring in BatchSize chunks and ships each chunk
// to the exporter. Called by the export ticker in agent.go.
func (p *Pipeline) flush() {
	for {
		n := p.ring.Drain(p.batch[:])
		if n == 0 {
			return
		}
		p.exporter.Export(p.batch[:n])
	}
}
