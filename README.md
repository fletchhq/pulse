# pulse

Opt-in production telemetry and health dashboard for Go and Fletch applications, shipped as a `sight.Plugin` in a single `CGO_ENABLED=0` module.

## Install

```bash
go get github.com/fletchhq/pulse
```

Adding `github.com/fletchhq/pulse` to a Fletch app's `go.mod` lets `fletch ax sync` and `fletch docs` auto-discover `docs/pulse.md` and `skills/pulse/SKILL.md`.

## Packages

| Package | Purpose |
| --- | --- |
| `github.com/fletchhq/pulse` | Stdlib-only `Recorder`, collectors, `Store`, `MemoryStore`, 16-bin `Histogram`, time windows, and `LoadOverview`. |
| `github.com/fletchhq/pulse/nock` | SQLite and Postgres rollup store on `fletch/nock` (no direct DB driver imports), query observer, and Quiver pruning job. |
| `github.com/fletchhq/pulse/quiver` | `fletch/quiver` job execution middleware and queue-depth sampler. |
| `github.com/fletchhq/pulse/pulsesight` | `sight.Plugin` and Crest dashboard UI (ProGrade light/dark theme, strict `@alpinejs/csp`). |
| `github.com/fletchhq/pulse/pulsetest` | Stdlib-only `StoreContract` suite for verifying custom `pulse.Store` implementations. |
| `examples/demo` | Runnable Sight + Pulse demo server with a synthetic traffic generator. |

## Quickstart

```go
package main

import (
	"context"
	"net/http"
	"time"

	"github.com/fletchhq/pulse"
	"github.com/fletchhq/pulse/pulsesight"
)

func setupPulse(ctx context.Context, mux *http.ServeMux) (*pulse.Recorder, func() error) {
	store := pulse.NewMemoryStore()
	rec := pulse.New(store)
	rec.Start(ctx)
	rec.StartRuntimeSampler(ctx, 10*time.Second)

	// Serve the dashboard stylesheet at "/_pulse/pulse.css".
	mux.Handle(pulsesight.StylesheetPath, pulsesight.StylesheetHandler())

	// Register the plugin with Sight:
	//   sight.WithPlugins(pulsesight.Plugin(store, pulsesight.WithRecorder(rec)))
	_ = pulsesight.Plugin(store, pulsesight.WithRecorder(rec))

	return rec, func() error {
		return rec.Close(context.Background())
	}
}
```

Wrap HTTP routes with `pulse.HTTPMiddleware(rec, pulse.WithIgnorePaths("/healthz", "/readyz", pulsesight.StylesheetPath))`. For persistent SQLite or Postgres storage, swap `pulse.NewMemoryStore()` for `pulse/nock` and attach `pulsenock.QueryObserver(rec)` and `pulsequiver.Middleware(rec)`.

## Design Notes

- **Non-blocking hot path:** Events go into a bounded buffer and flush on a background loop (`Start`, `Flush`, `Close`). Overflow drops instead of stalling callers and increments atomic `Dropped()` and `FailedFlushes()` counters.
- **Sampling with safety exceptions:** `WithSampleRate` reduces volume on healthy traffic while slow events (per `WithSlowThreshold`) and exceptions bypass sampling.
- **Zero-driver persistence:** `pulse/nock` runs on `fletch/nock` (`fnock.Executor`) for both SQLite and Postgres without importing database drivers directly.
- **CSP-strict UI:** `pulsesight` renders a light/dark ProGrade dashboard using CSS `light-dark()`, Inter + JetBrains Mono, and `@alpinejs/csp` with zero inline scripts or `eval`.

## Demo

Run the synthetic traffic demo:

```bash
go run ./examples/demo
```

## Development

```bash
GOWORK=off CGO_ENABLED=0 go test -race -count=1 ./...
CGO_ENABLED=0 scripts/lint.sh
```

`scripts/lint.sh` runs `golangci-lint v2.15.0`.

## Documentation

- [docs/pulse.md](docs/pulse.md): full reference for recorders, collectors, stores, and the Sight plugin.
- [skills/pulse/SKILL.md](skills/pulse/SKILL.md): concise agent instructions for wiring and maintaining Pulse.

## License

Dual-licensed under MIT or Apache-2.0. See [LICENSE-MIT](LICENSE-MIT) and [LICENSE-APACHE](LICENSE-APACHE).
