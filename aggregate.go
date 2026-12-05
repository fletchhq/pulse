package pulse

import (
	"cmp"
	"slices"
	"time"
	"unicode/utf8"
)

// OtherKey is the key that events past WithMaxKeys are folded into.
const OtherKey = "(other)"

type bucketID struct {
	metric Metric
	key    string
	period time.Duration
	start  int64
}

// aggregator folds the events of one flush into buckets. Only the
// flusher goroutine touches it.
type aggregator struct {
	cfg      *config
	buckets  map[bucketID]*Bucket
	keys     map[Metric]map[string]bool
	entries  []Entry
	excs     map[string]*ExceptionSample
	excOrder []string
}

func newAggregator(c *config) *aggregator {
	return &aggregator{cfg: c, buckets: map[bucketID]*Bucket{}, keys: map[Metric]map[string]bool{}, excs: map[string]*ExceptionSample{}}
}

func (a *aggregator) key(m Metric, k string) string {
	seen := a.keys[m]
	if seen == nil {
		seen = map[string]bool{}
		a.keys[m] = seen
	}
	if seen[k] {
		return k
	}
	if len(seen) >= a.cfg.maxKeys {
		return OtherKey
	}
	seen[k] = true
	return k
}

func (a *aggregator) add(e event) {
	if e.exc != nil {
		s := a.exception(e)
		e.key = s.Fingerprint
	}
	e.key = a.key(e.metric, e.key)
	if e.slow && len(a.entries) < a.cfg.maxEntries {
		a.entries = append(a.entries, Entry{Metric: e.metric, Key: e.key, At: e.at, Duration: e.dur, Detail: e.detail})
	}
	for _, p := range Periods {
		start := e.at.Truncate(p)
		id := bucketID{e.metric, e.key, p, start.UnixNano()}
		b := a.buckets[id]
		if b == nil {
			b = &Bucket{Metric: e.metric, Key: e.key, Period: p, Start: start.UTC()}
			a.buckets[id] = b
		}
		if e.gauge {
			b.Count++
			b.Sum += e.value
			b.Max = max(b.Max, e.value)
			b.Last = e.value
			continue
		}
		b.Max = max(b.Max, int64(e.dur))
		if e.slow {
			b.Slow++
		}
		w := e.weight
		if w == 0 {
			continue
		}
		b.Count += w
		if e.failed {
			b.Failed += w
		}
		if e.clientErr {
			b.ClientErrors += w
		}
		if e.metric != Cache && e.metric != Exceptions {
			b.Sum += int64(e.dur) * w
			b.Hist.Add(e.dur, w)
		}
	}
}

func (a *aggregator) exception(e event) *ExceptionSample {
	x := e.exc
	typ, msg := x.typ, x.msg
	frames := parseStack(x.stack, a.cfg.framework)
	loc := ""
	for _, f := range frames {
		if f.App {
			loc = f.Func + " (" + f.File + ":" + itoa(f.Line) + ")"
			break
		}
	}
	fp := exceptionFingerprint(typ, msg, frames)
	s := a.excs[fp]
	if s == nil {
		s = &ExceptionSample{Fingerprint: fp, Type: typ, FirstSeen: e.at.UTC()}
		a.excs[fp] = s
		a.excOrder = append(a.excOrder, fp)
	}
	s.Count++
	s.LastSeen = e.at.UTC()
	s.Message = truncate(msg, 1000)
	s.Location = loc
	s.Stack = frames
	return s
}

func (a *aggregator) batch() *Batch {
	b := &Batch{Entries: a.entries}
	for _, bk := range a.buckets {
		b.Buckets = append(b.Buckets, *bk)
	}
	slices.SortFunc(b.Buckets, func(x, y Bucket) int {
		return cmp.Or(cmp.Compare(x.Metric, y.Metric), cmp.Compare(x.Key, y.Key), cmp.Compare(x.Period, y.Period), x.Start.Compare(y.Start))
	})
	for _, fp := range a.excOrder {
		b.Exceptions = append(b.Exceptions, *a.excs[fp])
	}
	return b
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n] + "…"
}
