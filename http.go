package pulse

import (
	"bufio"
	"errors"
	"net"
	"net/http"
	"runtime/debug"
	"strings"
	"time"
)

// HTTPOption configures HTTPMiddleware.
type HTTPOption func(*httpConfig)

type httpConfig struct {
	route  func(*http.Request) string
	ignore []string
}

// WithRoute sets how requests are grouped. Default: the method and the
// ServeMux pattern that matched (Request.Pattern), else the method and the
// path with numeric and ID-like segments replaced by {id}.
func WithRoute(fn func(*http.Request) string) HTTPOption {
	return func(c *httpConfig) {
		if fn != nil {
			c.route = fn
		}
	}
}

// WithIgnorePaths skips requests whose path starts with one of prefixes,
// such as the admin panel that shows the dashboard.
func WithIgnorePaths(prefixes ...string) HTTPOption {
	return func(c *httpConfig) { c.ignore = append(c.ignore, prefixes...) }
}

// HTTPMiddleware records every request next serves: its route, status, and
// latency. A panic is recorded as an exception and a 500, then re-raised.
func HTTPMiddleware(rec *Recorder, opts ...HTTPOption) func(http.Handler) http.Handler {
	c := httpConfig{route: DefaultRoute}
	for _, o := range opts {
		if o != nil {
			o(&c)
		}
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			for _, p := range c.ignore {
				if strings.HasPrefix(r.URL.Path, p) {
					next.ServeHTTP(w, r)
					return
				}
			}
			sw := &statusWriter{ResponseWriter: w}
			start := time.Now()
			defer func() {
				d := time.Since(start)
				if v := recover(); v != nil {
					if v != http.ErrAbortHandler {
						rec.RecordException(r.Context(), &PanicError{Value: v}, debug.Stack())
					}
					rec.RecordRequest(c.route(r), http.StatusInternalServerError, d, r.Method+" "+r.URL.Path)
					panic(v)
				}
				rec.RecordRequest(c.route(r), sw.code(), d, r.Method+" "+r.URL.Path)
			}()
			next.ServeHTTP(sw, r)
		})
	}
}

// DefaultRoute is the default route of a request; see WithRoute.
func DefaultRoute(r *http.Request) string {
	if r.Pattern != "" {
		if strings.Contains(r.Pattern, " ") {
			return r.Pattern
		}
		return r.Method + " " + r.Pattern
	}
	return r.Method + " " + NormalizePath(r.URL.Path)
}

// NormalizePath replaces path segments that look like IDs (numbers, UUIDs,
// long hex or mixed alphanumeric tokens) with {id}.
func NormalizePath(p string) string {
	segs := strings.Split(p, "/")
	for i, s := range segs {
		if looksLikeID(s) {
			segs[i] = "{id}"
		}
	}
	return strings.Join(segs, "/")
}

func looksLikeID(s string) bool {
	if s == "" {
		return false
	}
	digits, hex, letters := 0, 0, 0
	for _, r := range s {
		switch {
		case r >= '0' && r <= '9':
			digits++
			hex++
		case r >= 'a' && r <= 'f' || r >= 'A' && r <= 'F':
			hex++
			letters++
		case r >= 'g' && r <= 'z' || r >= 'G' && r <= 'Z':
			letters++
		case r == '-' || r == '_':
		default:
			return false
		}
	}
	n := len(s)
	switch {
	case digits == n:
		return true
	case hex+strings.Count(s, "-") == n && n >= 16:
		return true
	case digits > 0 && letters > 0 && n >= 16:
		return true
	}
	return false
}

// statusWriter keeps the response status. It unwraps for
// http.ResponseController, so flushing and deadlines reach w.
type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(code int) {
	if w.status == 0 {
		w.status = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.ResponseWriter.Write(b)
}

func (w *statusWriter) Flush() {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	_ = http.NewResponseController(w.ResponseWriter).Flush()
}

func (w *statusWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	h, ok := w.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, errors.New("pulse: response writer cannot hijack")
	}
	if w.status == 0 {
		w.status = http.StatusSwitchingProtocols
	}
	return h.Hijack()
}

func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *statusWriter) code() int {
	if w.status == 0 {
		return http.StatusOK
	}
	return w.status
}

// NewTransport returns a RoundTripper that records every call base makes:
// its host, method, status, and duration. A nil base is
// http.DefaultTransport.
func NewTransport(rec *Recorder, base http.RoundTripper) http.RoundTripper {
	if base == nil {
		base = http.DefaultTransport
	}
	return &transport{rec: rec, base: base}
}

// WrapHTTPClient returns a copy of c, or of http.DefaultClient when c is
// nil, whose calls are recorded.
func WrapHTTPClient(rec *Recorder, c *http.Client) *http.Client {
	if c == nil {
		c = http.DefaultClient
	}
	cp := *c
	cp.Transport = NewTransport(rec, c.Transport)
	return &cp
}

type transport struct {
	rec  *Recorder
	base http.RoundTripper
}

func (t *transport) RoundTrip(req *http.Request) (*http.Response, error) {
	start := time.Now()
	res, err := t.base.RoundTrip(req)
	status := 0
	if res != nil {
		status = res.StatusCode
	}
	t.rec.RecordOutbound(req.Method, req.URL.Host, status, time.Since(start), err)
	return res, err
}
