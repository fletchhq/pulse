package pulse

import (
	"context"
	"time"
)

// Metric names a kind of recorded event.
type Metric string

// The metrics a Recorder writes. Bucket.Key means something different for
// each; see Bucket.
const (
	Requests   Metric = "request"
	Queries    Metric = "query"
	Jobs       Metric = "job"
	QueueDepth Metric = "queue_depth"
	Cache      Metric = "cache"
	Outbound   Metric = "outbound"
	Exceptions Metric = "exception"
	Runtime    Metric = "runtime"
)

// The rollup periods a Recorder writes every event into.
const (
	Minute = time.Minute
	Hour   = time.Hour
	Day    = 24 * time.Hour
)

// Periods lists the rollup periods, shortest first.
var Periods = []time.Duration{Minute, Hour, Day}

// The Runtime gauge keys StartRuntimeSampler records.
const (
	HeapAlloc  = "heap_alloc"
	HeapInuse  = "heap_inuse"
	Sys        = "sys"
	Goroutines = "goroutines"
	GCPause    = "gc_pause"
	NumGC      = "num_gc"
)

// Bucket is the rollup of one metric and key over one period starting at
// Start.
//
// Key is the route ("GET /users/{id}") for Requests, the SQL fingerprint
// for Queries, "queue/kind" for Jobs, the queue for QueueDepth, the key
// prefix for Cache, the host for Outbound, the fingerprint for Exceptions,
// and a gauge name such as HeapInuse for Runtime.
//
// Count is the number of events, scaled up for sampling. Failed counts
// server errors (5xx) for Requests and Outbound, errors for Queries and
// Jobs, and misses for Cache. ClientErrors counts 4xx Requests. Slow counts
// events over the slow threshold. Sum, Max, and Hist are durations in
// nanoseconds, except for the gauges QueueDepth and Runtime, where Sum and
// Max are of the sampled values and Last is the latest one.
type Bucket struct {
	Metric       Metric
	Key          string
	Period       time.Duration
	Start        time.Time
	Count        int64
	Failed       int64
	ClientErrors int64
	Slow         int64
	Sum          int64
	Max          int64
	Last         int64
	Hist         Histogram
}

// Merge adds o's counts to b. o must have the same metric, key, period,
// and start, and be the later of the two for Last.
func (b *Bucket) Merge(o *Bucket) {
	b.Count += o.Count
	b.Failed += o.Failed
	b.ClientErrors += o.ClientErrors
	b.Slow += o.Slow
	b.Sum += o.Sum
	b.Max = max(b.Max, o.Max)
	b.Last = o.Last
	b.Hist.Merge(&o.Hist)
}

// Entry is one slow event: a request, query, job, or outbound call over its
// threshold.
type Entry struct {
	Metric   Metric
	Key      string
	At       time.Time
	Duration time.Duration
	// Detail is what is worth showing besides the key, such as the request
	// path or the status of an outbound call.
	Detail string
}

// SlowGroup is the slow entries of one key over a query's range.
type SlowGroup struct {
	Key    string
	Count  int64
	Max    time.Duration
	Last   time.Time
	Detail string
}

// ExceptionSample is one occurrence group of an exception as the flusher
// writes it: how many times it happened since the last flush.
type ExceptionSample struct {
	Fingerprint string
	Type        string
	Message     string
	// Location is the first application frame, as "func (file:line)".
	Location string
	// Stack is the latest stack, with application frames marked.
	Stack     []Frame
	Count     int64
	FirstSeen time.Time
	LastSeen  time.Time
}

// ExceptionGroup is an exception and its occurrences over a query's range.
type ExceptionGroup struct {
	ExceptionSample
	// Total is the occurrences over the query's range; Count is over all
	// time.
	Total int64
}

// Batch is what one flush writes.
type Batch struct {
	Buckets    []Bucket
	Entries    []Entry
	Exceptions []ExceptionSample
}

// Query selects rollups, entries, or exceptions over [From, To).
type Query struct {
	Metric Metric
	// Key limits the query to one key; "" is every key.
	Key    string
	Period time.Duration
	From   time.Time
	To     time.Time
	// Limit caps the rows of TopSlow and Exceptions; 0 is 10.
	Limit int
}

// LimitOr returns q.Limit, or def when it is not positive.
func (q Query) LimitOr(def int) int {
	if q.Limit > 0 {
		return q.Limit
	}
	return def
}

// Store keeps rollups, slow entries, and exception groups. Methods are
// called from many goroutines.
type Store interface {
	// WriteBuckets merges b's buckets into those stored (adding counts,
	// keeping the larger Max and the newer Last), appends its entries, and
	// merges its exceptions by fingerprint.
	WriteBuckets(ctx context.Context, b *Batch) error
	// QueryRollups returns the buckets of q.Metric and q.Period that start
	// in q's range, oldest first.
	QueryRollups(ctx context.Context, q Query) ([]Bucket, error)
	// TopSlow groups the slow entries of q.Metric in q's range by key,
	// slowest first.
	TopSlow(ctx context.Context, q Query) ([]SlowGroup, error)
	// Exceptions returns the exception groups seen in q's range, the most
	// frequent first, with Total counted from the q.Period rollups.
	Exceptions(ctx context.Context, q Query) ([]ExceptionGroup, error)
	// PruneBefore deletes everything older than t.
	PruneBefore(ctx context.Context, t time.Time) error
}
