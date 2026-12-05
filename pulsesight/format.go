package pulsesight

import (
	"strconv"
	"time"

	"github.com/fletchhq/sight"
)

func fmtCount(n int64) string { return sight.FormatCount(n) }

// fmtDuration shows d with three significant figures in the unit that
// suits it: "640µs", "18.2ms", "1.24s", "2m05s".
func fmtDuration(d time.Duration) string {
	switch {
	case d <= 0:
		return "0ms"
	case d < time.Millisecond:
		return strconv.FormatInt(d.Microseconds(), 10) + "µs"
	case d < time.Second:
		return sig3(float64(d)/float64(time.Millisecond)) + "ms"
	case d < time.Minute:
		return sig3(d.Seconds()) + "s"
	}
	m := int64(d / time.Minute)
	s := int64(d%time.Minute) / int64(time.Second)
	return strconv.FormatInt(m, 10) + "m" + pad2(s) + "s"
}

func sig3(f float64) string {
	switch {
	case f >= 100:
		return strconv.FormatFloat(f, 'f', 0, 64)
	case f >= 10:
		return strconv.FormatFloat(f, 'f', 1, 64)
	}
	return strconv.FormatFloat(f, 'f', 2, 64)
}

func pad2(n int64) string {
	if n < 10 {
		return "0" + strconv.FormatInt(n, 10)
	}
	return strconv.FormatInt(n, 10)
}

// fmtBytes shows n in binary units: "512 B", "18.4 MiB".
func fmtBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return strconv.FormatInt(n, 10) + " B"
	}
	f := float64(n)
	for _, u := range []string{"KiB", "MiB", "GiB", "TiB"} {
		f /= unit
		if f < unit {
			return sig3(f) + " " + u
		}
	}
	return sig3(f/unit) + " PiB"
}

// fmtPercent shows a ratio from 0 to 1 as "12.4%".
func fmtPercent(r float64) string {
	if r <= 0 {
		return "0%"
	}
	p := r * 100
	if p < 0.1 {
		return "<0.1%"
	}
	return strconv.FormatFloat(p, 'f', 1, 64) + "%"
}

// fmtRate shows a per-minute rate, per hour when it is under one a
// minute: "1,204/min", "3.5/min", "12/h", "0.04/h".
func fmtRate(perMin float64) string {
	perHour := perMin * 60
	switch {
	case perMin <= 0:
		return "0/min"
	case perMin >= 100:
		return sight.FormatCount(int64(perMin+0.5)) + "/min"
	case perMin >= 1:
		return strconv.FormatFloat(perMin, 'f', 1, 64) + "/min"
	case perHour >= 10:
		return strconv.FormatFloat(perHour, 'f', 0, 64) + "/h"
	case perHour >= 0.01:
		return strconv.FormatFloat(perHour, 'f', 2, 64) + "/h"
	}
	return "<0.01/h"
}

// fmtAgo shows how long before now t was: "just now", "4m ago", "3h ago",
// "2d ago".
func fmtAgo(t, now time.Time) string {
	if t.IsZero() {
		return "—"
	}
	d := now.Sub(t)
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return strconv.Itoa(int(d/time.Minute)) + "m ago"
	case d < 48*time.Hour:
		return strconv.Itoa(int(d/time.Hour)) + "h ago"
	}
	return strconv.Itoa(int(d/(24*time.Hour))) + "d ago"
}

// fmtTime is an absolute timestamp for a title attribute.
func fmtTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format("Jan 2, 2006 15:04:05 UTC")
}
