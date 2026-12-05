// Package pulsesight shows Pulse telemetry in a Sight admin panel: an
// overview page, pages for requests, queries, jobs, and exceptions, and
// widgets on the panel's dashboard.
//
//	panel := sight.New("admin", ...,
//		sight.WithPlugins(pulsesight.Plugin(store, pulsesight.WithRecorder(rec))),
//	)
//	mux.Handle(pulsesight.StylesheetPath, pulsesight.StylesheetHandler())
//
// Every page and widget needs the "pulse:view" permission by default.
package pulsesight

import (
	"embed"
	"errors"
	"net/http"
	"time"

	"github.com/fletchhq/fletch/auth/rbac"
	"github.com/fletchhq/fletch/live"
	"github.com/fletchhq/pulse"
	"github.com/fletchhq/sight"
)

// StylesheetPath is where StylesheetHandler is expected by default.
const StylesheetPath = "/_pulse/pulse.css"

// DefaultPermission is the permission Pulse's pages and widgets need.
const DefaultPermission rbac.Permission = "pulse:view"

//go:embed pulse.css
var assets embed.FS

// StylesheetHandler serves Pulse's stylesheet. Mount it at StylesheetPath,
// or at the path given to WithStylesheetPath.
func StylesheetHandler() http.Handler {
	css, err := assets.ReadFile("pulse.css")
	if err != nil {
		panic(err)
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Content-Type", "text/css; charset=utf-8")
		w.Header().Set("Cache-Control", "public, max-age=3600")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		_, _ = w.Write(css)
	})
}

// Option configures the plugin.
type Option func(*plugin)

// WithGroup names the sidebar group of Pulse's pages. Default "Pulse".
func WithGroup(label string) Option {
	return func(p *plugin) {
		if label != "" {
			p.group = label
		}
	}
}

// WithPermission sets the permission Pulse's pages and widgets need.
// Default DefaultPermission.
func WithPermission(perm rbac.Permission) Option { return func(p *plugin) { p.perm = perm } }

// WithoutDashboard keeps Pulse's widgets off the panel's dashboard.
func WithoutDashboard() Option { return func(p *plugin) { p.dashboard = false } }

// WithPanelPath is the panel's mount path, which dashboard widgets link
// under. Default "/admin".
func WithPanelPath(path string) Option {
	return func(p *plugin) {
		if path != "" {
			p.panelPath = path
		}
	}
}

// WithRecorder shows the recorder's sample rate and dropped events.
func WithRecorder(r *pulse.Recorder) Option { return func(p *plugin) { p.rec = r } }

// WithClock sets the clock windows end at. Default time.Now.
func WithClock(now func() time.Time) Option {
	return func(p *plugin) {
		if now != nil {
			p.now = now
		}
	}
}

// WithStylesheetPath sets where the panel loads Pulse's stylesheet from.
// Default StylesheetPath.
func WithStylesheetPath(path string) Option { return func(p *plugin) { p.stylesheet = path } }

type plugin struct {
	store      pulse.Store
	rec        *pulse.Recorder
	group      string
	perm       rbac.Permission
	dashboard  bool
	panelPath  string
	stylesheet string
	now        func() time.Time
}

// Plugin returns the Sight plugin, with ID "pulse", that shows store.
func Plugin(store pulse.Store, opts ...Option) sight.Plugin {
	p := &plugin{store: store, group: "Pulse", perm: DefaultPermission, dashboard: true, panelPath: "/admin", stylesheet: StylesheetPath, now: time.Now}
	for _, o := range opts {
		if o != nil {
			o(p)
		}
	}
	return p
}

func (p *plugin) PluginID() string { return "pulse" }

// The page slugs, served at <panel>/pages/<slug>.
const (
	slugOverview   = "pulse"
	slugRequests   = "pulse-requests"
	slugQueries    = "pulse-queries"
	slugJobs       = "pulse-jobs"
	slugExceptions = "pulse-exceptions"
)

type pageSpec struct {
	slug, title, nav, icon string
}

var pageSpecs = []pageSpec{
	{slugOverview, "Pulse", "Overview", "zap"},
	{slugRequests, "Requests", "Requests", "trending-up"},
	{slugQueries, "Queries", "Queries", "columns"},
	{slugJobs, "Jobs", "Jobs", "package"},
	{slugExceptions, "Exceptions", "Exceptions", "circle-alert"},
}

func (p *plugin) Install(in *sight.Installer) error {
	if p.store == nil {
		return errors.New("pulsesight: nil store")
	}
	in.Nav(sight.Group(p.group, "zap"))
	in.Stylesheet(p.stylesheet)
	if p.dashboard {
		in.Dashboard(p.widgets()...)
	}
	var pages []sight.Registrable
	for i, s := range pageSpecs {
		view := s.slug
		opts := []sight.PageOption{sight.InGroup(p.group), sight.Icon(s.icon), sight.NavOrder(i)}
		if p.perm != "" {
			opts = append(opts, sight.Can(p.perm))
		}
		pages = append(pages, sight.CustomPage(s.slug, s.title, func() live.Component { return &Page{p: p, view: view} }, opts...))
	}
	return in.Register(pages...)
}
