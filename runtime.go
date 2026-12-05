package pulse

import (
	"context"
	"runtime"
	"time"
)

// StartRuntimeSampler records the Runtime gauges every interval (default
// 15s) until ctx is done: HeapAlloc, HeapInuse, Sys, Goroutines, the
// latest GC pause in nanoseconds (GCPause), and the GC count (NumGC). It
// samples once right away.
func (r *Recorder) StartRuntimeSampler(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = 15 * time.Second
	}
	r.SampleRuntime()
	go func() {
		t := time.NewTicker(interval)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				r.SampleRuntime()
			}
		}
	}()
}

// SampleRuntime records the Runtime gauges once.
func (r *Recorder) SampleRuntime() {
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	r.gauge(Runtime, HeapAlloc, clampInt64(m.HeapAlloc))
	r.gauge(Runtime, HeapInuse, clampInt64(m.HeapInuse))
	r.gauge(Runtime, Sys, clampInt64(m.Sys))
	r.gauge(Runtime, Goroutines, int64(runtime.NumGoroutine()))
	var pause uint64
	if m.NumGC > 0 {
		pause = m.PauseNs[(m.NumGC+255)%256]
	}
	r.gauge(Runtime, GCPause, clampInt64(pause))
	r.gauge(Runtime, NumGC, int64(m.NumGC))
}

func clampInt64(v uint64) int64 {
	if v > 1<<63-1 {
		return 1<<63 - 1
	}
	return int64(v)
}
