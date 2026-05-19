package main

// Agent orchestrates collectors and the pipeline export timer.
//
// Timer design — why one goroutine per collector instead of a shared loop:
//
//   BAD (shared sleep loop):
//     while true { sleep(GCD); for each collector { if due { collect() } } }
//     → one goroutine wakes on every GCD tick regardless of which collector
//       is due; scheduling jitter accumulates; collectors interfere.
//
//   GOOD (per-collector ticker):
//     for each collector { go func() { for { <-ticker.C; collect() } }() }
//     → the Go runtime parks each goroutine in the timer heap; it is woken
//       only when its own deadline fires; zero CPU between ticks.
//
// The export goroutine follows the same pattern: one ticker, one goroutine,
// no sleep loop.

import (
	"context"
	"log/slog"
	"time"
)

type Agent struct {
	collectors []Collector
	pipeline   *Pipeline
}

func NewAgent(collectors []Collector, pipeline *Pipeline) *Agent {
	return &Agent{collectors: collectors, pipeline: pipeline}
}

// Start launches all collector goroutines and the export goroutine.
// It returns immediately; all work happens in the background.
func (a *Agent) Start(ctx context.Context) {
	for _, c := range a.collectors {
		c := c // capture loop variable
		go func() {
			ticker := time.NewTicker(c.Interval())
			defer ticker.Stop()
			slog.Info("collector started", "name", c.Name(), "interval", c.Interval())

			// Pre-allocate scratch so Collect() never triggers GC on the hot path.
			scratch := make([]Sample, 0, 32)
			for {
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
					scratch = scratch[:0]
					scratch = c.Collect(scratch)
					if len(scratch) > 0 {
						a.pipeline.Ingest(scratch)
					}
				}
			}
		}()
	}

	// Export goroutine: drain the ring every 10 s.
	// Interval is independent of collection intervals — decoupled by design.
	go func() {
		ticker := time.NewTicker(10 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				a.pipeline.flush() // best-effort final drain before exit
				return
			case <-ticker.C:
				a.pipeline.flush()
			}
		}
	}()
}

// Stop closes all collectors gracefully. Call after the context is cancelled.
func (a *Agent) Stop() {
	for _, c := range a.collectors {
		if err := c.Close(); err != nil {
			slog.Error("collector close error", "name", c.Name(), "err", err)
		}
	}
}
