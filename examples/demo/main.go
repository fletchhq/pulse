// Command demo serves a Sight panel with the Pulse plugin at
// http://127.0.0.1:8090/admin/pages/pulse, fed by a small shop API and a
// generator that calls it. The traffic, queries, jobs, and errors are
// synthetic; the runtime gauges are the demo process's own.
//
// Everyone is signed in as an owner: the demo authenticator is for local
// use only. FLETCH_ADDR (or PORT) sets the address.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/fletchhq/fletch/auth"
	"github.com/fletchhq/fletch/auth/rbac"
	"github.com/fletchhq/pulse"
	"github.com/fletchhq/pulse/pulsesight"
	"github.com/fletchhq/sight"
)

type demoAuth struct{}

func (demoAuth) Authenticate(*http.Request) (string, error) { return "demo", nil }
func (demoAuth) Describe() auth.Description                 { return auth.Description{Provider: "demo"} }

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	store := pulse.NewMemoryStore()
	backfill(store, 6*time.Hour)
	rec := pulse.New(store, pulse.WithFlushInterval(2*time.Second), pulse.WithSlowThreshold(pulse.Requests, 400*time.Millisecond))
	rec.Start(ctx)
	rec.StartRuntimeSampler(ctx, 5*time.Second)

	pol, err := rbac.NewPolicy(rbac.Role{Name: "owner", Permissions: []rbac.Permission{"*"}})
	if err != nil {
		log.Fatal(err)
	}
	panel := sight.New("admin",
		sight.WithBrand(sight.Brand{Name: "Pulse demo"}),
		sight.WithAuth(demoAuth{}),
		sight.WithSubject(func(context.Context, string) (rbac.Subject, error) {
			return rbac.Subject{Roles: []string{"owner"}, Attrs: map[string]any{"name": "Demo Owner"}}, nil
		}),
		sight.WithPolicy(pol),
		sight.WithCSRFSecret([]byte(envOr("CSRF_SECRET", "demo-csrf-secret-change-me-0123456789"))),
		sight.WithPlugins(pulsesight.Plugin(store, pulsesight.WithRecorder(rec))),
	)

	mux := http.NewServeMux()
	if err := sight.Mount(mux, panel); err != nil {
		log.Fatal(err)
	}
	mux.Handle(pulsesight.StylesheetPath, pulsesight.StylesheetHandler())
	api := shopAPI(rec)
	mux.Handle("/api/", pulse.HTTPMiddleware(rec)(api))
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/admin/pages/pulse", http.StatusFound)
	})

	go generate(ctx, rec, pulse.HTTPMiddleware(rec)(api))

	addr := envOr("FLETCH_ADDR", "")
	if addr == "" {
		addr = "127.0.0.1:" + envOr("PORT", "8090")
	}
	srv := &http.Server{Addr: addr, Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(sctx)
	}()
	log.Printf("pulse demo on http://%s/admin/pages/pulse", addr)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
	_ = rec.Close(context.Background())
}

var errOutOfStock = errors.New("inventory: item out of stock")

func shopAPI(rec *pulse.Recorder) http.Handler {
	mux := http.NewServeMux()
	query := func(r *http.Request, sql string, d time.Duration, err error) {
		rec.RecordQuery(r.Context(), sql, d, err)
	}
	mux.HandleFunc("GET /api/orders/{id}", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		_, hit := pulse.TrackCache(rec, "order:", func() (string, bool) { return id, rand.IntN(5) != 0 })
		if !hit {
			query(r, "SELECT * FROM orders WHERE id = "+id, jitter(4*time.Millisecond), nil)
		}
		fmt.Fprintf(w, `{"id":%q}`, id)
	})
	mux.HandleFunc("GET /api/products", func(w http.ResponseWriter, r *http.Request) {
		query(r, "SELECT id, name, price_cents FROM products WHERE active = true ORDER BY name LIMIT 50", jitter(9*time.Millisecond), nil)
		_, _ = io.WriteString(w, "[]")
	})
	mux.HandleFunc("POST /api/checkout", func(w http.ResponseWriter, r *http.Request) {
		d := jitter(120 * time.Millisecond)
		if rand.IntN(12) == 0 {
			d = 600*time.Millisecond + jitter(400*time.Millisecond)
			query(r, "SELECT SUM(total_cents) FROM orders o JOIN order_lines l ON l.order_id = o.id WHERE o.customer_id = 77 GROUP BY o.id", d, nil)
		}
		time.Sleep(d / 10)
		if rand.IntN(25) == 0 {
			rec.RecordException(r.Context(), fmt.Errorf("checkout: %w", errOutOfStock), nil)
			http.Error(w, "out of stock", http.StatusConflict)
			return
		}
		query(r, "INSERT INTO orders (customer_id, total_cents) VALUES ($1, $2)", jitter(3*time.Millisecond), nil)
		w.WriteHeader(http.StatusCreated)
	})
	mux.HandleFunc("GET /api/reports/{id}", func(_ http.ResponseWriter, r *http.Request) {
		panic("reports: no renderer for report " + r.PathValue("id"))
	})
	return mux
}

// generate calls the shop API through the Pulse middleware and records the
// jobs, queue depth, and outbound calls a shop would make.
func generate(ctx context.Context, rec *pulse.Recorder, h http.Handler) {
	t := time.NewTicker(150 * time.Millisecond)
	defer t.Stop()
	for i := 0; ; i++ {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		var req *http.Request
		switch n := rand.IntN(20); {
		case n < 10:
			req = httptest.NewRequest(http.MethodGet, "/api/orders/"+strconv.Itoa(1000+rand.IntN(500)), nil)
		case n < 16:
			req = httptest.NewRequest(http.MethodGet, "/api/products", nil)
		case n < 19:
			req = httptest.NewRequest(http.MethodPost, "/api/checkout", nil)
		default:
			req = httptest.NewRequest(http.MethodGet, "/api/missing/"+strconv.Itoa(rand.IntN(9)), nil)
		}
		h.ServeHTTP(httptest.NewRecorder(), req)
		if i%40 == 0 {
			func() {
				defer func() { _ = recover() }()
				h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/api/reports/9", nil))
			}()
		}
		if i%3 == 0 {
			var err error
			if rand.IntN(15) == 0 {
				err = errors.New("smtp: connection reset")
			}
			rec.RecordJob("mail", "mail.receipt", jitter(80*time.Millisecond), err)
			rec.RecordJob("default", "search.reindex", jitter(300*time.Millisecond), nil)
		}
		if i%10 == 0 {
			rec.RecordQueueDepth("mail", int64(rand.IntN(30)))
			rec.RecordQueueDepth("default", int64(rand.IntN(6)))
			status := 200
			if rand.IntN(10) == 0 {
				status = 502
			}
			rec.RecordOutbound(http.MethodPost, "api.stripe.com", status, jitter(250*time.Millisecond), nil)
			rec.RecordOutbound(http.MethodGet, "hooks.slack.com", 200, jitter(90*time.Millisecond), nil)
		}
	}
}

// backfill writes span of synthetic history into store so the charts
// have something to show on first load.
func backfill(store pulse.Store, span time.Duration) {
	end := time.Now()
	at := end.Add(-span)
	rec := pulse.New(store, pulse.WithClock(func() time.Time { return at }), pulse.WithBufferSize(1<<16),
		pulse.WithSlowThreshold(pulse.Requests, 400*time.Millisecond))
	ctx := context.Background()
	for ; at.Before(end); at = at.Add(time.Minute) {
		load := 20 + rand.IntN(25)
		if at.Hour()%3 == 0 {
			load += 30
		}
		for range load {
			status := 200
			if rand.IntN(60) == 0 {
				status = 500
			}
			rec.RecordRequest("GET /api/orders/{id}", status, jitter(25*time.Millisecond), "GET /api/orders/1042")
		}
		for range load / 3 {
			rec.RecordRequest("GET /api/products", 200, jitter(40*time.Millisecond), "GET /api/products")
			rec.RecordQuery(ctx, "SELECT id, name, price_cents FROM products WHERE active = true ORDER BY name LIMIT 50", jitter(9*time.Millisecond), nil)
			rec.RecordCache("get", "order:", rand.IntN(5) != 0)
		}
		if rand.IntN(4) == 0 {
			rec.RecordRequest("POST /api/checkout", 200, 500*time.Millisecond+jitter(600*time.Millisecond), "POST /api/checkout")
		}
		rec.RecordJob("mail", "mail.receipt", jitter(80*time.Millisecond), nil)
		rec.RecordQueueDepth("mail", int64(rand.IntN(30)))
		if rand.IntN(30) == 0 {
			rec.RecordException(ctx, fmt.Errorf("checkout: %w", errOutOfStock), nil)
		}
		_ = rec.Flush(ctx)
	}
}

func jitter(d time.Duration) time.Duration {
	return d/2 + time.Duration(rand.Int64N(int64(d)))
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}
