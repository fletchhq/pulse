package pulsesight_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/fletchhq/fletch/auth/rbac"
	"github.com/fletchhq/pulse"
	"github.com/fletchhq/pulse/pulsesight"
	"github.com/fletchhq/sight"
	"github.com/fletchhq/sight/sighttest"
)

var now = time.Date(2026, 12, 5, 12, 30, 0, 0, time.UTC)

var roles = []rbac.Role{
	{Name: "admin", Permissions: []rbac.Permission{"*"}},
	{Name: "watcher", Permissions: []rbac.Permission{"admin:access", "pulse:view"}},
	{Name: "clerk", Permissions: []rbac.Permission{"admin:access"}},
}

var subjects = map[string]rbac.Subject{
	"ada":   {Roles: []string{"admin"}},
	"wes":   {Roles: []string{"watcher"}},
	"clara": {Roles: []string{"clerk"}},
}

const appStack = `goroutine 9 [running]:
example.com/shop/orders.(*Service).Refund(0x1)
	/src/shop/orders/service.go:88 +0x2c
net/http.HandlerFunc.ServeHTTP(0x1)
	/usr/local/go/src/net/http/server.go:2294 +0x38
`

func seed(t *testing.T) (*pulse.MemoryStore, *pulse.Recorder) {
	t.Helper()
	s := pulse.NewMemoryStore(pulse.WithStoreClock(func() time.Time { return now }))
	at := now
	r := pulse.New(s, pulse.WithClock(func() time.Time { return at }))
	ctx := context.Background()
	for i := range 40 {
		at = now.Add(-time.Duration(i) * time.Minute)
		status := 200
		if i%8 == 0 {
			status = 500
		}
		r.RecordRequest("GET /orders/{id}", status, time.Duration(20+i)*time.Millisecond, "GET /orders/12")
		r.RecordQuery(ctx, "SELECT * FROM orders WHERE id = 12", 3*time.Millisecond, nil)
		r.RecordCache("get", "order:", i%4 != 0)
	}
	at = now
	r.RecordRequest("POST /checkout", 200, 1800*time.Millisecond, "POST /checkout")
	r.RecordQuery(ctx, "SELECT <b>x</b> FROM carts WHERE total > 100", 450*time.Millisecond, nil)
	r.RecordJob("mail", "mail.receipt", 40*time.Millisecond, nil)
	r.RecordJob("mail", "mail.receipt", 40*time.Millisecond, errors.New("smtp down"))
	r.RecordQueueDepth("mail", 7)
	r.RecordOutbound("POST", "api.stripe.com", 200, 300*time.Millisecond, nil)
	r.RecordException(ctx, errors.New("refund <script>alert(1)</script> failed"), []byte(appStack))
	r.SampleRuntime()
	if err := r.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	return s, r
}

func newPanel(t *testing.T, plugin sight.Plugin) *sighttest.Client {
	t.Helper()
	pol, err := rbac.NewPolicy(roles...)
	if err != nil {
		t.Fatal(err)
	}
	panel := sight.New("admin",
		sight.WithAuth(sighttest.Auth()),
		sight.WithSubject(sighttest.Subjects(subjects)),
		sight.WithSubjectTTL(0),
		sight.WithPolicy(pol),
		sight.WithCSRFSecret([]byte("pulse-test-csrf-secret-0123456789abcdef")),
		sight.WithClock(func() time.Time { return now }),
		sight.WithPlugins(plugin),
	)
	if !slices.Equal(panel.Plugins(), []string{"pulse"}) {
		t.Fatalf("Plugins() = %v", panel.Plugins())
	}
	if !slices.Contains(panel.Permissions(), pulsesight.DefaultPermission) {
		t.Errorf("Permissions() lacks %s", pulsesight.DefaultPermission)
	}
	mux := http.NewServeMux()
	if err := sight.Mount(mux, panel); err != nil {
		t.Fatal(err)
	}
	mux.Handle(pulsesight.StylesheetPath, pulsesight.StylesheetHandler())
	return sighttest.New(t, mux)
}

func wantStatus(t *testing.T, res *sighttest.Response, code int) {
	t.Helper()
	if res.Status != code {
		t.Fatalf("status %d, want %d\n%s", res.Status, code, res.Body)
	}
}

func TestPagesRender(t *testing.T) {
	s, rec := seed(t)
	c := newPanel(t, pulsesight.Plugin(s, pulsesight.WithRecorder(rec), pulsesight.WithClock(func() time.Time { return now })))
	for _, tc := range []struct {
		path string
		want []string
	}{
		{"/admin/pages/pulse", []string{
			"Throughput", "P95 latency", "Error rate", "Cache hit rate", "Queue depth", "Heap in use", "Goroutines",
			"Slow requests", "POST /checkout", "1.80s", "Slow queries", "mail.receipt", "api.stripe.com", "order:", "75.0%",
			"Runtime", `class="chart pulse-bars"`, `href="/admin/pages/pulse-requests?window=1h"`, "sampling 100.0%",
		}},
		{"/admin/pages/pulse-requests?window=6h", []string{"Routes", "GET /orders/{id}", "P50 latency", "Server errors", "Last 6 hours", `class="seg-btn active" href="/admin/pages/pulse-requests?window=6h" aria-current="page"`}},
		{"/admin/pages/pulse-queries", []string{"Busiest queries", "SELECT * FROM orders WHERE id = ?", "Slow queries"}},
		{"/admin/pages/pulse-jobs?window=24h", []string{"Processed", "mail.receipt", "Queues", "Last 24 hours"}},
		{"/admin/pages/pulse-exceptions?window=7d", []string{"Exception groups", "example.com/shop/orders.(*Service).Refund", "/src/shop/orders/service.go:88", "pulse-tag", "1 app of 2 frames"}},
	} {
		res := c.As("ada").Get(tc.path)
		wantStatus(t, res, http.StatusOK)
		for _, w := range tc.want {
			if !strings.Contains(res.Body, w) {
				t.Errorf("%s lacks %q", tc.path, w)
			}
		}
		for _, bad := range []string{"<script>alert(1)", "<b>x</b>"} {
			if strings.Contains(res.Body, bad) {
				t.Errorf("%s renders recorded text unescaped: %q", tc.path, bad)
			}
		}
		if !strings.Contains(res.Body, `href="`+pulsesight.StylesheetPath+`"`) {
			t.Errorf("%s does not load the Pulse stylesheet", tc.path)
		}
		if strings.Contains(res.Body, ` style="`) {
			t.Errorf("%s has an inline style attribute, which the panel's CSP blocks", tc.path)
		}
		csp := res.Header.Get("Content-Security-Policy")
		if !strings.Contains(csp, "script-src 'self' 'nonce-") || !strings.Contains(csp, "style-src 'self'") || strings.Contains(csp, "unsafe-") {
			t.Errorf("%s CSP = %q, want strict self+nonce scripts and self styles", tc.path, csp)
		}
		if strings.Contains(res.Body, "<script>") || strings.Contains(res.Body, " onclick=") {
			t.Errorf("%s has an inline script or handler", tc.path)
		}
	}
	res := c.As("ada").Get("/admin/pages/pulse-exceptions")
	if !strings.Contains(res.Body, "&lt;script&gt;alert(1)&lt;/script&gt;") {
		t.Error("the exception message is not shown escaped")
	}
}

func TestPagesNeedThePermission(t *testing.T) {
	s, _ := seed(t)
	c := newPanel(t, pulsesight.Plugin(s))
	wantStatus(t, c.As("wes").Get("/admin/pages/pulse"), http.StatusOK)
	for _, slug := range []string{"pulse", "pulse-requests", "pulse-queries", "pulse-jobs", "pulse-exceptions"} {
		wantStatus(t, c.As("clara").Get("/admin/pages/"+slug), http.StatusForbidden)
	}
	home := c.As("clara").Get("/admin").Body
	if strings.Contains(home, "/admin/pages/pulse") || strings.Contains(home, "Server error rate") {
		t.Error("a subject without pulse:view sees Pulse in the sidebar or on the dashboard")
	}
	wantStatus(t, c.Get("/admin/pages/pulse"), http.StatusUnauthorized)
}

func TestDashboardWidgetsAndNav(t *testing.T) {
	s, _ := seed(t)
	c := newPanel(t, pulsesight.Plugin(s, pulsesight.WithClock(func() time.Time { return now })))
	home := c.As("wes").Get("/admin")
	wantStatus(t, home, http.StatusOK)
	for _, w := range []string{"Requests", "P95 latency", "Server error rate", "Exceptions, last 24 hours", "refund", `href="/admin/pages/pulse"`, `href="/admin/pages/pulse-exceptions"`} {
		if !strings.Contains(home.Body, w) {
			t.Errorf("dashboard lacks %q", w)
		}
	}
	if strings.Contains(home.Body, "This widget could not load") {
		t.Error("a Pulse widget failed to load")
	}

	c = newPanel(t, pulsesight.Plugin(s, pulsesight.WithoutDashboard(), pulsesight.WithGroup("Telemetry")))
	home = c.As("ada").Get("/admin")
	if strings.Contains(home.Body, "Server error rate") {
		t.Error("WithoutDashboard still placed widgets")
	}
	if !strings.Contains(home.Body, "Telemetry") {
		t.Error("WithGroup did not name the sidebar group")
	}
}

type brokenStore struct{ pulse.Store }

func (brokenStore) QueryRollups(context.Context, pulse.Query) ([]pulse.Bucket, error) {
	return nil, errors.New("connection refused")
}

func TestStoreErrorShowsAnAlert(t *testing.T) {
	c := newPanel(t, pulsesight.Plugin(brokenStore{pulse.NewMemoryStore()}, pulsesight.WithoutDashboard()))
	res := c.As("ada").Get("/admin/pages/pulse")
	wantStatus(t, res, http.StatusOK)
	if !strings.Contains(res.Body, "Pulse could not read its store") || strings.Contains(res.Body, "connection refused") {
		t.Errorf("store error is not reported, or leaks its detail:\n%s", res.Body)
	}
}

func TestEmptyStoreRenders(t *testing.T) {
	c := newPanel(t, pulsesight.Plugin(pulse.NewMemoryStore()))
	res := c.As("ada").Get("/admin/pages/pulse")
	wantStatus(t, res, http.StatusOK)
	for _, w := range []string{"No slow requests in this window.", "No runtime samples"} {
		if !strings.Contains(res.Body, w) {
			t.Errorf("empty overview lacks %q", w)
		}
	}
	res = c.As("ada").Get("/admin/pages/pulse-exceptions")
	if !strings.Contains(res.Body, "No exceptions in this window.") {
		t.Error("empty exceptions page lacks its empty state")
	}
}

func TestInstallErrors(t *testing.T) {
	if err := sight.New("admin").Use(pulsesight.Plugin(nil)); err == nil || !strings.Contains(err.Error(), "nil store") {
		t.Errorf("nil store: %v", err)
	}
	err := sight.New("admin").Use(pulsesight.Plugin(pulse.NewMemoryStore(), pulsesight.WithStylesheetPath("https://cdn.example/p.css")))
	if err == nil || !strings.Contains(err.Error(), "same-origin") {
		t.Errorf("external stylesheet: %v", err)
	}
}

func TestStylesheetHandler(t *testing.T) {
	h := pulsesight.StylesheetHandler()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, pulsesight.StylesheetPath, nil))
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "text/css; charset=utf-8" || !strings.Contains(rec.Body.String(), ".pulse-grid") {
		t.Errorf("GET stylesheet: %d %q", rec.Code, rec.Header().Get("Content-Type"))
	}
	if !strings.Contains(rec.Body.String(), "var(--admin-") {
		t.Error("the stylesheet does not use Sight's tokens")
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, pulsesight.StylesheetPath, nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST stylesheet: %d", rec.Code)
	}
}
