package pulse_test

import (
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"
)

// deps lists the non-test dependencies of pkg, standard library included.
func deps(t *testing.T, pkg string) []string {
	t.Helper()
	cmd := exec.Command("go", "list", "-deps", "-f", "{{if not .Standard}}{{.ImportPath}}{{end}}", pkg)
	cmd.Env = append(os.Environ(), "GOWORK=off", "CGO_ENABLED=0")
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("go list %s: %v", pkg, err)
	}
	return strings.Fields(string(out))
}

func TestRootDependsOnTheStandardLibraryOnly(t *testing.T) {
	for _, pkg := range []string{".", "./pulsetest"} {
		for _, d := range deps(t, pkg) {
			if !strings.HasPrefix(d, "fletch.page/pulse") {
				t.Errorf("%s depends on %s; it must stay standard library only", pkg, d)
			}
		}
	}
}

var drivers = []string{"modernc.org/sqlite", "github.com/jackc/pgx", "github.com/lib/pq", "github.com/mattn/go-sqlite3", "fletch.page/nock/sqlite", "fletch.page/nock/postgres"}

func TestPackageBoundaries(t *testing.T) {
	rules := []struct {
		pkg       string
		forbidden []string
	}{
		{"./nock", append([]string{"fletch.page/sight", "fletch.page/pulse/pulsesight", "fletch.page/live"}, drivers...)},
		{"./quiver", append([]string{"fletch.page/sight", "fletch.page/pulse/pulsesight", "fletch.page/pulse/nock", "fletch.page/nock"}, drivers...)},
		{"./pulsesight", append([]string{"fletch.page/pulse/nock", "fletch.page/pulse/quiver"}, drivers...)},
	}
	for _, r := range rules {
		for _, d := range deps(t, r.pkg) {
			for _, f := range r.forbidden {
				if d == f || strings.HasPrefix(d, f+"/") {
					t.Errorf("%s depends on %s", r.pkg, d)
				}
			}
		}
	}
}

func TestNoFletchMetaModule(t *testing.T) {
	for _, d := range deps(t, "./...") {
		if d == "fletch.page" {
			t.Error("a package depends on the fletch.page meta-module")
		}
	}
	b, err := os.ReadFile("go.mod")
	if err != nil {
		t.Fatal(err)
	}
	if regexp.MustCompile(`(?m)^\s*fletch\.page\s+v`).Match(b) {
		t.Error("go.mod requires the fletch.page meta-module")
	}
	if regexp.MustCompile(`(?m)^replace\b`).Match(b) {
		t.Error("go.mod has a replace directive")
	}
}

func TestPinnedVersions(t *testing.T) {
	b, err := os.ReadFile("go.mod")
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range regexp.MustCompile(`(?m)^\s*(fletch\.page(?:/\S+)?)\s+(\S+)`).FindAllStringSubmatch(string(b), -1) {
		want := "v0.5.0"
		if m[1] == "fletch.page/sight" {
			want = "v0.4.0"
		}
		if m[2] != want {
			t.Errorf("go.mod pins %s at %s, want %s", m[1], m[2], want)
		}
	}
}
