package pulsesight

import (
	"context"
	"log/slog"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/fletchhq/fletch/crest"
	"github.com/fletchhq/fletch/live"
	"github.com/fletchhq/pulse"
	"github.com/fletchhq/sight/ui"
)

// Link is one entry of the window selector or the section tabs.
type Link struct {
	Label   string
	Href    string
	Current bool
}

func (l Link) aria() string {
	if l.Current {
		return "page"
	}
	return "false"
}

// PageHead is the heading of a Pulse page: its title, what it covers, the
// window selector, and the section tabs.
type PageHead struct {
	Data Head
}

// Head is what a PageHead shows.
type Head struct {
	Title   string
	Lead    string
	Windows []Link
	Tabs    []Link
}

// Cell is one cell of a RankCard row. Title is the full text when Text is
// cut short; Tone colors it, such as "danger" for failures.
type Cell struct {
	Text    string
	Title   string
	Href    string
	Numeric bool
	Mono    bool
	Tone    string
}

func (c Cell) class() string {
	var cls []string
	if c.Numeric {
		cls = append(cls, "num")
	}
	if c.Mono || c.Numeric {
		cls = append(cls, "mono")
	}
	if c.Tone != "" {
		cls = append(cls, "pulse-tone-"+c.Tone)
	}
	return strings.Join(cls, " ")
}

// Row is one row of a RankCard.
type Row struct {
	Cells []Cell
}

// Panel is a ranked table on a Pulse page.
type Panel struct {
	Key       string
	Title     string
	Href      string
	LinkLabel string
	Columns   []ui.Column
	Rows      []Row
	Empty     string
	Wide      bool
}

// RankCard renders a Panel.
type RankCard struct {
	Data Panel
}

func (r RankCard) class() string {
	if r.Data.Wide {
		return "card table-card pulse-card pulse-wide"
	}
	return "card table-card pulse-card"
}

func (r RankCard) headID() string { return "pulse-" + r.Data.Key + "-title" }

// Trend is the bar chart of a Pulse page.
type Trend struct {
	Title string
	Note  string
	Chart crest.Component
}

// FrameView is one stack frame as the exceptions page shows it.
type FrameView struct {
	Func string
	Loc  string
	App  bool
}

// ExceptionView is one exception group as the exceptions page shows it.
type ExceptionView struct {
	Fingerprint string
	Type        string
	Message     string
	Location    string
	Total       string
	Rate        string
	AllTime     string
	FirstSeen   string
	FirstTitle  string
	LastSeen    string
	LastTitle   string
	AppFrames   int
	Frames      []FrameView
}

func (e ExceptionView) summary() string {
	return "Stack trace: " + strconv.Itoa(e.AppFrames) + " app of " + strconv.Itoa(len(e.Frames)) + " frames"
}

// Page is a Pulse page of the panel. Which one depends on its slug.
type Page struct {
	p    *plugin
	view string

	Head           Head
	Error          string
	KPIs           []ui.WidgetData
	Trend          Trend
	Panels         []Panel
	ShowExceptions bool
	Exceptions     []ExceptionView
}

// Mount loads the page's figures for the window in the query string.
func (v *Page) Mount(c *live.Ctx) error {
	r := c.Request()
	w := pulse.ParseWindow(r.URL.Query().Get("window"))
	now := v.p.now()
	base := strings.TrimSuffix(r.URL.Path, v.view)
	v.Head = v.head(base, w)
	if err := v.load(c, w, now, base); err != nil {
		slog.ErrorContext(c, "pulse: page failed to load", "page", v.view, "err", err)
		v.Error = "Pulse could not read its store. The error is in the server log."
	}
	return nil
}

func (v *Page) head(base string, w pulse.Window) Head {
	h := Head{}
	for _, s := range pageSpecs {
		if s.slug == v.view {
			h.Title = s.title
		}
		h.Tabs = append(h.Tabs, Link{Label: s.nav, Href: base + s.slug + "?window=" + url.QueryEscape(w.Key), Current: s.slug == v.view})
	}
	for _, x := range pulse.Windows {
		h.Windows = append(h.Windows, Link{Label: x.Label, Href: base + v.view + "?window=" + url.QueryEscape(x.Key), Current: x.Key == w.Key})
	}
	h.Lead = windowText(w)
	if rec := v.p.rec; rec != nil {
		h.Lead += " · sampling " + fmtPercent(rec.SampleRate())
		if d := rec.Dropped(); d > 0 {
			h.Lead += " · " + fmtCount(int64(min(d, 1<<62))) + " events dropped"
		}
	}
	return h
}

func windowText(w pulse.Window) string {
	switch w.Key {
	case "1h":
		return "Last hour, by minute"
	case "6h":
		return "Last 6 hours, by minute"
	case "24h":
		return "Last 24 hours, by hour"
	}
	return "Last 7 days, by hour"
}

func (v *Page) load(ctx context.Context, w pulse.Window, now time.Time, base string) error {
	l := &loader{ctx: ctx, s: v.p.store, w: w, now: now, base: base}
	switch v.view {
	case slugRequests:
		return l.requests(v)
	case slugQueries:
		return l.queries(v)
	case slugJobs:
		return l.jobs(v)
	case slugExceptions:
		return l.exceptions(v)
	}
	return l.overview(v)
}

type loader struct {
	ctx  context.Context
	s    pulse.Store
	w    pulse.Window
	now  time.Time
	base string
}

func (l *loader) rollups(m pulse.Metric) ([]pulse.Bucket, error) {
	return l.s.QueryRollups(l.ctx, l.w.Query(m, l.now))
}

func (l *loader) slow(m pulse.Metric, limit int) ([]pulse.SlowGroup, error) {
	q := l.w.Query(m, l.now)
	q.Limit = limit
	return l.s.TopSlow(l.ctx, q)
}

func (l *loader) excs(limit int) ([]pulse.ExceptionGroup, error) {
	q := l.w.Query(pulse.Exceptions, l.now)
	q.Limit = limit
	return l.s.Exceptions(l.ctx, q)
}

func (l *loader) link(slug string) string {
	return l.base + slug + "?window=" + url.QueryEscape(l.w.Key)
}

func (l *loader) perMinute(n int64) float64 { return float64(n) / l.w.Span.Minutes() }

func (l *loader) trend(id, title, noun string, bs []pulse.Bucket) Trend {
	vals := pulse.Series(bs, l.w, l.now, func(s pulse.Stats) int64 { return s.Count })
	var peak, total int64
	for _, x := range vals {
		peak, total = max(peak, x), total+x
	}
	unit := "minute"
	if l.w.Period == pulse.Hour {
		unit = "hour"
	}
	desc := strings.ToUpper(noun[:1]) + noun[1:] + " per " + unit + ", " + windowText(l.w) + ": " + fmtCount(total) + " in all, peak " + fmtCount(peak) + "."
	start := "-" + l.w.Label
	return Trend{
		Title: title,
		Note:  fmtCount(total) + " " + noun + " · peak " + fmtCount(peak) + "/" + unit,
		Chart: barsSVG(id, title, desc, vals, start, "now"),
	}
}

func kpi(key, title, value, compare string) ui.WidgetData {
	return ui.WidgetData{Key: key, Kind: "value", Title: title, Value: value, Compare: compare, Width: 1}
}

func failTone(n int64) string {
	if n > 0 {
		return "danger"
	}
	return ""
}

func numCell(s string) Cell  { return Cell{Text: s, Numeric: true} }
func monoCell(s string) Cell { return Cell{Text: s, Title: s, Mono: true} }

func cut(s string, n int) string {
	if len([]rune(s)) <= n {
		return s
	}
	return string([]rune(s)[:n-1]) + "…"
}

func (l *loader) overview(v *Page) error {
	o, err := pulse.LoadOverview(l.ctx, l.s, l.w, l.now)
	if err != nil {
		return err
	}
	cacheHit := "—"
	if o.Cache.Count > 0 {
		cacheHit = fmtPercent(1 - o.Cache.FailRate())
	}
	v.KPIs = []ui.WidgetData{
		kpi("kpi-rpm", "Throughput", fmtRate(o.PerMinute), fmtCount(o.Requests.Count)+" requests"),
		kpi("kpi-p95", "P95 latency", fmtDuration(o.Requests.Quantile(0.95)), "max "+fmtDuration(o.Requests.MaxDuration())),
		kpi("kpi-errors", "Error rate", fmtPercent(o.Requests.FailRate()), fmtCount(o.Requests.Failed)+" server errors"),
		kpi("kpi-cache", "Cache hit rate", cacheHit, fmtCount(o.Cache.Count)+" lookups"),
		kpi("kpi-queue", "Queue depth", fmtCount(o.QueueDepth), fmtCount(o.Jobs.Count)+" jobs run"),
		kpi("kpi-exceptions", "Exceptions", fmtCount(o.Exceptions), "in this window"),
		kpi("kpi-heap", "Heap in use", fmtBytes(o.HeapInuse), "latest sample"),
		kpi("kpi-goroutines", "Goroutines", fmtCount(o.Goroutines), "latest sample"),
	}
	reqs, err := l.rollups(pulse.Requests)
	if err != nil {
		return err
	}
	v.Trend = l.trend("pulse-trend-requests", "Requests", "requests", reqs)

	slowReq, err := l.slow(pulse.Requests, 5)
	if err != nil {
		return err
	}
	slowQ, err := l.slow(pulse.Queries, 5)
	if err != nil {
		return err
	}
	jobs, err := l.rollups(pulse.Jobs)
	if err != nil {
		return err
	}
	cache, err := l.rollups(pulse.Cache)
	if err != nil {
		return err
	}
	out, err := l.rollups(pulse.Outbound)
	if err != nil {
		return err
	}
	excs, err := l.excs(5)
	if err != nil {
		return err
	}
	depth, err := l.rollups(pulse.QueueDepth)
	if err != nil {
		return err
	}
	rt, err := l.rollups(pulse.Runtime)
	if err != nil {
		return err
	}
	v.Panels = []Panel{
		l.slowPanel("slow-requests", "Slow requests", "Route", slugRequests, slowReq, "No slow requests in this window.", false),
		l.slowPanel("slow-queries", "Slow queries", "Query", slugQueries, slowQ, "No slow queries in this window.", false),
		l.jobsPanel(jobs, 5, false),
		l.exceptionsPanel(excs),
		cachePanel(cache, 5),
		outboundPanel(out, 5),
		queuePanel(depth),
		runtimePanel(rt),
	}
	return nil
}

func (l *loader) slowPanel(key, title, label, slug string, gs []pulse.SlowGroup, empty string, wide bool) Panel {
	p := Panel{Key: key, Title: title, Href: l.link(slug), LinkLabel: "View all", Empty: empty, Wide: wide,
		Columns: []ui.Column{{Label: label}, {Label: "Count", Numeric: true}, {Label: "Slowest", Numeric: true}}}
	if wide {
		p.Href = ""
		p.Columns = append(p.Columns, ui.Column{Label: "Slowest example"}, ui.Column{Label: "Last seen", Numeric: true})
	}
	for _, g := range gs {
		row := Row{Cells: []Cell{monoCell(cut(g.Key, 90)), numCell(fmtCount(g.Count)), numCell(fmtDuration(g.Max))}}
		row.Cells[0].Title = g.Key
		if wide {
			row.Cells = append(row.Cells, monoCell(cut(g.Detail, 80)), Cell{Text: fmtAgo(g.Last, l.now), Title: fmtTime(g.Last), Numeric: true})
		}
		p.Rows = append(p.Rows, row)
	}
	return p
}

func splitJob(key string) (queue, kind string) {
	q, k, ok := strings.Cut(key, "/")
	if !ok {
		return "", key
	}
	return q, k
}

func (l *loader) jobsPanel(bs []pulse.Bucket, limit int, wide bool) Panel {
	p := Panel{Key: "jobs", Title: "Jobs", Href: l.link(slugJobs), LinkLabel: "View all", Empty: "No jobs ran in this window.", Wide: wide,
		Columns: []ui.Column{{Label: "Job"}, {Label: "Queue"}, {Label: "Processed", Numeric: true}, {Label: "Failed", Numeric: true}, {Label: "Avg", Numeric: true}}}
	if wide {
		p.Href = ""
		p.Columns = append(p.Columns, ui.Column{Label: "P95", Numeric: true}, ui.Column{Label: "Max", Numeric: true}, ui.Column{Label: "Slow", Numeric: true})
	}
	for i, s := range pulse.Summarize(bs) {
		if i == limit {
			break
		}
		q, k := splitJob(s.Key)
		row := Row{Cells: []Cell{monoCell(k), {Text: q}, numCell(fmtCount(s.Count)), {Text: fmtCount(s.Failed), Numeric: true, Tone: failTone(s.Failed)}, numCell(fmtDuration(s.Avg()))}}
		if wide {
			row.Cells = append(row.Cells, numCell(fmtDuration(s.Quantile(0.95))), numCell(fmtDuration(s.MaxDuration())), numCell(fmtCount(s.Slow)))
		}
		p.Rows = append(p.Rows, row)
	}
	return p
}

func (l *loader) exceptionsPanel(gs []pulse.ExceptionGroup) Panel {
	p := Panel{Key: "exceptions", Title: "Exceptions", Href: l.link(slugExceptions), LinkLabel: "View all", Empty: "No exceptions in this window.",
		Columns: []ui.Column{{Label: "Exception"}, {Label: "Count", Numeric: true}, {Label: "Last seen", Numeric: true}}}
	for _, g := range gs {
		label := g.Type + ": " + g.Message
		p.Rows = append(p.Rows, Row{Cells: []Cell{
			{Text: cut(label, 80), Title: label, Mono: true},
			{Text: fmtCount(g.Total), Numeric: true, Tone: "danger"},
			{Text: fmtAgo(g.LastSeen, l.now), Title: fmtTime(g.LastSeen), Numeric: true},
		}})
	}
	return p
}

func cachePanel(bs []pulse.Bucket, limit int) Panel {
	p := Panel{Key: "cache", Title: "Cache", Empty: "No cache lookups in this window.",
		Columns: []ui.Column{{Label: "Key"}, {Label: "Hits", Numeric: true}, {Label: "Misses", Numeric: true}, {Label: "Hit rate", Numeric: true}}}
	for i, s := range pulse.Summarize(bs) {
		if i == limit {
			break
		}
		p.Rows = append(p.Rows, Row{Cells: []Cell{monoCell(s.Key), numCell(fmtCount(s.Count - s.Failed)), numCell(fmtCount(s.Failed)), numCell(fmtPercent(1 - s.FailRate()))}})
	}
	return p
}

func outboundPanel(bs []pulse.Bucket, limit int) Panel {
	p := Panel{Key: "outbound", Title: "Outbound HTTP", Empty: "No outbound calls in this window.",
		Columns: []ui.Column{{Label: "Host"}, {Label: "Calls", Numeric: true}, {Label: "Failed", Numeric: true}, {Label: "P95", Numeric: true}, {Label: "Max", Numeric: true}}}
	for i, s := range pulse.Summarize(bs) {
		if i == limit {
			break
		}
		p.Rows = append(p.Rows, Row{Cells: []Cell{monoCell(s.Key), numCell(fmtCount(s.Count)), {Text: fmtCount(s.Failed), Numeric: true, Tone: failTone(s.Failed)},
			numCell(fmtDuration(s.Quantile(0.95))), numCell(fmtDuration(s.MaxDuration()))}})
	}
	return p
}

func queuePanel(bs []pulse.Bucket) Panel {
	p := Panel{Key: "queues", Title: "Queues", Empty: "No queue depth samples in this window.",
		Columns: []ui.Column{{Label: "Queue"}, {Label: "Waiting now", Numeric: true}, {Label: "Peak", Numeric: true}, {Label: "Average", Numeric: true}}}
	for _, s := range pulse.Summarize(bs) {
		avg := int64(0)
		if s.Count > 0 {
			avg = s.Sum / s.Count
		}
		p.Rows = append(p.Rows, Row{Cells: []Cell{monoCell(s.Key), numCell(fmtCount(s.Last)), numCell(fmtCount(s.Max)), numCell(fmtCount(avg))}})
	}
	return p
}

var runtimeGauges = []struct {
	key, label string
	bytes, dur bool
}{
	{pulse.HeapInuse, "Heap in use", true, false},
	{pulse.HeapAlloc, "Heap allocated", true, false},
	{pulse.Sys, "Memory from OS", true, false},
	{pulse.Goroutines, "Goroutines", false, false},
	{pulse.GCPause, "Last GC pause", false, true},
}

func runtimePanel(bs []pulse.Bucket) Panel {
	p := Panel{Key: "runtime", Title: "Runtime", Empty: "No runtime samples in this window. Start the runtime sampler to see memory and goroutines.",
		Columns: []ui.Column{{Label: "Gauge"}, {Label: "Now", Numeric: true}, {Label: "Peak", Numeric: true}, {Label: "Average", Numeric: true}}}
	by := map[string]pulse.Stats{}
	for _, s := range pulse.Summarize(bs) {
		by[s.Key] = s
	}
	for _, g := range runtimeGauges {
		s, ok := by[g.key]
		if !ok {
			continue
		}
		avg := int64(0)
		if s.Count > 0 {
			avg = s.Sum / s.Count
		}
		f := fmtCount
		switch {
		case g.bytes:
			f = fmtBytes
		case g.dur:
			f = func(n int64) string { return fmtDuration(time.Duration(n)) }
		}
		p.Rows = append(p.Rows, Row{Cells: []Cell{{Text: g.label}, numCell(f(s.Last)), numCell(f(s.Max)), numCell(f(avg))}})
	}
	return p
}

func (l *loader) requests(v *Page) error {
	bs, err := l.rollups(pulse.Requests)
	if err != nil {
		return err
	}
	t := pulse.Total(bs)
	rate4 := 0.0
	if t.Count > 0 {
		rate4 = float64(t.ClientErrors) / float64(t.Count)
	}
	v.KPIs = []ui.WidgetData{
		kpi("kpi-requests", "Requests", fmtCount(t.Count), fmtRate(l.perMinute(t.Count))),
		kpi("kpi-p50", "P50 latency", fmtDuration(t.Quantile(0.5)), "avg "+fmtDuration(t.Avg())),
		kpi("kpi-p95", "P95 latency", fmtDuration(t.Quantile(0.95)), "p99 "+fmtDuration(t.Quantile(0.99))),
		kpi("kpi-max", "Slowest", fmtDuration(t.MaxDuration()), fmtCount(t.Slow)+" slow requests"),
		kpi("kpi-5xx", "Server errors", fmtPercent(t.FailRate()), fmtCount(t.Failed)+" 5xx"),
		kpi("kpi-4xx", "Client errors", fmtPercent(rate4), fmtCount(t.ClientErrors)+" 4xx"),
	}
	v.Trend = l.trend("pulse-trend-requests", "Requests", "requests", bs)
	routes := Panel{Key: "routes", Title: "Routes", Wide: true, Empty: "No requests in this window.",
		Columns: []ui.Column{{Label: "Route"}, {Label: "Requests", Numeric: true}, {Label: "4xx", Numeric: true}, {Label: "5xx", Numeric: true},
			{Label: "Avg", Numeric: true}, {Label: "P95", Numeric: true}, {Label: "Max", Numeric: true}, {Label: "Slow", Numeric: true}}}
	for i, s := range pulse.Summarize(bs) {
		if i == 50 {
			break
		}
		routes.Rows = append(routes.Rows, Row{Cells: []Cell{monoCell(s.Key), numCell(fmtCount(s.Count)), numCell(fmtCount(s.ClientErrors)),
			{Text: fmtCount(s.Failed), Numeric: true, Tone: failTone(s.Failed)}, numCell(fmtDuration(s.Avg())), numCell(fmtDuration(s.Quantile(0.95))),
			numCell(fmtDuration(s.MaxDuration())), numCell(fmtCount(s.Slow))}})
	}
	slow, err := l.slow(pulse.Requests, 25)
	if err != nil {
		return err
	}
	v.Panels = []Panel{l.slowPanel("slow-requests", "Slow requests", "Route", slugRequests, slow, "No slow requests in this window.", true), routes}
	return nil
}

func (l *loader) queries(v *Page) error {
	bs, err := l.rollups(pulse.Queries)
	if err != nil {
		return err
	}
	t := pulse.Total(bs)
	v.KPIs = []ui.WidgetData{
		kpi("kpi-queries", "Queries", fmtCount(t.Count), fmtRate(l.perMinute(t.Count))),
		kpi("kpi-p95", "P95 duration", fmtDuration(t.Quantile(0.95)), "avg "+fmtDuration(t.Avg())),
		kpi("kpi-slow", "Slow queries", fmtCount(t.Slow), "slowest "+fmtDuration(t.MaxDuration())),
		kpi("kpi-failed", "Failed", fmtCount(t.Failed), fmtPercent(t.FailRate())+" of queries"),
	}
	v.Trend = l.trend("pulse-trend-queries", "Queries", "queries", bs)
	slow, err := l.slow(pulse.Queries, 25)
	if err != nil {
		return err
	}
	busy := Panel{Key: "busiest-queries", Title: "Busiest queries", Wide: true, Empty: "No queries in this window.",
		Columns: []ui.Column{{Label: "Query"}, {Label: "Executions", Numeric: true}, {Label: "Failed", Numeric: true}, {Label: "Avg", Numeric: true}, {Label: "P95", Numeric: true}, {Label: "Max", Numeric: true}}}
	for i, s := range pulse.Summarize(bs) {
		if i == 50 {
			break
		}
		c := monoCell(cut(s.Key, 90))
		c.Title = s.Key
		busy.Rows = append(busy.Rows, Row{Cells: []Cell{c, numCell(fmtCount(s.Count)), {Text: fmtCount(s.Failed), Numeric: true, Tone: failTone(s.Failed)},
			numCell(fmtDuration(s.Avg())), numCell(fmtDuration(s.Quantile(0.95))), numCell(fmtDuration(s.MaxDuration()))}})
	}
	sp := l.slowPanel("slow-queries", "Slow queries", "Query", slugQueries, slow, "No slow queries in this window.", true)
	sp.Columns = append(sp.Columns[:3:3], sp.Columns[4])
	for i := range sp.Rows {
		sp.Rows[i].Cells = append(sp.Rows[i].Cells[:3:3], sp.Rows[i].Cells[4])
	}
	v.Panels = []Panel{sp, busy}
	return nil
}

func (l *loader) jobs(v *Page) error {
	bs, err := l.rollups(pulse.Jobs)
	if err != nil {
		return err
	}
	depth, err := l.rollups(pulse.QueueDepth)
	if err != nil {
		return err
	}
	t := pulse.Total(bs)
	var waiting int64
	for _, q := range pulse.Summarize(depth) {
		waiting += q.Last
	}
	v.KPIs = []ui.WidgetData{
		kpi("kpi-processed", "Processed", fmtCount(t.Count), fmtRate(l.perMinute(t.Count))),
		kpi("kpi-failed", "Failed", fmtCount(t.Failed), fmtPercent(t.FailRate())+" failure rate"),
		kpi("kpi-p95", "P95 duration", fmtDuration(t.Quantile(0.95)), "max "+fmtDuration(t.MaxDuration())),
		kpi("kpi-queue", "Queue depth", fmtCount(waiting), "waiting now"),
	}
	v.Trend = l.trend("pulse-trend-jobs", "Jobs processed", "jobs", bs)
	slow, err := l.slow(pulse.Jobs, 25)
	if err != nil {
		return err
	}
	sp := l.slowPanel("slow-jobs", "Slow jobs", "Job", slugJobs, slow, "No slow jobs in this window.", true)
	sp.Columns = append(sp.Columns[:3:3], sp.Columns[4])
	for i := range sp.Rows {
		sp.Rows[i].Cells = append(sp.Rows[i].Cells[:3:3], sp.Rows[i].Cells[4])
	}
	v.Panels = []Panel{l.jobsPanel(bs, 50, true), queuePanel(depth), sp}
	v.Panels[1].Wide = true
	return nil
}

func (l *loader) exceptions(v *Page) error {
	bs, err := l.rollups(pulse.Exceptions)
	if err != nil {
		return err
	}
	gs, err := l.excs(50)
	if err != nil {
		return err
	}
	t := pulse.Total(bs)
	v.KPIs = []ui.WidgetData{
		kpi("kpi-exceptions", "Exceptions", fmtCount(t.Count), fmtRate(l.perMinute(t.Count))),
		kpi("kpi-groups", "Groups", fmtCount(int64(len(gs))), "by type and location"),
	}
	v.Trend = l.trend("pulse-trend-exceptions", "Exceptions", "exceptions", bs)
	v.ShowExceptions = true
	for _, g := range gs {
		e := ExceptionView{
			Fingerprint: g.Fingerprint, Type: g.Type, Message: g.Message, Location: g.Location,
			Total: fmtCount(g.Total), Rate: fmtRate(l.perMinute(g.Total)), AllTime: fmtCount(g.Count),
			FirstSeen: fmtAgo(g.FirstSeen, l.now), FirstTitle: fmtTime(g.FirstSeen),
			LastSeen: fmtAgo(g.LastSeen, l.now), LastTitle: fmtTime(g.LastSeen),
		}
		if e.Location == "" {
			e.Location = "no application frame"
		}
		for _, f := range g.Stack {
			if f.App {
				e.AppFrames++
			}
			e.Frames = append(e.Frames, FrameView{Func: f.Func, Loc: f.File + ":" + strconv.Itoa(f.Line), App: f.App})
		}
		v.Exceptions = append(v.Exceptions, e)
	}
	return nil
}
