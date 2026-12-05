package pulse

import (
	"cmp"
	"context"
	"slices"
	"sync"
	"time"
)

// MemoryOption configures a MemoryStore.
type MemoryOption func(*MemoryStore)

// WithRetention keeps rollups, entries, and exceptions this long. Default
// seven days. Minute rollups are kept at most a day.
func WithRetention(d time.Duration) MemoryOption {
	return func(s *MemoryStore) {
		if d > 0 {
			s.retention = d
		}
	}
}

// WithEntryLimit caps the slow entries kept per metric; the oldest go
// first. Default 1000.
func WithEntryLimit(n int) MemoryOption {
	return func(s *MemoryStore) {
		if n > 0 {
			s.entryLimit = n
		}
	}
}

// WithExceptionLimit caps the exception groups kept; the least recently
// seen go first. Default 500.
func WithExceptionLimit(n int) MemoryOption {
	return func(s *MemoryStore) {
		if n > 0 {
			s.excLimit = n
		}
	}
}

// WithStoreClock sets the clock retention is measured against. Default
// time.Now.
func WithStoreClock(now func() time.Time) MemoryOption {
	return func(s *MemoryStore) {
		if now != nil {
			s.now = now
		}
	}
}

// MemoryStore keeps rollups in memory, for a single node or tests. It
// forgets everything on restart.
type MemoryStore struct {
	mu         sync.RWMutex
	buckets    map[bucketID]*Bucket
	entries    map[Metric][]Entry
	excs       map[string]*ExceptionSample
	retention  time.Duration
	entryLimit int
	excLimit   int
	now        func() time.Time
	lastPrune  time.Time
}

var _ Store = (*MemoryStore)(nil)

// NewMemoryStore returns an empty MemoryStore.
func NewMemoryStore(opts ...MemoryOption) *MemoryStore {
	s := &MemoryStore{
		buckets: map[bucketID]*Bucket{}, entries: map[Metric][]Entry{}, excs: map[string]*ExceptionSample{},
		retention: 7 * Day, entryLimit: 1000, excLimit: 500, now: time.Now,
	}
	for _, o := range opts {
		if o != nil {
			o(s)
		}
	}
	return s
}

// WriteBuckets implements Store.
func (s *MemoryStore) WriteBuckets(_ context.Context, b *Batch) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range b.Buckets {
		bk := b.Buckets[i]
		id := bucketID{bk.Metric, bk.Key, bk.Period, bk.Start.UnixNano()}
		if cur := s.buckets[id]; cur != nil {
			cur.Merge(&bk)
		} else {
			bk.Start = bk.Start.UTC()
			s.buckets[id] = &bk
		}
	}
	for _, e := range b.Entries {
		list := append(s.entries[e.Metric], e)
		if over := len(list) - s.entryLimit; over > 0 {
			list = slices.Delete(list, 0, over)
		}
		s.entries[e.Metric] = list
	}
	for _, x := range b.Exceptions {
		cur := s.excs[x.Fingerprint]
		if cur == nil {
			cp := x
			s.excs[x.Fingerprint] = &cp
			continue
		}
		cur.Count += x.Count
		if x.FirstSeen.Before(cur.FirstSeen) {
			cur.FirstSeen = x.FirstSeen
		}
		if !x.LastSeen.Before(cur.LastSeen) {
			cur.LastSeen, cur.Message, cur.Location, cur.Stack = x.LastSeen, x.Message, x.Location, x.Stack
		}
	}
	s.evictExceptions()
	if now := s.now(); now.Sub(s.lastPrune) > time.Minute {
		s.lastPrune = now
		s.prune(now.Add(-s.retention), now.Add(-Day))
	}
	return nil
}

func (s *MemoryStore) evictExceptions() {
	over := len(s.excs) - s.excLimit
	if over <= 0 {
		return
	}
	all := make([]*ExceptionSample, 0, len(s.excs))
	for _, x := range s.excs {
		all = append(all, x)
	}
	slices.SortFunc(all, func(a, b *ExceptionSample) int { return a.LastSeen.Compare(b.LastSeen) })
	for _, x := range all[:over] {
		delete(s.excs, x.Fingerprint)
	}
}

// QueryRollups implements Store.
func (s *MemoryStore) QueryRollups(_ context.Context, q Query) ([]Bucket, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []Bucket
	for _, b := range s.buckets {
		if b.Metric == q.Metric && b.Period == q.Period && (q.Key == "" || b.Key == q.Key) && inRange(b.Start, q) {
			out = append(out, *b)
		}
	}
	slices.SortFunc(out, func(a, b Bucket) int { return cmp.Or(a.Start.Compare(b.Start), cmp.Compare(a.Key, b.Key)) })
	return out, nil
}

func inRange(t time.Time, q Query) bool {
	return !t.Before(q.From) && t.Before(q.To)
}

// TopSlow implements Store.
func (s *MemoryStore) TopSlow(_ context.Context, q Query) ([]SlowGroup, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	groups := map[string]*SlowGroup{}
	for _, e := range s.entries[q.Metric] {
		if !inRange(e.At, q) || q.Key != "" && e.Key != q.Key {
			continue
		}
		g := groups[e.Key]
		if g == nil {
			g = &SlowGroup{Key: e.Key}
			groups[e.Key] = g
		}
		g.Count++
		if e.Duration > g.Max {
			g.Max, g.Detail = e.Duration, e.Detail
		}
		if e.At.After(g.Last) {
			g.Last = e.At
		}
	}
	out := make([]SlowGroup, 0, len(groups))
	for _, g := range groups {
		out = append(out, *g)
	}
	slices.SortFunc(out, func(a, b SlowGroup) int { return cmp.Or(cmp.Compare(b.Max, a.Max), cmp.Compare(a.Key, b.Key)) })
	return out[:min(len(out), q.LimitOr(10))], nil
}

// Exceptions implements Store.
func (s *MemoryStore) Exceptions(_ context.Context, q Query) ([]ExceptionGroup, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	totals := map[string]int64{}
	for _, b := range s.buckets {
		if b.Metric == Exceptions && b.Period == q.Period && inRange(b.Start, q) {
			totals[b.Key] += b.Count
		}
	}
	var out []ExceptionGroup
	for fp, x := range s.excs {
		if x.LastSeen.Before(q.From) || !x.FirstSeen.Before(q.To) || q.Key != "" && fp != q.Key {
			continue
		}
		out = append(out, ExceptionGroup{ExceptionSample: *x, Total: totals[fp]})
	}
	slices.SortFunc(out, func(a, b ExceptionGroup) int {
		return cmp.Or(cmp.Compare(b.Total, a.Total), b.LastSeen.Compare(a.LastSeen), cmp.Compare(a.Fingerprint, b.Fingerprint))
	})
	return out[:min(len(out), q.LimitOr(10))], nil
}

// PruneBefore implements Store.
func (s *MemoryStore) PruneBefore(_ context.Context, t time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.prune(t, t)
	return nil
}

// prune drops what is older than t, and minute rollups older than minute.
func (s *MemoryStore) prune(t, minute time.Time) {
	for id, b := range s.buckets {
		end := b.Start.Add(b.Period)
		if !end.After(t) || b.Period == Minute && !end.After(minute) {
			delete(s.buckets, id)
		}
	}
	for m, list := range s.entries {
		s.entries[m] = slices.DeleteFunc(list, func(e Entry) bool { return e.At.Before(t) })
	}
	for fp, x := range s.excs {
		if x.LastSeen.Before(t) {
			delete(s.excs, fp)
		}
	}
}
