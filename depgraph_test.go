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
			if !strings.HasPrefix(d, "github.com/fletchhq/pulse") {
				t.Errorf("%s depends on %s; it must stay standard library only", pkg, d)
			}
		}
	}
}

var drivers = []string{"modernc.org/sqlite", "github.com/jackc/pgx", "github.com/lib/pq", "github.com/mattn/go-sqlite3", "github.com/fletchhq/fletch/nock/sqlite", "github.com/fletchhq/fletch/nock/postgres"}

func TestPackageBoundaries(t *testing.T) {
	rules := []struct {
		pkg       string
		forbidden []string
	}{
		{"./nock", append([]string{"github.com/fletchhq/sight", "github.com/fletchhq/pulse/pulsesight", "github.com/fletchhq/fletch/live"}, drivers...)},
		{"./quiver", append([]string{"github.com/fletchhq/sight", "github.com/fletchhq/pulse/pulsesight", "github.com/fletchhq/pulse/nock", "github.com/fletchhq/fletch/nock"}, drivers...)},
		{"./pulsesight", append([]string{"github.com/fletchhq/pulse/nock", "github.com/fletchhq/pulse/quiver"}, drivers...)},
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
		if d == "github.com/fletchhq/fletch" {
			t.Error("a package depends on the github.com/fletchhq/fletch meta-module")
		}
	}
	b, err := os.ReadFile("go.mod")
	if err != nil {
		t.Fatal(err)
	}
	if regexp.MustCompile(`(?m)^\s*github\.com/fletchhq/fletch\s+v`).Match(b) {
		t.Error("go.mod requires the github.com/fletchhq/fletch meta-module")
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
	for _, m := range regexp.MustCompile(`(?m)^\s*(github\.com/fletchhq/\S+)\s+(\S+)`).FindAllStringSubmatch(string(b), -1) {
		want := "v0.2.1-0.20261205130124-ef193bd5a716"
		if m[1] == "github.com/fletchhq/sight" {
			want = "v0.0.0-20261205130500-4b2fa21bc27f"
		}
		if m[2] != want {
			t.Errorf("go.mod pins %s at %s, want %s", m[1], m[2], want)
		}
	}
}
