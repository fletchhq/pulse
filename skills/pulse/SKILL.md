---
name: pulse
description: "Use when wiring, configuring, or debugging github.com/fletchhq/pulse telemetry collectors, stores, or the pulsesight Sight plugin."
---

# Pulse

Reference: `docs/pulse.md`. Module: `github.com/fletchhq/pulse` (single module, `CGO_ENABLED=0`, stdlib-only core).

## Wiring Rules

1. **Recorder lifecycle**
   - Create one `pulse.Recorder` via `pulse.New(store, opts...)`.
   - Call `rec.Start(ctx)` on startup and `rec.Close(ctx)` during graceful shutdown so buffered rollups flush before exit.
   - Use `WithSampleRate` for high-volume traffic; slow events (per `WithSlowThreshold`) and exceptions always bypass sampling.
   - Pass `pulsesight.WithRecorder(rec)` so `Dropped()` and `FailedFlushes()` appear in the UI. If drops occur, tune `WithBufferSize`, `WithFlushInterval`, `WithMaxKeys`, or `WithMaxEntries`.

2. **Storage**
   - Use `pulse.NewMemoryStore(...)` for dev, tests, or ephemeral setups.
   - Use `github.com/fletchhq/pulse/nock` for persistent SQLite/Postgres rollups: call `pulsenock.Migrate(ctx, db, opts...)` before `pulsenock.New(db, opts...)`.
   - Register `pulsenock.PruneJob(store)` on Quiver and schedule `pulsenock.PruneArgs` so rollup tables stay pruned.
   - Verify any custom `pulse.Store` with `pulsetest.StoreContract(t, newStore)`.

3. **Collectors and avoiding feedback loops**
   - HTTP: wrap routes with `pulse.HTTPMiddleware(rec, pulse.WithIgnorePaths(...))`. Always ignore health checks and `pulsesight.StylesheetPath` (`"/_pulse/pulse.css"`). Use `WithRoute` when custom route naming is needed.
   - SQL (Nock): attach `pulsenock.QueryObserver(rec, tablePrefix...)`. If the store uses `pulsenock.WithTablePrefix(p)`, pass the exact same prefix to `QueryObserver` so Pulse skips its own rollup tables.
   - Jobs (Quiver): attach `pulsequiver.Middleware(rec)` to workers and run `pulsequiver.SampleDepth(ctx, rec, interval, fn)` for queue depth.
   - Outbound HTTP: wrap clients with `pulse.WrapHTTPClient(rec, c)` or `pulse.NewTransport(rec, base)`.
   - Cache: use `pulse.TrackCache[V](rec, keyPrefix, get)` or `rec.RecordCache(op, keyPrefix, hit)`.
   - Exceptions: call `rec.RecordException(ctx, err, stack)` and set `WithFrameworkPackages(prefixes...)` so app frames separate cleanly from framework frames.
   - Runtime: start `rec.StartRuntimeSampler(ctx, interval)` for heap, GC, and goroutine tracking.

4. **Sight dashboard (`pulse/pulsesight`)**
   - Mount `pulsesight.StylesheetHandler()` at `pulsesight.StylesheetPath` (or the custom path passed to `WithStylesheetPath`).
   - Register `pulsesight.Plugin(store, opts...)` (`PluginID() == "pulse"`).
   - Grant `pulsesight.DefaultPermission` (`"pulse:view"`) or override with `WithPermission(perm)`.
   - Pass `WithoutDashboard()` if Sight's main overview page should not include Pulse widgets.
   - Keep any UI changes compliant with strict `@alpinejs/csp` (no inline scripts, no `eval`).
