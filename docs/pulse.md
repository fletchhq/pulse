# Pulse

`github.com/fletchhq/pulse` is an opt-in production telemetry and health dashboard for Go and Fletch applications, built in the spirit of Laravel Pulse and mounted as a `sight.Plugin`. Everything lives in a single `CGO_ENABLED=0` Go module with a stdlib-only core.

## Packages

| Package | Dependencies | What it provides |
| --- | --- | --- |
| `github.com/fletchhq/pulse` | stdlib only | `Recorder`, HTTP/SQL/job/cache/outbound/exception/runtime collectors, `Store`, `MemoryStore`, 16-bin `Histogram`, time windows, `LoadOverview`. |
| `github.com/fletchhq/pulse/nock` | `fletch/nock` (no DB drivers) | SQLite and Postgres rollup store (`New`, `Migrate`), `QueryObserver`, and Quiver retention pruning (`PruneJob`, `PruneArgs`). |
| `github.com/fletchhq/pulse/quiver` | `fletch/quiver` | Job middleware (`Middleware`) and queue-depth sampler (`SampleDepth`). |
| `github.com/fletchhq/pulse/pulsesight` | `sight` | `sight.Plugin` (`PluginID() == "pulse"`), ProGrade Crest UI views, overview widgets, and stylesheet handler. |
| `github.com/fletchhq/pulse/pulsetest` | stdlib only | `StoreContract(t, newStore)` reusable contract test suite for custom `Store` backends. |
| `examples/demo` | local module | Runnable Sight + Pulse server with synthetic traffic. |

Adding `github.com/fletchhq/pulse` to a Fletch app's `go.mod` enables `fletch ax sync` and `fletch docs` to discover `docs/pulse.md` and `skills/pulse/SKILL.md` automatically.

## Recorder and Lifecycle

Create a `Recorder` with `pulse.New(store, opts...)`. Recording methods write into a bounded, non-blocking buffer so telemetry never blocks a request or worker goroutine.

- `rec.Start(ctx)` starts the background flusher loop.
- `rec.Flush(ctx)` flushes buffered events on demand.
- `rec.Close(ctx)` stops intake and flushes buffered events on shutdown.
- `rec.Dropped()` returns the atomic count of events dropped because the buffer was full.
- `rec.FailedFlushes()` returns the atomic count of failed store flush attempts.

### Recorder Options

| Option | Purpose |
| --- | --- |
| `WithSampleRate(r float64)` | Sample normal events at rate `r`. Slow events and exceptions bypass sampling. |
| `WithBufferSize(n)` | Set the bounded ingestion buffer capacity. |
| `WithFlushInterval(d)` | Set how often the background flusher writes to the `Store`. |
| `WithSlowThreshold(m Metric, d)` | Set the duration threshold that marks an event for metric `m` as slow. |
| `WithMaxKeys(n)` | Bound the number of distinct rollup keys retained per flush window. |
| `WithMaxEntries(n)` | Bound slow/detail entries retained. |
| `WithFrameworkPackages(prefixes...)` | Mark package prefixes as framework frames when grouping exception stack traces. |
| `WithClock(now)` | Override the clock for deterministic tests. |
| `WithLogger(l)` | Supply a logger for flush and background errors. |

## Collectors

### HTTP Requests

Wrap your router or handler with `pulse.HTTPMiddleware`:

```go
handler := pulse.HTTPMiddleware(
	rec,
	pulse.WithIgnorePaths("/healthz", "/readyz", pulsesight.StylesheetPath),
)
```

- `WithIgnorePaths(paths...)` skips telemetry for health probes, static assets, and Pulse's own stylesheet.
- `WithRoute(fn)` customizes how requests map to route templates.
- `DefaultRoute` and `NormalizePath` provide the default route naming and path normalization behavior.
- `rec.RecordRequest(route, status, d, detail)` records requests manually when middleware is not used.

### SQL Queries

With `fletch/nock`, attach `pulsenock.QueryObserver(rec, tablePrefix...)` to your Nock database. It returns a `fnock.QueryObserver` that skips Pulse's own rollup tables so recording queries never triggers a feedback loop.

If you customize the table prefix on the store with `pulsenock.WithTablePrefix(p)`, pass the same prefix to `pulsenock.QueryObserver(rec, p)`.

For manual query instrumentation outside Nock, call `rec.RecordQuery(ctx, sql, d, err)`. Use `pulse.Fingerprint(sql)` to normalize raw SQL statements into grouped query fingerprints.

### Quiver Jobs and Queues

Import `github.com/fletchhq/pulse/quiver` (aliased as `pulsequiver` when needed alongside `fletch/quiver`):

- `pulsequiver.Middleware(rec)` returns a `fquiver.Middleware` that records job duration and failures.
- `pulsequiver.SampleDepth(ctx, rec, interval, fn)` periodically records queue depth on a background loop.
- Manual recording is available via `rec.RecordJob(queue, kind, d, err)` and `rec.RecordQueueDepth(queue, depth)`.

### Cache

- `rec.RecordCache(op, keyPrefix, hit)` records cache operations and hit/miss counts by key prefix.
- `pulse.TrackCache[V](rec, keyPrefix, get)` wraps a typed cache lookup helper and records the hit or miss automatically.

### Outbound HTTP

Instrument outgoing HTTP calls without changing call sites:

- `pulse.WrapHTTPClient(rec, c)` wraps an `*http.Client` so its transport records outbound requests.
- `pulse.NewTransport(rec, base)` wraps an `http.RoundTripper` directly.
- `rec.RecordOutbound(method, host, status, d, err)` records outbound calls manually.

### Exceptions

Call `rec.RecordException(ctx, err, stack)` to record and group errors by fingerprint. Stack frames are classified as application frames vs. framework frames using `WithFrameworkPackages(prefixes...)`, keeping application call sites prominent in the Grouped Exceptions view. Exceptions always bypass `WithSampleRate`.

### Runtime Metrics

- `rec.StartRuntimeSampler(ctx, interval)` samples heap allocation, GC stats, and goroutine counts on `interval`.
- `rec.SampleRuntime()` captures a single runtime snapshot on demand.

## Storage

### In-Memory (`pulse.MemoryStore`)

Suitable for local development, tests, and single-process setups that do not need telemetry to survive restarts:

```go
store := pulse.NewMemoryStore(
	pulse.WithRetention(24*time.Hour),
)
```

Options:

- `WithRetention(d)` sets how long rollups and entries stay in memory.
- `WithEntryLimit(n)` caps retained slow entries.
- `WithExceptionLimit(n)` caps retained grouped exceptions.
- `WithStoreClock(now)` overrides the store clock for testing.

### SQLite and Postgres (`pulse/nock`)

`github.com/fletchhq/pulse/nock` persists rollups, slow entries, and grouped exceptions through `fletch/nock` (`fnock.Executor`) without importing any database driver directly.

```go
package telemetry

import (
	"context"

	fnock "github.com/fletchhq/fletch/nock"
	pulsenock "github.com/fletchhq/pulse/nock"
)

func OpenStore(ctx context.Context, db fnock.Executor) (*pulsenock.Store, error) {
	if err := pulsenock.Migrate(ctx, db); err != nil {
		return nil, err
	}
	return pulsenock.New(db)
}
```

- `pulsenock.Migrate(ctx, db, opts...)` creates and updates Pulse's rollup tables.
- `pulsenock.New(db, opts...)` opens the store and returns `(*Store, error)`.
- `pulsenock.WithTablePrefix(p)` namespaces Pulse's tables. Pass the same prefix to `Migrate`, `New`, and `QueryObserver`.
- `pulsenock.WithClock(now)` overrides the store clock.
- `pulsenock.PruneJob(store)` returns a Quiver job handler for retention pruning triggered by `pulsenock.PruneArgs`. Register the worker with Quiver and schedule `PruneArgs` to keep rollup tables bounded.

### Custom Stores and Contract Testing

Any backend implementing `pulse.Store` can be verified with the stdlib-only contract suite in `github.com/fletchhq/pulse/pulsetest`:

```go
pulsetest.StoreContract(t, newStore)
```

## Histograms, Time Windows, and Queries

- `pulse.Histogram` tracks latency distributions in 16 bins.
- Built-in time windows: `Window1h`, `Window6h`, `Window24h`, `Window7d`.
- `pulse.ParseWindow` parses a window string (for example from a query parameter); `pulse.Windows` lists the supported windows and `pulse.Periods` lists the rollup bucket durations.
- `pulse.LoadOverview` reads the aggregated overview payload for a requested window.

## Sight Dashboard (`pulse/pulsesight`)

`github.com/fletchhq/pulse/pulsesight` exposes Pulse as a `sight.Plugin` with `PluginID() == "pulse"`.

### Wiring

1. Mount `pulsesight.StylesheetHandler()` at `pulsesight.StylesheetPath` (`"/_pulse/pulse.css"`), or match the path configured via `WithStylesheetPath`.
2. Register `pulsesight.Plugin(store, opts...)` on your Sight instance.
3. Grant `pulsesight.DefaultPermission` (`rbac.Permission = "pulse:view"`) to roles that should view telemetry, or pass `WithPermission(perm)` to use a custom permission.

```go
mux.Handle(pulsesight.StylesheetPath, pulsesight.StylesheetHandler())

plugin := pulsesight.Plugin(
	store,
	pulsesight.WithRecorder(rec),
	pulsesight.WithGroup("Observability"),
)
```

### Plugin Options

| Option | Purpose |
| --- | --- |
| `WithGroup(label)` | Place Pulse under a specific Sight navigation group. |
| `WithPanelPath(path)` | Override the base URL path for Pulse views in Sight. |
| `WithPermission(perm)` | Override `DefaultPermission` (`"pulse:view"`). |
| `WithRecorder(r)` | Surface `r.Dropped()` and `r.FailedFlushes()` health counters in the UI. |
| `WithStylesheetPath(path)` | Override `StylesheetPath` (`"/_pulse/pulse.css"`). |
| `WithClock(now)` | Override the clock used when querying time windows. |
| `WithoutDashboard()` | Omit Pulse's overview widgets from the main Sight dashboard. |

### Views and UI Architecture

The plugin renders:

- Sight overview dashboard widgets (unless `WithoutDashboard()` is set)
- Pulse Overview
- Slow Requests
- Slow Queries
- Quiver Jobs and Queues
- Grouped Exceptions

The UI uses ProGrade light/dark styling via CSS `light-dark()`, monochrome limestone and graphite hairlines, Inter and JetBrains Mono typography, and strict `@alpinejs/csp` with zero inline scripts and zero `eval`.

## Demo and Verification

Run the included Sight + Pulse demo with synthetic traffic:

```bash
go run ./examples/demo
```

Run tests and linting with `CGO_ENABLED=0`:

```bash
GOWORK=off CGO_ENABLED=0 go test -race -count=1 ./...
CGO_ENABLED=0 scripts/lint.sh
```
