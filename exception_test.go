package pulse

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"testing"
	"time"
)

const sampleStack = `goroutine 7 [running]:
runtime/debug.Stack()
	/usr/local/go/src/runtime/debug/stack.go:26 +0x5e
github.com/fletchhq/pulse.HTTPMiddleware.func1.1.1()
	/src/pulse/http.go:60 +0x1a
panic({0x1027f8a40?, 0x10289c2f0?})
	/usr/local/go/src/runtime/panic.go:791 +0x124
example.com/shop/orders.(*Service).Refund(0x14000126000, {0x1028a1b28, 0x140001a2000})
	/src/shop/orders/service.go:88 +0x2c
example.com/shop/orders.Handler.func1({0x1028a0c50, 0x1400019e0e0}, 0x140001b4000)
	/src/shop/orders/http.go:31 +0x44
net/http.HandlerFunc.ServeHTTP(0x1400011c0c0, {0x1028a0c50, 0x1400019e0e0}, 0x140001b4000)
	/usr/local/go/src/net/http/server.go:2294 +0x38
github.com/fletchhq/fletch/router.(*Router).ServeHTTP(0x1400010e000, {0x1028a0c50, 0x1400019e0e0}, 0x140001b4000)
	/go/pkg/mod/github.com/fletchhq/fletch/router@v0.2.0/router.go:120 +0x88
main.main()
	/src/shop/main.go:12 +0x20
created by net/http.(*Server).Serve in goroutine 1
	/usr/local/go/src/net/http/server.go:3454 +0x3d4
`

func TestParseStackMarksApplicationFrames(t *testing.T) {
	frames := parseStack([]byte(sampleStack), []string{"example.com/shop/vendor/"})
	want := []Frame{
		{Func: "example.com/shop/orders.(*Service).Refund", File: "/src/shop/orders/service.go", Line: 88, App: true},
		{Func: "example.com/shop/orders.Handler.func1", File: "/src/shop/orders/http.go", Line: 31, App: true},
		{Func: "net/http.HandlerFunc.ServeHTTP", File: "/usr/local/go/src/net/http/server.go", Line: 2294},
		{Func: "github.com/fletchhq/fletch/router.(*Router).ServeHTTP", File: "/go/pkg/mod/github.com/fletchhq/fletch/router@v0.2.0/router.go", Line: 120},
		{Func: "main.main", File: "/src/shop/main.go", Line: 12, App: true},
	}
	if len(frames) != len(want) {
		t.Fatalf("got %d frames, want %d: %+v", len(frames), len(want), frames)
	}
	for i := range want {
		if frames[i] != want[i] {
			t.Errorf("frame %d = %+v, want %+v", i, frames[i], want[i])
		}
	}
}

func TestFrameworkPackagesOption(t *testing.T) {
	frames := parseStack([]byte(sampleStack), []string{"example.com/shop/orders."})
	if frames[0].App {
		t.Error("a WithFrameworkPackages prefix is still an application frame")
	}
}

func TestExceptionsGroupByTypeAndLocation(t *testing.T) {
	clock := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	s := NewMemoryStore(WithStoreClock(func() time.Time { return clock }))
	r := New(s, WithClock(func() time.Time { return clock }))
	ctx := context.Background()
	perr := &fs.PathError{Op: "open", Path: "/x", Err: fs.ErrNotExist}
	r.RecordException(ctx, fmt.Errorf("load: %w", perr), []byte(sampleStack))
	clock = clock.Add(time.Minute)
	r.RecordException(ctx, fmt.Errorf("load: %w", &fs.PathError{Op: "open", Path: "/y", Err: fs.ErrNotExist}), []byte(sampleStack))
	r.RecordException(ctx, errors.New("order 17 not found"), []byte("goroutine 1 [running]:\n"))
	r.RecordException(ctx, errors.New("order 18 not found"), []byte("goroutine 1 [running]:\n"))
	if err := r.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	got, err := s.Exceptions(ctx, Window1h.Query(Exceptions, clock))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("got %d groups, want 2: %+v", len(got), got)
	}
	for _, g := range got {
		if g.Total != 2 || g.Count != 2 {
			t.Errorf("group %s: Total %d Count %d, want 2", g.Type, g.Total, g.Count)
		}
	}
	var pe ExceptionGroup
	for _, g := range got {
		if g.Type == "*fs.PathError" {
			pe = g
		}
	}
	if pe.Location != "example.com/shop/orders.(*Service).Refund (/src/shop/orders/service.go:88)" {
		t.Errorf("location %q", pe.Location)
	}
	if pe.Message != "load: open /y: file does not exist" || !pe.LastSeen.Equal(clock) || !pe.FirstSeen.Equal(clock.Add(-time.Minute)) {
		t.Errorf("latest message or seen times: %+v", pe.ExceptionSample)
	}
}

func TestErrorType(t *testing.T) {
	for _, c := range []struct {
		err  error
		want string
	}{
		{errors.New("x"), "error"},
		{fmt.Errorf("a: %w", errors.New("x")), "error"},
		{fmt.Errorf("a: %w", &fs.PathError{}), "*fs.PathError"},
		{&PanicError{Value: "boom"}, "panic"},
		{&PanicError{Value: &fs.PathError{}}, "panic(*fs.PathError)"},
	} {
		if got := errorType(c.err); got != c.want {
			t.Errorf("errorType(%v) = %q, want %q", c.err, got, c.want)
		}
	}
}

func TestHistogramQuantile(t *testing.T) {
	var h Histogram
	for i := range 100 {
		h.Add(time.Duration(i+1)*time.Millisecond, 1)
	}
	p50 := h.Quantile(0.5, 100*time.Millisecond)
	p95 := h.Quantile(0.95, 100*time.Millisecond)
	if p50 < 25*time.Millisecond || p50 > 75*time.Millisecond {
		t.Errorf("p50 = %v", p50)
	}
	if p95 < 50*time.Millisecond || p95 > 100*time.Millisecond {
		t.Errorf("p95 = %v", p95)
	}
	var one Histogram
	one.Add(2*time.Minute, 1)
	if got := one.Quantile(0.99, 2*time.Minute); got < time.Minute || got > 2*time.Minute {
		t.Errorf("open last bin p99 = %v, want between its lower bound and the max", got)
	}
	var empty Histogram
	if empty.Quantile(0.95, 0) != 0 {
		t.Error("empty histogram has a quantile")
	}
}

func TestMemoryStorePrunesAndCapsEntries(t *testing.T) {
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	s := NewMemoryStore(WithEntryLimit(2), WithExceptionLimit(1), WithStoreClock(func() time.Time { return now }))
	ctx := context.Background()
	old := now.Add(-48 * time.Hour)
	b := &Batch{
		Buckets: []Bucket{
			{Metric: Requests, Key: "a", Period: Minute, Start: old, Count: 1},
			{Metric: Requests, Key: "a", Period: Hour, Start: old.Truncate(Hour), Count: 1},
			{Metric: Requests, Key: "a", Period: Minute, Start: now, Count: 1},
		},
		Entries: []Entry{
			{Metric: Requests, Key: "a", At: now, Duration: 1},
			{Metric: Requests, Key: "b", At: now, Duration: 3},
			{Metric: Requests, Key: "c", At: now, Duration: 2},
		},
		Exceptions: []ExceptionSample{
			{Fingerprint: "x", LastSeen: now.Add(-time.Minute), FirstSeen: now.Add(-time.Minute), Count: 1},
			{Fingerprint: "y", LastSeen: now, FirstSeen: now, Count: 1},
		},
	}
	if err := s.WriteBuckets(ctx, b); err != nil {
		t.Fatal(err)
	}
	mins, _ := s.QueryRollups(ctx, Query{Metric: Requests, Period: Minute, From: old.Add(-time.Hour), To: now.Add(time.Hour)})
	if len(mins) != 1 {
		t.Errorf("minute rollups older than a day were kept: %+v", mins)
	}
	hours, _ := s.QueryRollups(ctx, Query{Metric: Requests, Period: Hour, From: old.Add(-time.Hour), To: now.Add(time.Hour)})
	if len(hours) != 1 {
		t.Errorf("hour rollups inside retention were dropped: %+v", hours)
	}
	top, _ := s.TopSlow(ctx, Query{Metric: Requests, From: old, To: now.Add(time.Hour)})
	if len(top) != 2 || top[0].Key != "b" || top[1].Key != "c" {
		t.Errorf("entry cap kept %+v, want the newest two slowest first", top)
	}
	ex, _ := s.Exceptions(ctx, Query{Period: Minute, From: old, To: now.Add(time.Hour)})
	if len(ex) != 1 || ex[0].Fingerprint != "y" {
		t.Errorf("exception cap kept %+v, want the latest", ex)
	}
	if err := s.PruneBefore(ctx, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	hours, _ = s.QueryRollups(ctx, Query{Metric: Requests, Period: Hour, From: old.Add(-time.Hour), To: now.Add(time.Hour)})
	if len(hours) != 0 {
		t.Errorf("PruneBefore kept %+v", hours)
	}
}

func TestLoadOverview(t *testing.T) {
	now := time.Date(2026, 12, 5, 12, 30, 0, 0, time.UTC)
	s := NewMemoryStore(WithStoreClock(func() time.Time { return now }))
	r := New(s, WithClock(func() time.Time { return now }))
	ctx := context.Background()
	for i := range 120 {
		status := 200
		if i%10 == 0 {
			status = 500
		}
		r.RecordRequest("GET /", status, time.Duration(i+1)*time.Millisecond, "")
	}
	r.RecordCache("get", "a", true)
	r.RecordCache("get", "a", true)
	r.RecordCache("get", "a", true)
	r.RecordCache("get", "a", false)
	r.RecordQueueDepth("default", 4)
	r.RecordQueueDepth("mail", 6)
	r.RecordException(ctx, errors.New("x"), nil)
	r.SampleRuntime()
	if err := r.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	o, err := LoadOverview(ctx, s, Window1h, now)
	if err != nil {
		t.Fatal(err)
	}
	if o.Requests.Count != 120 || o.PerMinute != 2 || o.Requests.FailRate() != 0.1 {
		t.Errorf("requests %+v per minute %v", o.Requests, o.PerMinute)
	}
	if p95 := o.Requests.Quantile(0.95); p95 < 100*time.Millisecond || p95 > 120*time.Millisecond {
		t.Errorf("p95 = %v", p95)
	}
	if o.Cache.Count != 4 || o.Cache.FailRate() != 0.25 {
		t.Errorf("cache %+v", o.Cache)
	}
	if o.QueueDepth != 10 || o.Exceptions != 1 || o.Goroutines < 1 || o.HeapInuse <= 0 {
		t.Errorf("overview %+v", o)
	}
	if len(o.RequestTrend) != 60 || o.RequestTrend[59] != 120 {
		t.Errorf("trend has %d points, last %v", len(o.RequestTrend), o.RequestTrend)
	}
}
