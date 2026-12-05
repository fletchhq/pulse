// Package quiver records Quiver jobs with a Pulse recorder.
//
//	q.Use(pulsequiver.Middleware(rec))
package quiver

import (
	"context"
	"time"

	fquiver "github.com/fletchhq/fletch/quiver"
	"github.com/fletchhq/pulse"
)

// Middleware records every job run: its queue, kind, duration, and
// whether it failed. A panic is recorded as a failed run and an exception,
// then re-raised for the queue to handle.
func Middleware(rec *pulse.Recorder) fquiver.Middleware {
	return func(next fquiver.HandlerFunc) fquiver.HandlerFunc {
		return func(ctx context.Context, job *fquiver.RawJob) (err error) {
			start := time.Now()
			defer func() {
				if v := recover(); v != nil {
					perr := &pulse.PanicError{Value: v}
					rec.RecordException(ctx, perr, nil)
					rec.RecordJob(job.Queue, job.Kind, time.Since(start), perr)
					panic(v)
				}
				rec.RecordJob(job.Queue, job.Kind, time.Since(start), err)
			}()
			return next(ctx, job)
		}
	}
}

// SampleDepth records the depth of each queue that depth returns every
// interval (default 15s) until ctx is done.
func SampleDepth(ctx context.Context, rec *pulse.Recorder, interval time.Duration, depth func(context.Context) (map[string]int64, error)) {
	if interval <= 0 {
		interval = 15 * time.Second
	}
	sample := func() {
		m, err := depth(ctx)
		if err != nil {
			return
		}
		for q, n := range m {
			rec.RecordQueueDepth(q, n)
		}
	}
	sample()
	go func() {
		t := time.NewTicker(interval)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				sample()
			}
		}
	}()
}
