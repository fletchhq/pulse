// Package pulsetest checks that a pulse.Store behaves as the interface
// says.
package pulsetest

import (
	"context"
	"testing"
	"time"

	"github.com/fletchhq/pulse"
)

// StoreContract runs the pulse.Store contract against stores made by
// newStore, one fresh store per subtest.
func StoreContract(t *testing.T, newStore func(t *testing.T) pulse.Store) {
	t.Helper()
	ctx := context.Background()
	at := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	window := pulse.Query{Period: pulse.Minute, From: at.Add(-time.Hour), To: at.Add(time.Hour)}

	t.Run("buckets merge", func(t *testing.T) {
		s := newStore(t)
		var h1, h2 pulse.Histogram
		h1.Add(time.Millisecond, 2)
		h2.Add(time.Second, 1)
		write(t, s, &pulse.Batch{Buckets: []pulse.Bucket{
			{Metric: pulse.Requests, Key: "GET /", Period: pulse.Minute, Start: at, Count: 2, Failed: 1, ClientErrors: 1, Slow: 0, Sum: 2e6, Max: 1e6, Last: 5, Hist: h1},
			{Metric: pulse.Requests, Key: "GET /b", Period: pulse.Minute, Start: at, Count: 1},
			{Metric: pulse.Requests, Key: "GET /", Period: pulse.Hour, Start: at, Count: 9},
			{Metric: pulse.Queries, Key: "SELECT ?", Period: pulse.Minute, Start: at, Count: 4},
		}})
		write(t, s, &pulse.Batch{Buckets: []pulse.Bucket{
			{Metric: pulse.Requests, Key: "GET /", Period: pulse.Minute, Start: at, Count: 1, Slow: 1, Sum: 1e9, Max: 1e9, Last: 7, Hist: h2},
			{Metric: pulse.Requests, Key: "GET /", Period: pulse.Minute, Start: at.Add(time.Minute), Count: 3, Max: 10},
		}})
		q := window
		q.Metric = pulse.Requests
		got := rollups(t, s, q)
		if len(got) != 3 {
			t.Fatalf("got %d minute request buckets, want 3: %+v", len(got), got)
		}
		b := got[0]
		if b.Key != "GET /" || !b.Start.Equal(at) {
			t.Fatalf("buckets are not ordered by start then key: %+v", got)
		}
		var want pulse.Histogram
		want.Merge(&h1)
		want.Merge(&h2)
		if b.Count != 3 || b.Failed != 1 || b.ClientErrors != 1 || b.Slow != 1 || b.Sum != 2e6+1e9 || b.Max != 1e9 || b.Last != 7 || b.Hist != want {
			t.Errorf("merged bucket %+v", b)
		}
		if got[1].Key != "GET /b" || !got[2].Start.Equal(at.Add(time.Minute)) {
			t.Errorf("order %+v", got)
		}
		q.Key = "GET /b"
		if got := rollups(t, s, q); len(got) != 1 || got[0].Count != 1 {
			t.Errorf("key filter returned %+v", got)
		}
		q = pulse.Query{Metric: pulse.Requests, Period: pulse.Minute, From: at.Add(time.Minute), To: at.Add(2 * time.Minute)}
		if got := rollups(t, s, q); len(got) != 1 || got[0].Count != 3 {
			t.Errorf("range [From, To) returned %+v", got)
		}
		q = pulse.Query{Metric: pulse.Requests, Period: pulse.Minute, From: at.Add(-time.Hour), To: at}
		if got := rollups(t, s, q); len(got) != 0 {
			t.Errorf("To is not exclusive: %+v", got)
		}
	})

	t.Run("top slow", func(t *testing.T) {
		s := newStore(t)
		write(t, s, &pulse.Batch{Entries: []pulse.Entry{
			{Metric: pulse.Queries, Key: "a", At: at, Duration: 2 * time.Second, Detail: "a-slowest"},
			{Metric: pulse.Queries, Key: "a", At: at.Add(time.Second), Duration: time.Second, Detail: "a-other"},
			{Metric: pulse.Queries, Key: "b", At: at, Duration: 3 * time.Second, Detail: "b"},
			{Metric: pulse.Queries, Key: "c", At: at, Duration: time.Second},
			{Metric: pulse.Requests, Key: "a", At: at, Duration: time.Hour},
			{Metric: pulse.Queries, Key: "old", At: at.Add(-2 * time.Hour), Duration: time.Hour},
		}})
		q := window
		q.Metric, q.Limit = pulse.Queries, 2
		got, err := s.TopSlow(ctx, q)
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != 2 || got[0].Key != "b" || got[1].Key != "a" {
			t.Fatalf("TopSlow = %+v, want b then a", got)
		}
		a := got[1]
		if a.Count != 2 || a.Max != 2*time.Second || !a.Last.Equal(at.Add(time.Second)) || a.Detail != "a-slowest" {
			t.Errorf("group a = %+v", a)
		}
	})

	t.Run("exceptions", func(t *testing.T) {
		s := newStore(t)
		stack := []pulse.Frame{{Func: "main.run", File: "/app/main.go", Line: 9, App: true}}
		write(t, s, &pulse.Batch{
			Exceptions: []pulse.ExceptionSample{
				{Fingerprint: "f1", Type: "error", Message: "first", Location: "main.run", Stack: stack, Count: 2, FirstSeen: at, LastSeen: at},
				{Fingerprint: "f2", Type: "*fs.PathError", Message: "x", Count: 1, FirstSeen: at, LastSeen: at},
			},
			Buckets: []pulse.Bucket{
				{Metric: pulse.Exceptions, Key: "f1", Period: pulse.Minute, Start: at, Count: 2},
				{Metric: pulse.Exceptions, Key: "f2", Period: pulse.Minute, Start: at, Count: 1},
			},
		})
		write(t, s, &pulse.Batch{
			Exceptions: []pulse.ExceptionSample{
				{Fingerprint: "f1", Type: "error", Message: "older", Count: 1, FirstSeen: at.Add(-time.Minute), LastSeen: at.Add(-time.Minute)},
				{Fingerprint: "f2", Type: "*fs.PathError", Message: "newer", Count: 1, FirstSeen: at.Add(time.Minute), LastSeen: at.Add(time.Minute)},
			},
			Buckets: []pulse.Bucket{
				{Metric: pulse.Exceptions, Key: "f1", Period: pulse.Minute, Start: at.Add(-time.Minute), Count: 1},
				{Metric: pulse.Exceptions, Key: "f2", Period: pulse.Minute, Start: at.Add(time.Minute), Count: 1},
			},
		})
		got, err := s.Exceptions(ctx, window)
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != 2 || got[0].Fingerprint != "f1" {
			t.Fatalf("Exceptions = %+v, want f1 (3) before f2 (2)", got)
		}
		f1, f2 := got[0], got[1]
		if f1.Count != 3 || f1.Total != 3 || f1.Message != "first" || !f1.FirstSeen.Equal(at.Add(-time.Minute)) || !f1.LastSeen.Equal(at) {
			t.Errorf("f1 = %+v", f1)
		}
		if len(f1.Stack) != 1 || f1.Stack[0] != stack[0] || f1.Location != "main.run" {
			t.Errorf("f1 stack = %+v", f1.Stack)
		}
		if f2.Message != "newer" || f2.Total != 2 {
			t.Errorf("f2 = %+v", f2)
		}
		q := pulse.Query{Period: pulse.Minute, From: at.Add(30 * time.Second), To: at.Add(time.Hour)}
		got, err = s.Exceptions(ctx, q)
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != 1 || got[0].Fingerprint != "f2" || got[0].Total != 1 {
			t.Errorf("Exceptions in a later range = %+v, want f2 with 1", got)
		}
		q = window
		q.Key = "f2"
		if got, _ := s.Exceptions(ctx, q); len(got) != 1 || got[0].Fingerprint != "f2" {
			t.Errorf("key filter = %+v", got)
		}
	})

	t.Run("prune", func(t *testing.T) {
		s := newStore(t)
		write(t, s, &pulse.Batch{
			Buckets: []pulse.Bucket{
				{Metric: pulse.Jobs, Key: "q/a", Period: pulse.Hour, Start: at.Add(-2 * time.Hour), Count: 1},
				{Metric: pulse.Jobs, Key: "q/a", Period: pulse.Hour, Start: at, Count: 1},
			},
			Entries:    []pulse.Entry{{Metric: pulse.Jobs, Key: "q/a", At: at.Add(-2 * time.Hour), Duration: time.Second}},
			Exceptions: []pulse.ExceptionSample{{Fingerprint: "old", Type: "error", Count: 1, FirstSeen: at.Add(-2 * time.Hour), LastSeen: at.Add(-2 * time.Hour)}},
		})
		if err := s.PruneBefore(ctx, at.Add(-time.Hour)); err != nil {
			t.Fatal(err)
		}
		q := pulse.Query{Metric: pulse.Jobs, Period: pulse.Hour, From: at.Add(-24 * time.Hour), To: at.Add(time.Hour)}
		if got := rollups(t, s, q); len(got) != 1 || !got[0].Start.Equal(at) {
			t.Errorf("after prune: %+v", got)
		}
		if got, _ := s.TopSlow(ctx, q); len(got) != 0 {
			t.Errorf("pruned entries remain: %+v", got)
		}
		if got, _ := s.Exceptions(ctx, q); len(got) != 0 {
			t.Errorf("pruned exceptions remain: %+v", got)
		}
	})

	t.Run("recorder round trip", func(t *testing.T) {
		s := newStore(t)
		r := pulse.New(s, pulse.WithClock(func() time.Time { return at }))
		r.RecordRequest("GET /", 200, 5*time.Millisecond, "")
		r.RecordRequest("GET /", 500, 2*time.Second, "GET /?slow")
		r.RecordQueueDepth("mail", 4)
		if err := r.Flush(ctx); err != nil {
			t.Fatal(err)
		}
		o, err := pulse.LoadOverview(ctx, s, pulse.Window1h, at)
		if err != nil {
			t.Fatal(err)
		}
		if o.Requests.Count != 2 || o.Requests.Failed != 1 || o.Requests.Slow != 1 || o.QueueDepth != 4 {
			t.Errorf("overview %+v", o)
		}
		if p := o.Requests.Quantile(0.95); p <= time.Second || p > 2*time.Second {
			t.Errorf("p95 = %v", p)
		}
	})
}

func write(t *testing.T, s pulse.Store, b *pulse.Batch) {
	t.Helper()
	if err := s.WriteBuckets(context.Background(), b); err != nil {
		t.Fatal(err)
	}
}

func rollups(t *testing.T, s pulse.Store, q pulse.Query) []pulse.Bucket {
	t.Helper()
	got, err := s.QueryRollups(context.Background(), q)
	if err != nil {
		t.Fatal(err)
	}
	return got
}
