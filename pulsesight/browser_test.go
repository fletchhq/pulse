package pulsesight_test

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/fletchhq/pulse/pulsesight"
	"github.com/fletchhq/sight/sighttest"
)

// TestBrowser opens every Pulse page in headless Chrome, in the light and
// dark schemes and at desktop and phone widths, and fails on a console
// error, an uncaught error, a CSP violation, or horizontal overflow. It
// skips without Chrome (FLETCH_CHROME names the binary) unless CI=true.
// PULSE_SCREENSHOTS names a directory to save screenshots in.
func TestBrowser(t *testing.T) {
	if testing.Short() {
		t.Skip("browser test")
	}
	s, rec := seed(t)
	c := newPanel(t, pulsesight.Plugin(s, pulsesight.WithRecorder(rec), pulsesight.WithClock(func() time.Time { return now })))
	p := launchChrome(t)
	p.recordProblems()
	p.call("Network.enable", nil)
	p.call("Network.setExtraHTTPHeaders", map[string]any{"headers": map[string]string{sighttest.UserHeader: "ada"}})
	shots := os.Getenv("PULSE_SCREENSHOTS")
	bg := map[string]string{}
	for _, scheme := range []string{"light", "dark"} {
		p.call("Emulation.setEmulatedMedia", map[string]any{"features": []map[string]string{{"name": "prefers-color-scheme", "value": scheme}}})
		for _, width := range []int{1280, 390} {
			p.call("Emulation.setDeviceMetricsOverride", map[string]any{"width": width, "height": 900, "deviceScaleFactor": 1, "mobile": width < 600})
			for _, slug := range []string{"", "pulse-requests", "pulse-queries", "pulse-jobs", "pulse-exceptions"} {
				path := "/admin/pages/pulse"
				if slug != "" {
					path = "/admin/pages/" + slug
				}
				name := fmt.Sprintf("%s %s @%d", scheme, path, width)
				p.navigate(c.URL() + path + "?window=24h")
				p.waitFor(name+" stylesheet", `getComputedStyle(document.querySelector(".pulse-tabs")).overflowX`, "auto")
				if got := p.eval(`document.querySelector("h1") && document.querySelector("h1").textContent.trim().length > 0`); got != "true" {
					t.Errorf("%s: no heading", name)
				}
				if got := p.eval(`document.documentElement.scrollWidth <= window.innerWidth`); got != "true" {
					t.Errorf("%s: the page overflows horizontally (%s > innerWidth)", name, p.eval(`document.documentElement.scrollWidth`))
				}
				if slug == "" {
					bg[scheme] = p.eval(`getComputedStyle(document.querySelector(".card")).backgroundColor`)
					if got := p.eval(`document.querySelectorAll("svg.pulse-bars rect.bar").length > 0`); got != "true" {
						t.Errorf("%s: the trend chart has no bars", name)
					}
				}
				if got := p.eval(`JSON.stringify(window.problems)`); got != "[]" {
					t.Errorf("%s: page problems: %s", name, got)
				}
				if shots != "" {
					file := strings.Trim(strings.ReplaceAll(path, "/", "-"), "-")
					p.screenshot(filepath.Join(shots, fmt.Sprintf("%s-%s-%d.png", file, scheme, width)))
				}
			}
		}
	}
	if bg["light"] == bg["dark"] {
		t.Errorf("cards have the same background in light and dark: %s", bg["light"])
	}
}

func findChrome(t *testing.T) string {
	t.Helper()
	if p := os.Getenv("FLETCH_CHROME"); p != "" {
		return p
	}
	for _, name := range []string{"google-chrome", "google-chrome-stable", "chromium", "chromium-browser"} {
		if p, err := exec.LookPath(name); err == nil {
			return p
		}
	}
	if runtime.GOOS == "darwin" {
		for _, p := range []string{"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome", "/Applications/Chromium.app/Contents/MacOS/Chromium"} {
			if _, err := os.Stat(p); err == nil {
				return p
			}
		}
	}
	if os.Getenv("CI") == "true" {
		t.Fatal("CI=true but no Chrome or Chromium binary was found")
	}
	t.Skip("no Chrome or Chromium binary found")
	return ""
}

var devtoolsRE = regexp.MustCompile(`DevTools listening on (ws://\S+)`)

// cdp is a minimal Chrome DevTools Protocol client for one page.
type cdp struct {
	t    *testing.T
	c    *websocket.Conn
	next int
}

func launchChrome(t *testing.T) *cdp {
	t.Helper()
	bin := findChrome(t)
	ctx, cancel := context.WithCancel(context.Background())
	cmd := exec.CommandContext(ctx, bin, "--headless=new", "--disable-gpu", "--no-sandbox", "--no-first-run",
		"--no-default-browser-check", "--remote-debugging-port=0", "--user-data-dir="+t.TempDir(), "about:blank")
	stderr, _ := cmd.StderrPipe()
	if err := cmd.Start(); err != nil {
		cancel()
		t.Fatalf("start %s: %v", bin, err)
	}
	t.Cleanup(func() {
		cancel()
		_ = cmd.Wait()
	})
	found := make(chan string, 1)
	go func() {
		sc := bufio.NewScanner(stderr)
		for sc.Scan() {
			if m := devtoolsRE.FindStringSubmatch(sc.Text()); m != nil {
				found <- m[1]
			}
		}
	}()
	var browserWS string
	select {
	case browserWS = <-found:
	case <-time.After(30 * time.Second):
		t.Fatal("headless Chrome did not report its DevTools endpoint")
	}
	host := strings.TrimPrefix(browserWS, "ws://")
	host = host[:strings.Index(host, "/")]
	var pageWS string
	for deadline := time.Now().Add(10 * time.Second); pageWS == "" && time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		res, err := http.Get("http://" + host + "/json/list")
		if err != nil {
			continue
		}
		var targets []struct{ Type, WebSocketDebuggerURL string }
		err = json.NewDecoder(res.Body).Decode(&targets)
		res.Body.Close()
		if err != nil {
			t.Fatalf("decode targets: %v", err)
		}
		for _, tg := range targets {
			if tg.Type == "page" {
				pageWS = tg.WebSocketDebuggerURL
			}
		}
	}
	if pageWS == "" {
		t.Fatal("no page target in headless Chrome")
	}
	dctx, dcancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer dcancel()
	c, _, err := websocket.Dial(dctx, pageWS, nil)
	if err != nil {
		t.Fatalf("dial DevTools: %v", err)
	}
	c.SetReadLimit(64 << 20)
	t.Cleanup(func() { _ = c.CloseNow() })
	return &cdp{t: t, c: c}
}

func (p *cdp) call(method string, params map[string]any) json.RawMessage {
	p.t.Helper()
	p.next++
	id := p.next
	b, _ := json.Marshal(map[string]any{"id": id, "method": method, "params": params})
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := p.c.Write(ctx, websocket.MessageText, b); err != nil {
		p.t.Fatalf("%s: %v", method, err)
	}
	for {
		_, data, err := p.c.Read(ctx)
		if err != nil {
			p.t.Fatalf("%s: %v", method, err)
		}
		var m struct {
			ID     int
			Result json.RawMessage
			Error  *struct{ Message string }
		}
		_ = json.Unmarshal(data, &m)
		if m.ID != id {
			continue
		}
		if m.Error != nil {
			p.t.Fatalf("%s: %s", method, m.Error.Message)
		}
		return m.Result
	}
}

func (p *cdp) navigate(url string) {
	p.t.Helper()
	p.call("Page.navigate", map[string]any{"url": url})
	p.waitFor("load "+url, `document.readyState`, "complete")
}

func (p *cdp) eval(expr string) string {
	p.t.Helper()
	var r struct {
		Result struct{ Value any }
	}
	_ = json.Unmarshal(p.call("Runtime.evaluate", map[string]any{"expression": expr, "returnByValue": true}), &r)
	return fmt.Sprint(r.Result.Value)
}

func (p *cdp) waitFor(what, expr, want string) {
	p.t.Helper()
	var got string
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(25 * time.Millisecond) {
		if got = p.eval(expr); got == want {
			return
		}
	}
	p.t.Fatalf("%s: %s = %q, want %q", what, expr, got, want)
}

func (p *cdp) screenshot(path string) {
	p.t.Helper()
	var r struct{ Data string }
	_ = json.Unmarshal(p.call("Page.captureScreenshot", map[string]any{"format": "png", "captureBeyondViewport": true}), &r)
	b, err := base64.StdEncoding.DecodeString(r.Data)
	if err != nil {
		p.t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		p.t.Fatal(err)
	}
	if err := os.WriteFile(path, b, 0o644); err != nil {
		p.t.Fatal(err)
	}
}

// recordProblems makes every page record CSP violations, console errors and
// warnings, and uncaught errors in window.problems.
func (p *cdp) recordProblems() {
	p.call("Page.enable", nil)
	p.call("Page.addScriptToEvaluateOnNewDocument", map[string]any{"source": `
window.problems = [];
document.addEventListener("securitypolicyviolation", (e) => problems.push("csp " + e.violatedDirective + " " + e.blockedURI));
for (const k of ["warn", "error"]) {
  const orig = console[k];
  console[k] = (...a) => { problems.push(k + " " + a.map(String).join(" ")); orig.apply(console, a); };
}
window.addEventListener("error", (e) => problems.push("error " + e.message));
window.addEventListener("unhandledrejection", (e) => problems.push("rejection " + e.reason));
`})
}
