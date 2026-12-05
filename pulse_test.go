package pulse_test

import (
	"context"
	"errors"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/fletchhq/pulse"
)

var t0 = time.Date(2026, 12, 5, 12, 30, 15, 0, time.UTC)

func fixedClock() func() time.Time { return func() time.Time { return t0 } }

func newRec(t *testing.T, opts ...pulse.Option) (*pulse.Recorder, *pulse.MemoryStore) {
	t.Helper()
	s := pulse.NewMemoryStore(pulse.WithStoreClock(fixedClock()))
	return pulse.New(s, append([]pulse.Option{pulse.WithClock(fixedClock())}, opts...)...), s
}

func flush(t *testing.T, r *pulse.Recorder) {
	t.Helper()
	if err := r.Flush(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func stats(t *testing.T, s pulse.Store, m pulse.Metric) map[string]pulse.Stats {
	t.Helper()
	bs, err := s.QueryRollups(context.Background(), pulse.Window1h.Query(m, t0))
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]pulse.Stats{}
	for _, st := range pulse.Summarize(bs) {
		out[st.Key] = st
	}
	return out
}

func TestRecordDoesNotBlockWhenBufferIsFull(t *testing.T) {
	r, s := newRec(t, pulse.WithBufferSize(4))
	done := make(chan struct{})
	go func() {
		defer close(done)
		for range 100 {
			r.RecordRequest("GET /", 200, time.Millisecond, "")
		}
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("RecordRequest blocked on a full buffer")
	}
	if got := r.Dropped(); got != 96 {
		t.Errorf("Dropped() = %d, want 96", got)
	}
	flush(t, r)
	if got := stats(t, s, pulse.Requests)["GET /"].Count; got != 4 {
		t.Errorf("recorded %d requests, want the 4 that fit", got)
	}
}

func TestRollupsAreWrittenAtEveryPeriod(t *testing.T) {
	r, s := newRec(t)
	r.RecordRequest("GET /a", 200, 10*time.Millisecond, "")
	r.RecordRequest("GET /a", 503, 30*time.Millisecond, "")
	r.RecordRequest("GET /a", 404, 20*time.Millisecond, "")
	flush(t, r)
	for _, p := range pulse.Periods {
		bs, err := s.QueryRollups(context.Background(), pulse.Query{Metric: pulse.Requests, Period: p, From: t0.Add(-8 * pulse.Day), To: t0.Add(pulse.Day)})
		if err != nil {
			t.Fatal(err)
		}
		if len(bs) != 1 {
			t.Fatalf("period %v: %d buckets, want 1", p, len(bs))
		}
		b := bs[0]
		if !b.Start.Equal(t0.Truncate(p)) || b.Count != 3 || b.Failed != 1 || b.ClientErrors != 1 || b.Max != int64(30*time.Millisecond) || b.Sum != int64(60*time.Millisecond) {
			t.Errorf("period %v: bucket %+v", p, b)
		}
	}
}

func TestFlushesMergeIntoTheSameBucket(t *testing.T) {
	r, s := newRec(t)
	r.RecordRequest("GET /a", 200, time.Millisecond, "")
	flush(t, r)
	r.RecordRequest("GET /a", 200, 3*time.Millisecond, "")
	flush(t, r)
	st := stats(t, s, pulse.Requests)["GET /a"]
	if st.Count != 2 || st.Max != int64(3*time.Millisecond) {
		t.Errorf("merged stats %+v", st)
	}
}

func TestSampleRateScalesCountsAndAlwaysKeepsSlowEvents(t *testing.T) {
	r, s := newRec(t, pulse.WithSampleRate(0), pulse.WithSlowThreshold(pulse.Requests, 500*time.Millisecond))
	for range 50 {
		r.RecordRequest("GET /fast", 200, time.Millisecond, "")
	}
	r.RecordRequest("GET /slow", 200, 2*time.Second, "GET /slow?x=1")
	r.RecordException(context.Background(), errors.New("boom"), nil)
	flush(t, r)
	st := stats(t, s, pulse.Requests)
	if _, ok := st["GET /fast"]; ok {
		t.Errorf("sample rate 0 kept a fast request: %+v", st["GET /fast"])
	}
	slow := st["GET /slow"]
	if slow.Slow != 1 || slow.Max != int64(2*time.Second) || slow.Count != 0 {
		t.Errorf("sampled-out slow request: %+v, want Slow 1, Max 2s, Count 0", slow)
	}
	top, _ := s.TopSlow(context.Background(), pulse.Window1h.Query(pulse.Requests, t0))
	if len(top) != 1 || top[0].Key != "GET /slow" || top[0].Detail != "GET /slow?x=1" {
		t.Errorf("TopSlow = %+v", top)
	}
	if got := stats(t, s, pulse.Exceptions); len(got) != 1 {
		t.Errorf("sample rate 0 dropped an exception: %+v", got)
	}

	r, s = newRec(t, pulse.WithSampleRate(0.25), pulse.WithBufferSize(100000))
	const n = 40000
	for range n {
		r.RecordRequest("GET /", 200, time.Millisecond, "")
	}
	flush(t, r)
	got := stats(t, s, pulse.Requests)["GET /"].Count
	if math.Abs(float64(got-n))/n > 0.05 {
		t.Errorf("scaled count %d is more than 5%% off %d", got, n)
	}
}

func TestMaxKeysFoldsTheRestIntoOther(t *testing.T) {
	r, s := newRec(t, pulse.WithMaxKeys(2))
	for _, k := range []string{"a", "b", "c", "d", "a"} {
		r.RecordRequest(k, 200, time.Millisecond, "")
	}
	flush(t, r)
	st := stats(t, s, pulse.Requests)
	if st["a"].Count != 2 || st["b"].Count != 1 || st[pulse.OtherKey].Count != 2 || len(st) != 3 {
		t.Errorf("keys %+v", st)
	}
}

func TestHTTPMiddleware(t *testing.T) {
	r, s := newRec(t, pulse.WithSlowThreshold(pulse.Requests, 50*time.Millisecond))
	mux := http.NewServeMux()
	mux.HandleFunc("GET /users/{id}", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok") })
	mux.HandleFunc("GET /slow", func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(60 * time.Millisecond)
		w.WriteHeader(http.StatusAccepted)
	})
	mux.HandleFunc("GET /boom", func(http.ResponseWriter, *http.Request) { panic("kaboom") })
	mux.HandleFunc("GET /admin/x", func(http.ResponseWriter, *http.Request) {})
	h := pulse.HTTPMiddleware(r, pulse.WithIgnorePaths("/admin"))(mux)

	for _, p := range []string{"/users/1", "/users/2", "/slow", "/missing/42", "/admin/x"} {
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, p, nil))
	}
	func() {
		defer func() {
			if v := recover(); v != "kaboom" {
				t.Errorf("the middleware swallowed the panic: %v", v)
			}
		}()
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/boom", nil))
	}()
	flush(t, r)

	st := stats(t, s, pulse.Requests)
	if st["GET /users/{id}"].Count != 2 {
		t.Errorf("route grouping: %+v", st)
	}
	if st["GET /missing/{id}"].ClientErrors != 1 {
		t.Errorf("unmatched path is not normalized or its 404 is lost: %+v", st)
	}
	if st["GET /slow"].Slow != 1 {
		t.Errorf("slow request not counted: %+v", st["GET /slow"])
	}
	if st["GET /boom"].Failed != 1 {
		t.Errorf("panicking request is not a 500: %+v", st["GET /boom"])
	}
	for k := range st {
		if k == "GET /admin/x" {
			t.Error("an ignored path was recorded")
		}
	}
	ex, err := s.Exceptions(context.Background(), pulse.Window1h.Query(pulse.Exceptions, t0))
	if err != nil {
		t.Fatal(err)
	}
	if len(ex) != 1 || ex[0].Type != "panic" || ex[0].Message != "panic: kaboom" || ex[0].Total != 1 {
		t.Errorf("panic exception: %+v", ex)
	}
}

func TestMiddlewareKeepsFlusher(t *testing.T) {
	r, _ := newRec(t)
	h := pulse.HTTPMiddleware(r)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if err := http.NewResponseController(w).Flush(); err != nil {
			t.Errorf("Flush through the middleware: %v", err)
		}
	}))
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
}

func TestNormalizePath(t *testing.T) {
	for in, want := range map[string]string{
		"/users/42": "/users/{id}",
		"/orders/0b6f3c3e-8f1e-4c1a-9f7a-2b0f0d0e5a11": "/orders/{id}",
		"/files/5f2b9c1e7d3a4b6c":                      "/files/{id}",
		"/about":                                       "/about",
		"/v2/users":                                    "/v2/users",
		"/":                                            "/",
	} {
		if got := pulse.NormalizePath(in); got != want {
			t.Errorf("NormalizePath(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestOutboundTransport(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/fail" {
			w.WriteHeader(http.StatusBadGateway)
		}
	}))
	defer srv.Close()
	r, s := newRec(t)
	c := pulse.WrapHTTPClient(r, srv.Client())
	for _, p := range []string{"/ok", "/fail"} {
		res, err := c.Get(srv.URL + p)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
	}
	bad := pulse.WrapHTTPClient(r, nil)
	if _, err := bad.Get("http://127.0.0.1:1/"); err == nil {
		t.Fatal("a call to a closed port succeeded")
	}
	flush(t, r)
	st := stats(t, s, pulse.Outbound)
	host := srv.Listener.Addr().String()
	if st[host].Count != 2 || st[host].Failed != 1 {
		t.Errorf("outbound to %s: %+v", host, st[host])
	}
	if st["127.0.0.1:1"].Failed != 1 {
		t.Errorf("transport error not counted: %+v", st)
	}
}

func TestQueriesAreGroupedByFingerprint(t *testing.T) {
	r, s := newRec(t, pulse.WithSlowThreshold(pulse.Queries, 10*time.Millisecond))
	ctx := context.Background()
	r.RecordQuery(ctx, "SELECT * FROM users WHERE id = 1", time.Millisecond, nil)
	r.RecordQuery(ctx, "select * from users where id = 2", 2*time.Millisecond, nil)
	r.RecordQuery(ctx, "SELECT * FROM users  WHERE id = $1", 20*time.Millisecond, errors.New("timeout"))
	flush(t, r)
	st := stats(t, s, pulse.Queries)
	up := st["SELECT * FROM users WHERE id = ?"]
	if up.Count != 2 || up.Failed != 1 || up.Slow != 1 {
		t.Errorf("fingerprint grouping: %+v", st)
	}
}

func TestFingerprint(t *testing.T) {
	for in, want := range map[string]string{
		"SELECT a FROM t WHERE x = 'it''s' AND y = 42":         "SELECT a FROM t WHERE x = ? AND y = ?",
		"select  *\n from t where id in (1, 2, 3)":             "select * from t where id in (?...)",
		"SELECT * FROM t WHERE id IN ($1,$2,$3,$4) -- trail":   "SELECT * FROM t WHERE id IN (?...)",
		"INSERT INTO t (a, b) VALUES (?, ?)":                   "INSERT INTO t (a, b) VALUES (?...)",
		"UPDATE t2 SET n = :name /* c */ WHERE id = @id":       "UPDATE t2 SET n = ? WHERE id = ?",
		"SELECT col1, t.\"x\" FROM t WHERE v = 1.5e3":          "SELECT col1, t.\"x\" FROM t WHERE v = ?",
		"SELECT now()::date":                                   "SELECT now()::date",
		"SELECT count(*) FROM orders WHERE total > 10 LIMIT 5": "SELECT count(*) FROM orders WHERE total > ? LIMIT ?",
	} {
		if got := pulse.Fingerprint(in); got != want {
			t.Errorf("Fingerprint(%q)\n got %q\nwant %q", in, got, want)
		}
	}
}

func TestJobsQueueDepthAndCache(t *testing.T) {
	r, s := newRec(t)
	r.RecordJob("mail", "welcome", 5*time.Millisecond, nil)
	r.RecordJob("mail", "welcome", 7*time.Millisecond, errors.New("smtp down"))
	r.RecordJob("", "report", time.Millisecond, nil)
	r.RecordQueueDepth("mail", 12)
	r.RecordQueueDepth("mail", 3)
	r.RecordCache("get", "user:", true)
	r.RecordCache("get", "user:", false)
	v, ok := pulse.TrackCache(r, "post:", func() (int, bool) { return 7, true })
	if v != 7 || !ok {
		t.Errorf("TrackCache = %d, %v", v, ok)
	}
	flush(t, r)
	jobs := stats(t, s, pulse.Jobs)
	if jobs["mail/welcome"].Count != 2 || jobs["mail/welcome"].Failed != 1 || jobs["default/report"].Count != 1 {
		t.Errorf("jobs %+v", jobs)
	}
	depth := stats(t, s, pulse.QueueDepth)["mail"]
	if depth.Last != 3 || depth.Max != 12 {
		t.Errorf("queue depth %+v, want Last 3 Max 12", depth)
	}
	cache := stats(t, s, pulse.Cache)
	if cache["get user:"].Count != 2 || cache["get user:"].Failed != 1 || cache["get post:"].Count != 1 {
		t.Errorf("cache %+v", cache)
	}
	if cache["get user:"].Hist.Total() != 0 {
		t.Error("a cache lookup was counted as a duration")
	}
}

func TestRuntimeSampler(t *testing.T) {
	r, s := newRec(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r.StartRuntimeSampler(ctx, time.Hour)
	flush(t, r)
	st := stats(t, s, pulse.Runtime)
	for _, k := range []string{pulse.HeapAlloc, pulse.HeapInuse, pulse.Sys, pulse.Goroutines, pulse.GCPause, pulse.NumGC} {
		if _, ok := st[k]; !ok {
			t.Errorf("gauge %s not recorded", k)
		}
	}
	if st[pulse.Goroutines].Last < 1 || st[pulse.HeapInuse].Last <= 0 {
		t.Errorf("implausible gauges: %+v", st)
	}
}

func TestStartFlushesInTheBackgroundAndClose(t *testing.T) {
	s := pulse.NewMemoryStore()
	r := pulse.New(s, pulse.WithFlushInterval(10*time.Millisecond))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r.Start(ctx)
	r.Start(ctx)
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 100 {
				r.RecordRequest("GET /", 200, time.Millisecond, "")
				r.RecordCache("get", "k", true)
			}
		}()
	}
	wg.Wait()
	deadline := time.Now().Add(5 * time.Second)
	for {
		bs, _ := s.QueryRollups(context.Background(), pulse.Window1h.Query(pulse.Requests, time.Now()))
		if pulse.Total(bs).Count == 800 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("background flusher wrote %d of 800 requests", pulse.Total(bs).Count)
		}
		time.Sleep(5 * time.Millisecond)
	}
	r.RecordRequest("GET /last", 200, time.Millisecond, "")
	if err := r.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	bs, _ := s.QueryRollups(context.Background(), pulse.Window1h.Query(pulse.Requests, time.Now()))
	if pulse.Total(bs).Count != 801 {
		t.Errorf("Close did not write the last event: %d", pulse.Total(bs).Count)
	}
	if err := r.Flush(context.Background()); err != nil {
		t.Errorf("Flush after Close: %v", err)
	}
}

func TestFlushWhileRunning(t *testing.T) {
	s := pulse.NewMemoryStore()
	r := pulse.New(s, pulse.WithFlushInterval(time.Hour))
	ctx, cancel := context.WithCancel(context.Background())
	r.Start(ctx)
	r.RecordRequest("GET /", 200, time.Millisecond, "")
	if err := r.Flush(context.Background()); err != nil {
		t.Fatal(err)
	}
	bs, _ := s.QueryRollups(context.Background(), pulse.Window1h.Query(pulse.Requests, time.Now()))
	if pulse.Total(bs).Count != 1 {
		t.Error("Flush did not write through the running flusher")
	}
	cancel()
	if err := r.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
}

type failingStore struct{ pulse.Store }

func (failingStore) WriteBuckets(context.Context, *pulse.Batch) error { return errors.New("disk full") }

func TestFailedFlushIsCounted(t *testing.T) {
	r := pulse.New(failingStore{pulse.NewMemoryStore()})
	r.RecordRequest("GET /", 200, time.Millisecond, "")
	if err := r.Flush(context.Background()); err == nil {
		t.Fatal("Flush hid the store's error")
	}
	if r.FailedFlushes() != 1 {
		t.Errorf("FailedFlushes() = %d", r.FailedFlushes())
	}
}

func TestNilRecorderIsANoop(t *testing.T) {
	var r *pulse.Recorder
	r.RecordRequest("GET /", 200, time.Millisecond, "")
	r.RecordQuery(context.Background(), "SELECT 1", time.Millisecond, nil)
	r.RecordCache("get", "k", true)
	r.RecordException(context.Background(), errors.New("x"), nil)
	r.RecordQueueDepth("q", 1)
}
