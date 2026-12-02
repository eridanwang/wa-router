package main

import (
	"fmt"
	"html"
	"html/template"
	"sort"
	"strings"
)

// Row heights of the cord diagrams, matching the CSS of each page.
const (
	smallRowHeight = 40 // Sites list
	siteRowHeight  = 72 // Site page
	statsRowHeight = 64 // Statistics
)

// cord is one line from a site to one of its numbers.
type cord struct {
	state string  // next, on or off
	width float64 // stroke width in pixels
}

// smallCords draws the fixed-size diagram of the Sites list, jacks included.
func smallCords(siteName string, nums []numberView) template.HTML {
	cs := make([]cord, len(nums))
	for i, n := range nums {
		cs[i] = cord{state: n.State, width: 2.5}
		if n.State == "next" {
			cs[i].width = 4
		}
	}
	return cordsSVG(cs, smallRowHeight, false, cordLabel(siteName, nums))
}

// wideCords draws the Site page diagram, which stretches across its column.
func wideCords(siteName string, nums []numberView) template.HTML {
	cs := make([]cord, len(nums))
	for i, n := range nums {
		cs[i] = cord{state: n.State, width: 5}
		if n.State == "next" {
			cs[i].width = 9
		}
	}
	return cordsSVG(cs, siteRowHeight, true, cordLabel(siteName, nums))
}

func cordLabel(siteName string, nums []numberView) string {
	if len(nums) == 0 {
		return siteName + "还没有号码"
	}
	labels := make([]string, len(nums))
	for i, n := range nums {
		labels[i] = n.Label
	}
	return siteName + "连着 " + strings.Join(labels, "、")
}

// cordsSVG draws cords from the middle of the left edge to the centre of
// each row on the right edge. A wide diagram stretches to its column while
// the strokes keep their width, and its jacks are drawn by the page; the
// small one keeps its natural size and draws its own jacks.
func cordsSVG(cords []cord, rowH int, wide bool, label string) template.HTML {
	if len(cords) == 0 {
		return ""
	}
	h := len(cords) * rowH
	x0, x1, dash, extra := 14.0, 110.0, "0.5 6", ""
	var b strings.Builder
	if wide {
		x0, x1, dash, extra = 0, 400, "0.5 10", ` vector-effect="non-scaling-stroke"`
		fmt.Fprintf(&b, `<svg class="cords" viewBox="0 0 400 %d" preserveAspectRatio="none" width="100%%" height="%d" role="img" aria-label="%s">`,
			h, h, html.EscapeString(label))
	} else {
		fmt.Fprintf(&b, `<svg class="cords-small" viewBox="0 0 124 %d" width="124" height="%d" role="img" aria-label="%s">`,
			h, h, html.EscapeString(label))
	}
	y0 := float64(h) / 2
	// Paint quiet cords first so the active ones lie on top.
	order := make([]int, len(cords))
	for i := range order {
		order[i] = i
	}
	rank := map[string]int{"off": 0, "on": 1, "next": 2}
	sort.SliceStable(order, func(i, j int) bool { return rank[cords[order[i]].state] < rank[cords[order[j]].state] })
	for _, i := range order {
		c := cords[i]
		y := float64(i*rowH) + float64(rowH)/2
		d := fmt.Sprintf("M%g %g L%g %g", x0, y0, x1, y)
		if y != y0 {
			xm := (x0 + x1) / 2
			d = fmt.Sprintf("M%g %g C%g %g %g %g %g %g", x0, y0, xm, y0, xm, y, x1, y)
		}
		style := ""
		if c.state == "off" {
			style = ` stroke-dasharray="` + dash + `"`
		}
		fmt.Fprintf(&b, `<path d="%s" fill="none" stroke="%s" stroke-width="%g" stroke-linecap="round"%s%s/>`,
			d, cordColor(c.state), c.width, style, extra)
	}
	if !wide {
		fmt.Fprintf(&b, `<circle cx="9" cy="%g" r="5" fill="#fff" stroke="#17191e" stroke-width="2.5"/>`, y0)
		for i, c := range cords {
			fmt.Fprintf(&b, `<circle cx="115" cy="%g" r="5" fill="#fff" stroke="%s" stroke-width="2.5"/>`,
				float64(i*rowH)+float64(rowH)/2, jackColor(c.state))
		}
	}
	b.WriteString(`</svg>`)
	return template.HTML(b.String())
}

func cordColor(state string) string {
	switch state {
	case "next":
		return "#ee5a24"
	case "on":
		return "#2b3038"
	}
	return "#bcc2cb"
}

func jackColor(state string) string {
	switch state {
	case "next":
		return "#ee5a24"
	case "on":
		return "#17191e"
	}
	return "#bcc2cb"
}

// percentClass turns part/whole into a 0-100 step for the bh* and bw* CSS
// classes that size bars, since the admin pages allow no inline styles.
func percentClass(part, whole int64, scale float64) int {
	if whole <= 0 || part <= 0 {
		return 0
	}
	v := int(float64(part)/float64(whole)*scale + 0.5)
	return max(1, min(100, v))
}
