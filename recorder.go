package pulse

import (
	"context"
	"errors"
	"log/slog"
	"math"
	"math/rand/v2"
	"strconv"
	"sync"
	"sync/atomic"
	"time"
)

// Option configures a Recorder.
type Option func(*config)

type config struct {
	rate          float64
	buffer        int
	flushEvery    time.Duration
	slow          map[Metric]time.Duration
	maxKeys       int
	maxEntries    int
	framework     []string
	clock         func() time.Time
	logger        *slog.Logger
	writeDeadline time.Duration
}

// WithSampleRate keeps this share (0 to 1) of ordinary events and scales
// their counts up to match. Slow events and exceptions are always kept.
// Default 1.
func WithSampleRate(r float64) Option {
	return func(c *config) {
		if math.IsNaN(r) {
			r = 1
		}
		c.rate = min(max(r, 0), 1)
	}
}

// WithBufferSize sets how many events wait for the flusher before new ones
// are dropped. Default 8192.
func WithBufferSize(n int) Option {
	return func(c *config) {
		if n > 0 {
			c.buffer = n
		}
	}
}

// WithFlushInterval sets how often rollups are written to the store.
// Default 5s.
func WithFlushInterval(d time.Duration) Option {
	return func(c *config) {
		if d > 0 {
			c.flushEvery = d
		}
	}
}

// WithSlowThreshold sets when an event of m counts as slow. Defaults:
// Requests, Jobs, and Outbound 1s; Queries 100ms.
func WithSlowThreshold(m Metric, d time.Duration) Option {
	return func(c *config) {
		if d > 0 {
			c.slow[m] = d
		}
	}
}

// WithMaxKeys caps the distinct keys of one metric in one flush; the rest
// are folded into the key "(other)". It bounds the cost of unnormalized
// routes or ad-hoc SQL. Default 500.
func WithMaxKeys(n int) Option {
	return func(c *config) {
		if n > 0 {
			c.maxKeys = n
		}
	}
}

// WithMaxEntries caps the slow entries one flush writes. Default 1000.
func WithMaxEntries(n int) Option {
	return func(c *config) {
		if n > 0 {
			c.maxEntries = n
		}
	}
}

// WithFrameworkPackages adds import-path prefixes whose stack frames are
// framework frames rather than application frames, besides the standard
// library and github.com/fletchhq.
func WithFrameworkPackages(prefixes ...string) Option {
	return func(c *config) { c.framework = append(c.framework, prefixes...) }
}

// WithClock sets the clock events are stamped with. Default time.Now.
func WithClock(now func() time.Time) Option {
	return func(c *config) {
		if now != nil {
			c.clock = now
		}
	}
}

// WithLogger sets where failed flushes are logged. Default slog.Default().
func WithLogger(l *slog.Logger) Option {
	return func(c *config) {
		if l != nil {
			c.logger = l
		}
	}
}

// Recorder takes telemetry events and writes their rollups to a Store. Its
// Record methods never block and are safe for concurrent use.
type Recorder struct {
	store   Store
	cfg     config
	ch      chan event
	dropped atomic.Uint64
	failed  atomic.Uint64

	mu      sync.Mutex
	running bool
	stop    chan struct{}
	done    chan struct{}
	flushes chan chan error
	// flushMu serializes Flush when no flusher goroutine runs.
	flushMu sync.Mutex
}

// New returns a Recorder that writes to store. Call Start to flush in the
// background, or Flush to write what was recorded so far.
func New(store Store, opts ...Option) *Recorder {
	c := config{
		rate:          1,
		buffer:        8192,
		flushEvery:    5 * time.Second,
		slow:          map[Metric]time.Duration{Requests: time.Second, Queries: 100 * time.Millisecond, Jobs: time.Second, Outbound: time.Second},
		maxKeys:       500,
		maxEntries:    1000,
		clock:         time.Now,
		logger:        slog.Default(),
		writeDeadline: 10 * time.Second,
	}
	for _, o := range opts {
		if o != nil {
			o(&c)
		}
	}
	return &Recorder{store: store, cfg: c, ch: make(chan event, c.buffer), flushes: make(chan chan error)}
}

// Store returns the store the Recorder writes to.
func (r *Recorder) Store() Store { return r.store }

// Dropped is how many events were dropped because the buffer was full.
func (r *Recorder) Dropped() uint64 { return r.dropped.Load() }

// FailedFlushes is how many flushes the store refused; their rollups are
// lost.
func (r *Recorder) FailedFlushes() uint64 { return r.failed.Load() }

// SlowThreshold returns when an event of m counts as slow, or 0.
func (r *Recorder) SlowThreshold(m Metric) time.Duration { return r.cfg.slow[m] }

// SampleRate returns the share of ordinary events kept.
func (r *Recorder) SampleRate() float64 { return r.cfg.rate }

// Start runs the flusher until ctx is done or Close is called. Calling it
// again while it runs does nothing.
func (r *Recorder) Start(ctx context.Context) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.running {
		return
	}
	r.running = true
	r.stop, r.done = make(chan struct{}), make(chan struct{})
	go r.loop(ctx, r.stop, r.done)
}

// Close stops the flusher and writes what is left. It waits for the final
// write until ctx is done.
func (r *Recorder) Close(ctx context.Context) error {
	r.mu.Lock()
	running, stop, done := r.running, r.stop, r.done
	r.running = false
	r.mu.Unlock()
	if !running {
		return r.Flush(ctx)
	}
	close(stop)
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Flush writes every event recorded so far to the store and returns the
// store's error.
func (r *Recorder) Flush(ctx context.Context) error {
	r.mu.Lock()
	running, done := r.running, r.done
	r.mu.Unlock()
	if running {
		reply := make(chan error, 1)
		select {
		case r.flushes <- reply:
			select {
			case err := <-reply:
				return err
			case <-ctx.Done():
				return ctx.Err()
			}
		case <-done:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	r.flushMu.Lock()
	defer r.flushMu.Unlock()
	agg := newAggregator(&r.cfg)
	r.drain(agg)
	return r.write(ctx, agg)
}

func (r *Recorder) loop(ctx context.Context, stop, done chan struct{}) {
	defer close(done)
	agg := newAggregator(&r.cfg)
	t := time.NewTicker(r.cfg.flushEvery)
	defer t.Stop()
	for {
		select {
		case e := <-r.ch:
			agg.add(e)
		case <-t.C:
			r.logged(r.write(context.Background(), agg))
			agg = newAggregator(&r.cfg)
		case reply := <-r.flushes:
			r.drain(agg)
			reply <- r.write(ctx, agg)
			agg = newAggregator(&r.cfg)
		case <-stop:
			r.drain(agg)
			r.logged(r.write(context.Background(), agg))
			return
		case <-ctx.Done():
			r.drain(agg)
			r.logged(r.write(context.WithoutCancel(ctx), agg))
			r.mu.Lock()
			if r.stop == stop {
				r.running = false
			}
			r.mu.Unlock()
			return
		}
	}
}

func (r *Recorder) drain(agg *aggregator) {
	for {
		select {
		case e := <-r.ch:
			agg.add(e)
		default:
			return
		}
	}
}

func (r *Recorder) logged(err error) {
	if err != nil {
		r.cfg.logger.Error("pulse: flush failed", "err", err)
	}
}

func (r *Recorder) write(ctx context.Context, agg *aggregator) error {
	b := agg.batch()
	if len(b.Buckets) == 0 && len(b.Entries) == 0 && len(b.Exceptions) == 0 {
		return nil
	}
	if r.store == nil {
		return errors.New("pulse: recorder has no store")
	}
	ctx, cancel := context.WithTimeout(ctx, r.cfg.writeDeadline)
	defer cancel()
	if err := r.store.WriteBuckets(ctx, b); err != nil {
		r.failed.Add(1)
		return err
	}
	return nil
}

// event is one recorded occurrence. weight is how many real events it
// stands for after sampling; 0 marks a slow event that was sampled out and
// is kept only as an entry and for Max.
type event struct {
	metric    Metric
	key       string
	at        time.Time
	dur       time.Duration
	weight    int64
	failed    bool
	clientErr bool
	slow      bool
	gauge     bool
	value     int64
	detail    string
	exc       *rawException
}

func (r *Recorder) send(e event) {
	select {
	case r.ch <- e:
	default:
		r.dropped.Add(1)
	}
}

// sample returns the weight of an ordinary event: 0 when it is sampled out,
// else 1/rate rounded at random so the expected weight is exact.
func (r *Recorder) sample() int64 {
	rate := r.cfg.rate
	if rate >= 1 {
		return 1
	}
	if rate <= 0 || rand.Float64() >= rate {
		return 0
	}
	w := 1 / rate
	n := int64(w)
	if rand.Float64() < w-float64(n) {
		n++
	}
	return n
}

// timed records an event with a duration, applying sampling and the slow
// threshold of m.
func (r *Recorder) timed(e event) {
	if r == nil {
		return
	}
	if t := r.cfg.slow[e.metric]; t > 0 && e.dur >= t {
		e.slow = true
	}
	e.weight = r.sample()
	if e.weight == 0 && !e.slow {
		return
	}
	e.at = r.cfg.clock()
	r.send(e)
}

func (r *Recorder) gauge(m Metric, key string, v int64) {
	if r == nil {
		return
	}
	r.send(event{metric: m, key: key, at: r.cfg.clock(), gauge: true, value: v, weight: 1})
}

// RecordRequest records one handled request. route groups requests, such
// as "GET /users/{id}"; detail is shown with a slow request, such as its
// path. HTTPMiddleware calls it.
func (r *Recorder) RecordRequest(route string, status int, d time.Duration, detail string) {
	r.timed(event{metric: Requests, key: route, dur: d, failed: status >= 500, clientErr: status >= 400 && status < 500, detail: detail})
}

// RecordQuery records one SQL statement, grouped by its Fingerprint.
func (r *Recorder) RecordQuery(_ context.Context, sql string, d time.Duration, err error) {
	if r == nil {
		return
	}
	r.timed(event{metric: Queries, key: Fingerprint(sql), dur: d, failed: err != nil})
}

// RecordJob records one run of a job of kind on queue.
func (r *Recorder) RecordJob(queue, kind string, d time.Duration, err error) {
	if queue == "" {
		queue = "default"
	}
	r.timed(event{metric: Jobs, key: queue + "/" + kind, dur: d, failed: err != nil})
}

// RecordQueueDepth records how many jobs wait on queue now.
func (r *Recorder) RecordQueueDepth(queue string, depth int64) {
	if queue == "" {
		queue = "default"
	}
	r.gauge(QueueDepth, queue, depth)
}

// RecordCache records one cache lookup of a key starting with keyPrefix,
// such as "user:". op names the operation, such as "get"; lookups are
// grouped by op and prefix.
func (r *Recorder) RecordCache(op, keyPrefix string, hit bool) {
	if r == nil {
		return
	}
	key := keyPrefix
	if op != "" {
		key = op + " " + keyPrefix
	}
	w := r.sample()
	if w == 0 {
		return
	}
	r.send(event{metric: Cache, key: key, at: r.cfg.clock(), weight: w, failed: !hit})
}

// TrackCache calls get, records whether it found the value under
// keyPrefix as a "get", and returns what it returned.
func TrackCache[V any](r *Recorder, keyPrefix string, get func() (V, bool)) (V, bool) {
	v, ok := get()
	r.RecordCache("get", keyPrefix, ok)
	return v, ok
}

// RecordOutbound records one outbound HTTP call to host. A transport error
// counts as failed with status 0. NewTransport calls it.
func (r *Recorder) RecordOutbound(method, host string, status int, d time.Duration, err error) {
	detail := method
	if status > 0 {
		detail += " " + strconv.Itoa(status)
	} else if err != nil {
		detail += " " + truncate(err.Error(), 200)
	}
	r.timed(event{metric: Outbound, key: host, dur: d, failed: err != nil || status >= 500, clientErr: status >= 400 && status < 500, detail: detail})
}
