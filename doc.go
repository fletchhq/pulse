// Package pulse records production telemetry for a Go web app: request
// latency, slow SQL, Quiver jobs, cache hit ratios, outbound HTTP calls,
// grouped exceptions, and runtime health.
//
// A Recorder takes events on the hot path without blocking: they go into a
// bounded channel, and when it is full they are dropped and counted
// (Recorder.Dropped). A background flusher folds them into one-minute,
// one-hour, and one-day rollups and writes those to a Store:
//
//	rec := pulse.New(pulse.NewMemoryStore(), pulse.WithSampleRate(0.25))
//	rec.Start(ctx)
//	defer rec.Close(context.Background())
//	rec.StartRuntimeSampler(ctx, 15*time.Second)
//	handler = pulse.HTTPMiddleware(rec)(handler)
//
// Sampling scales counts back up, so totals and rates stay estimates of
// the real traffic. Slow requests, slow queries, slow jobs, slow outbound
// calls, and exceptions are always kept, whatever the sample rate.
//
// The package depends on the standard library only. github.com/fletchhq/pulse/nock
// persists rollups in SQLite or Postgres, github.com/fletchhq/pulse/quiver
// records Quiver jobs, and github.com/fletchhq/pulse/pulsesight shows them
// in a Sight admin panel.
package pulse
