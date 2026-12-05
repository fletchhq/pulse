package pulse

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"runtime/debug"
	"strconv"
	"strings"
)

// Frame is one stack frame of an exception. App marks the application's
// own code, as opposed to the standard library and framework packages.
type Frame struct {
	Func string
	File string
	Line int
	App  bool
}

type rawException struct {
	typ, msg string
	stack    []byte
}

// RecordException records an error or a recovered panic. stack is a
// goroutine trace in the format of debug.Stack; nil captures the caller's.
// Occurrences are grouped by the error's type and its first application
// frame, or by its type and message without digits when no frame is the
// application's.
func (r *Recorder) RecordException(_ context.Context, err error, stack []byte) {
	if r == nil || err == nil {
		return
	}
	if stack == nil {
		stack = debug.Stack()
	}
	r.send(event{metric: Exceptions, at: r.cfg.clock(), weight: 1, exc: &rawException{typ: errorType(err), msg: err.Error(), stack: stack}})
}

// PanicError is the error a recovered panic value becomes.
type PanicError struct{ Value any }

func (e *PanicError) Error() string { return fmt.Sprint("panic: ", e.Value) }

// Unwrap returns the panic value when it is an error.
func (e *PanicError) Unwrap() error {
	err, _ := e.Value.(error)
	return err
}

// errorType names err's type, skipping the anonymous wrappers of errors
// and fmt so a wrapped *fs.PathError is reported as such.
func errorType(err error) string {
	if p, ok := err.(*PanicError); ok {
		if inner, ok := p.Value.(error); ok {
			return "panic(" + errorType(inner) + ")"
		}
		return "panic"
	}
	for e := err; e != nil; e = errors.Unwrap(e) {
		switch t := fmt.Sprintf("%T", e); t {
		case "*errors.errorString", "*fmt.wrapError", "*fmt.wrapErrors", "*errors.joinError":
		default:
			return t
		}
	}
	return "error"
}

var defaultFramework = []string{"runtime.", "runtime/", "net/http.", "testing.", "reflect.", "github.com/fletchhq/", "golang.org/x/", "internal/", "sync.", "database/sql."}

func isFramework(fn string, extra []string) bool {
	for _, p := range defaultFramework {
		if strings.HasPrefix(fn, p) {
			return true
		}
	}
	for _, p := range extra {
		if strings.HasPrefix(fn, p) {
			return true
		}
	}
	return isStdlib(importPath(fn))
}

// importPath returns the package path of a function name such as
// "example.com/app/users.(*Service).Get".
func importPath(fn string) string {
	slash := strings.LastIndexByte(fn, '/')
	dot := strings.IndexByte(fn[slash+1:], '.')
	if dot < 0 {
		return fn
	}
	return fn[:slash+1+dot]
}

// isStdlib reports whether path is a standard library package: one whose
// first element has no dot. main is the application's.
func isStdlib(path string) bool {
	first, _, _ := strings.Cut(path, "/")
	return path != "main" && !strings.Contains(first, ".")
}

const maxFrames = 64

// parseStack reads a debug.Stack trace into frames, leaving out the frames
// of debug.Stack, panics, and pulse itself.
func parseStack(stack []byte, framework []string) []Frame {
	var out []Frame
	lines := bytes.Split(stack, []byte("\n"))
	for i := 0; i+1 < len(lines) && len(out) < maxFrames; i++ {
		fn := string(bytes.TrimSpace(lines[i]))
		loc := lines[i+1]
		if fn == "" || len(loc) == 0 || loc[0] != '\t' {
			continue
		}
		i++
		if strings.HasPrefix(fn, "goroutine ") || strings.HasPrefix(fn, "created by ") {
			continue
		}
		if j := strings.LastIndexByte(fn, '('); j > 0 {
			fn = fn[:j]
		}
		if strings.HasPrefix(fn, "github.com/fletchhq/pulse.") || strings.HasPrefix(fn, "runtime/debug.Stack") || fn == "panic" {
			continue
		}
		file, line := parseLoc(string(bytes.TrimSpace(loc)))
		out = append(out, Frame{Func: fn, File: file, Line: line, App: !isFramework(fn, framework)})
	}
	return out
}

func parseLoc(s string) (string, int) {
	if j := strings.LastIndexByte(s, ' '); j > 0 {
		s = s[:j]
	}
	j := strings.LastIndexByte(s, ':')
	if j < 0 {
		return s, 0
	}
	n, _ := strconv.Atoi(s[j+1:])
	return s[:j], n
}

func exceptionFingerprint(typ, msg string, frames []Frame) string {
	h := fnv.New64a()
	h.Write([]byte(typ))
	h.Write([]byte{0})
	found := false
	for _, f := range frames {
		if f.App {
			h.Write([]byte(f.Func + ":" + strconv.Itoa(f.Line)))
			found = true
			break
		}
	}
	if !found {
		h.Write([]byte(stripDigits(msg)))
	}
	return strconv.FormatUint(h.Sum64(), 16)
}

func stripDigits(s string) string {
	return strings.Map(func(r rune) rune {
		if r >= '0' && r <= '9' {
			return -1
		}
		return r
	}, s)
}

func itoa(n int) string { return strconv.Itoa(n) }
