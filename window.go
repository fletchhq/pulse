package pulse

import (
	"cmp"
	"context"
	"slices"
	"time"
)

// Window is a period a dashboard shows, read from rollups of Period.
type Window struct {
	Key    string
	Label  string
	Span   time.Duration
	Period time.Duration
}

// The windows a dashboard offers.
var (
	Window1h  = Window{Key: "1h", Label: "1h", Span: time.Hour, Period: Minute}
	Window6h  = Window{Key: "6h", Label: "6h", Span: 6 * time.Hour, Period: Minute}
	Window24h = Window{Key: "24h", Label: "24h", Span: Day, Period: Hour}
	Window7d  = Window{Key: "7d", Label: "7d", Span: 7 * Day, Period: Hour}
)

// Windows lists the windows, shortest first.
var Windows = []Window{Window1h, Window6h, Window24h, Window7d}

// ParseWindow returns the window keyed key, or Window1h.
func ParseWindow(key string) Window {
	for _, w := range Windows {
		if w.Key == key {
			return w
		}
	}
	return Window1h
}

// Query returns the query of m's rollups over w ending at now: the Span
// before now, widened to whole periods.
func (w Window) Query(m Metric, now time.Time) Query {
	to := now.Truncate(w.Period).Add(w.Period)
	return Query{Metric: m, Period: w.Period, From: to.Add(-w.Span), To: to}
}

// Stats is the rollups of one key, or of every key, over a window.
type Stats struct {
	Key          string
	Count        int64
	Failed       int64
	ClientErrors int64
	Slow         int64
	Sum          int64
	Max          int64
	Samples      int64
	// Last is the newest value of a gauge, and LastAt the start of its
	// bucket.
	Last   int64
	LastAt time.Time
	Hist   Histogram
}

func (s *Stats) add(b *Bucket) {
	s.Count += b.Count
	s.Failed += b.Failed
	s.ClientErrors += b.ClientErrors
	s.Slow += b.Slow
	s.Sum += b.Sum
	s.Max = max(s.Max, b.Max)
	s.Hist.Merge(&b.Hist)
	if !b.Start.Before(s.LastAt) {
		s.Last, s.LastAt = b.Last, b.Start
	}
}

// Avg is the mean duration.
func (s Stats) Avg() time.Duration {
	if s.Count == 0 {
		return 0
	}
	return time.Duration(s.Sum / s.Count)
}

// MaxDuration is Max as a duration.
func (s Stats) MaxDuration() time.Duration { return time.Duration(s.Max) }

// Quantile estimates the q-quantile duration, at most Max.
func (s Stats) Quantile(q float64) time.Duration { return s.Hist.Quantile(q, time.Duration(s.Max)) }

// FailRate is Failed over Count, from 0 to 1.
func (s Stats) FailRate() float64 {
	if s.Count == 0 {
		return 0
	}
	return float64(s.Failed) / float64(s.Count)
}

// Summarize groups buckets by key, the busiest key first.
func Summarize(buckets []Bucket) []Stats {
	idx := map[string]int{}
	var out []Stats
	for i := range buckets {
		b := &buckets[i]
		j, ok := idx[b.Key]
		if !ok {
			j = len(out)
			idx[b.Key] = j
			out = append(out, Stats{Key: b.Key})
		}
		out[j].add(b)
	}
	slices.SortFunc(out, func(a, b Stats) int { return cmp.Or(cmp.Compare(b.Count, a.Count), cmp.Compare(a.Key, b.Key)) })
	return out
}

// Total adds up every bucket.
func Total(buckets []Bucket) Stats {
	var s Stats
	for i := range buckets {
		s.add(&buckets[i])
	}
	return s
}

// Series returns one value per period of w ending at now, oldest first:
// value applied to the buckets that start in that period.
func Series(buckets []Bucket, w Window, now time.Time, value func(Stats) int64) []int64 {
	q := w.Query("", now)
	n := int(w.Span / w.Period)
	per := make([]Stats, n)
	for i := range buckets {
		b := &buckets[i]
		k := int(b.Start.Sub(q.From) / w.Period)
		if k >= 0 && k < n {
			per[k].add(b)
		}
	}
	out := make([]int64, n)
	for i, s := range per {
		out[i] = value(s)
	}
	return out
}

// Overview is the headline figures of a window.
type Overview struct {
	Window   Window
	Requests Stats
	// PerMinute is the mean requests per minute over the window.
	PerMinute    float64
	Queries      Stats
	Jobs         Stats
	Cache        Stats
	Outbound     Stats
	Exceptions   int64
	QueueDepth   int64
	HeapInuse    int64
	Goroutines   int64
	RequestTrend []int64
}

// LoadOverview reads the headline figures of w ending at now from s.
func LoadOverview(ctx context.Context, s Store, w Window, now time.Time) (*Overview, error) {
	o := &Overview{Window: w}
	read := func(m Metric) ([]Bucket, error) { return s.QueryRollups(ctx, w.Query(m, now)) }
	reqs, err := read(Requests)
	if err != nil {
		return nil, err
	}
	o.Requests = Total(reqs)
	o.PerMinute = float64(o.Requests.Count) / w.Span.Minutes()
	o.RequestTrend = Series(reqs, w, now, func(s Stats) int64 { return s.Count })
	for _, x := range []struct {
		m   Metric
		dst *Stats
	}{{Queries, &o.Queries}, {Jobs, &o.Jobs}, {Cache, &o.Cache}, {Outbound, &o.Outbound}} {
		bs, err := read(x.m)
		if err != nil {
			return nil, err
		}
		*x.dst = Total(bs)
	}
	exc, err := read(Exceptions)
	if err != nil {
		return nil, err
	}
	o.Exceptions = Total(exc).Count
	depth, err := read(QueueDepth)
	if err != nil {
		return nil, err
	}
	for _, q := range Summarize(depth) {
		o.QueueDepth += q.Last
	}
	rt, err := read(Runtime)
	if err != nil {
		return nil, err
	}
	for _, g := range Summarize(rt) {
		switch g.Key {
		case HeapInuse:
			o.HeapInuse = g.Last
		case Goroutines:
			o.Goroutines = g.Last
		}
	}
	return o, nil
}
