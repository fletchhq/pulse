package pulsesight

import (
	"context"
	"time"

	"github.com/fletchhq/pulse"
	"github.com/fletchhq/sight"
)

// widgets are the metrics Pulse places on the panel's dashboard.
func (p *plugin) widgets() []*sight.Metric {
	pages := p.panelPath + "/pages/"
	ranges := []sight.RangeDef{sight.Today, sight.Days(7)}
	totals := func(ctx context.Context, m pulse.Metric, r sight.Range) (pulse.Stats, pulse.Stats, error) {
		period := pulse.Hour
		if r.To.Sub(r.From) > 2*pulse.Day {
			period = pulse.Day
		}
		read := func(rg sight.Range) (pulse.Stats, error) {
			bs, err := p.store.QueryRollups(ctx, pulse.Query{Metric: m, Period: period, From: rg.From, To: rg.To})
			return pulse.Total(bs), err
		}
		cur, err := read(r)
		if err != nil {
			return cur, cur, err
		}
		prev, err := read(r.Previous())
		return cur, prev, err
	}
	ms := []*sight.Metric{
		sight.ValueMetric("pulse-requests", "Requests", func(ctx context.Context, r sight.Range) (sight.ValueResult, error) {
			cur, prev, err := totals(ctx, pulse.Requests, r)
			return sight.ValueResult{Current: cur.Count, Previous: prev.Count}, err
		}).Ranges(ranges...).Link(pages+slugRequests, "Requests"),
		sight.ValueMetric("pulse-p95", "P95 latency", func(ctx context.Context, r sight.Range) (sight.ValueResult, error) {
			cur, prev, err := totals(ctx, pulse.Requests, r)
			return sight.ValueResult{Current: int64(cur.Quantile(0.95)), Previous: int64(prev.Quantile(0.95))}, err
		}).Ranges(ranges...).Format(func(n int64) string { return fmtDuration(time.Duration(n)) }).LowerIsBetter(),
		sight.ValueMetric("pulse-error-rate", "Server error rate", func(ctx context.Context, r sight.Range) (sight.ValueResult, error) {
			cur, prev, err := totals(ctx, pulse.Requests, r)
			return sight.ValueResult{Current: int64(cur.FailRate() * 10000), Previous: int64(prev.FailRate() * 10000)}, err
		}).Ranges(ranges...).Format(sight.FormatPercentBP).LowerIsBetter(),
		sight.TableWidget("pulse-exceptions", "Exceptions, last 24 hours", func(ctx context.Context) ([]pulse.ExceptionGroup, error) {
			now := p.now()
			return p.store.Exceptions(ctx, pulse.Query{Period: pulse.Hour, From: now.Add(-pulse.Day).Truncate(pulse.Hour), To: now.Truncate(pulse.Hour).Add(pulse.Hour), Limit: 5})
		},
			sight.Column[pulse.ExceptionGroup]{Label: "Exception", Cell: func(g *pulse.ExceptionGroup) string { return cut(g.Type+": "+g.Message, 70) }},
			sight.Column[pulse.ExceptionGroup]{Label: "Count", Numeric: true, Cell: func(g *pulse.ExceptionGroup) string { return fmtCount(g.Total) }},
			sight.Column[pulse.ExceptionGroup]{Label: "Last seen", Numeric: true, Cell: func(g *pulse.ExceptionGroup) string { return fmtAgo(g.LastSeen, p.now()) }},
		).Width(2).Link(pages+slugExceptions, "Exceptions"),
	}
	for _, m := range ms {
		m.Refresh(30 * time.Second)
		if p.perm != "" {
			m.Can(p.perm)
		}
	}
	return ms
}
