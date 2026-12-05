package pulsesight

import (
	"html"
	"strconv"
	"strings"

	"github.com/fletchhq/fletch/crest"
)

const (
	barsW, barsH    = 640, 132
	barsLeft        = 44
	barsTop, barsBt = 8, 20
)

// barsSVG draws values as a bar chart in Sight's chart classes: geometry
// in attributes and color from the stylesheet, so it renders under a CSP
// with no inline style. The newest bar is the accent.
func barsSVG(id, title, desc string, values []int64, startLabel, endLabel string) crest.Component {
	var peak int64
	for _, v := range values {
		peak = max(peak, v)
	}
	top := niceCeil(peak)
	plotW, plotH := float64(barsW-barsLeft), float64(barsH-barsTop-barsBt)
	var b strings.Builder
	b.WriteString(`<svg class="chart pulse-bars" viewBox="0 0 ` + strconv.Itoa(barsW) + " " + strconv.Itoa(barsH) + `" role="img" focusable="false" aria-labelledby="` + id + `-t ` + id + `-d">`)
	b.WriteString(`<title id="` + id + `-t">` + html.EscapeString(title) + `</title><desc id="` + id + `-d">` + html.EscapeString(desc) + `</desc>`)
	b.WriteString(`<g class="grid">`)
	ticks := []int64{0, top}
	if top%2 == 0 {
		ticks = []int64{0, top / 2, top}
	}
	for _, v := range ticks {
		y := float64(barsTop) + plotH*(1-float64(v)/float64(top))
		b.WriteString(`<line x1="` + num(barsLeft) + `" x2="` + num(barsW) + `" y1="` + num(y) + `" y2="` + num(y) + `"></line>`)
		b.WriteString(`<text x="` + num(barsLeft-6) + `" y="` + num(y+4) + `" text-anchor="end">` + html.EscapeString(short(v)) + `</text>`)
	}
	b.WriteString(`</g>`)
	if n := len(values); n > 0 {
		slot := plotW / float64(n)
		gap := min(slot*0.2, 4)
		for i, v := range values {
			if v <= 0 {
				continue
			}
			h := plotH * float64(v) / float64(top)
			x := float64(barsLeft) + float64(i)*slot + gap/2
			cls := "bar"
			if i == n-1 {
				cls += " is-last"
			}
			b.WriteString(`<rect class="` + cls + `" x="` + num(x) + `" y="` + num(float64(barsTop)+plotH-h) + `" width="` + num(max(slot-gap, 1)) + `" height="` + num(h) + `" rx="1.5"></rect>`)
		}
	}
	yl := strconv.Itoa(barsH - 4)
	b.WriteString(`<text x="` + num(barsLeft) + `" y="` + yl + `">` + html.EscapeString(startLabel) + `</text>`)
	b.WriteString(`<text x="` + num(barsW) + `" y="` + yl + `" text-anchor="end">` + html.EscapeString(endLabel) + `</text>`)
	b.WriteString(`</svg>`)
	return crest.RawString(b.String())
}

func num(f float64) string { return strconv.FormatFloat(f, 'f', 1, 64) }

// niceCeil rounds v up to 1, 2, 2.5, or 5 times a power of ten.
func niceCeil(v int64) int64 {
	if v <= 0 {
		return 1
	}
	p := int64(1)
	for p*10 < v {
		p *= 10
	}
	for _, m := range []int64{1, 2, 5, 10} {
		if m*p >= v {
			return m * p
		}
	}
	return 10 * p
}

// short shows an axis value compactly: 950, 1.2k, 3.4M.
func short(v int64) string {
	switch {
	case v >= 1_000_000:
		return strconv.FormatFloat(float64(v)/1e6, 'f', 1, 64) + "M"
	case v >= 10_000:
		return strconv.FormatInt(v/1000, 10) + "k"
	case v >= 1000:
		return strconv.FormatFloat(float64(v)/1e3, 'f', 1, 64) + "k"
	}
	return strconv.FormatInt(v, 10)
}
