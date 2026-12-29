package server

import (
	"fmt"
	"math"
	"strings"
	"time"
)

// chart is a column chart, drawn as SVG by the "chart" template. The pages
// have no scripts, so the browser shows what a column stands for from its
// title element, and a table below has every number.
type chart struct {
	Title string
	// Total is the number that sums up the chart.
	Total         string
	Width, Height int
	// Left, Right, Top and Bottom are the edges of the plot.
	Left, Right, Top, Bottom int
	Ticks                    []chartTick
	Columns                  []chartColumn
	// Series is empty for a chart with one series.
	Series []chartSeries
}

// PlotHeight is the height of the plot.
func (c chart) PlotHeight() int { return c.Bottom - c.Top }

type chartTick struct {
	Y     float64
	Label string
}

type chartSeries struct{ Name, Class string }

type chartColumn struct {
	// X and Width are the column's slot, which reacts to the pointer.
	X, Width float64
	Title    string
	Parts    []chartPart
	// Label is the text below some columns.
	Label  string
	Center float64
	Anchor string
}

type chartPart struct{ Class, Path string }

// chartData is one column. Values has one number for each series.
type chartData struct {
	date   time.Time
	values []float64
	title  string
}

const (
	chartWidth, chartHeight = 380, 170
	maxColumn               = 24.0
	columnGap               = 2.0
	corner                  = 4.0
)

// newChart lays out data. unit is the size of one unit on the axis, such as
// an hour in milliseconds, and label formats a tick.
func newChart(title, total string, data []chartData, series []chartSeries, ticks []float64, label func(float64) string) chart {
	c := chart{Title: title, Total: total, Width: chartWidth, Height: chartHeight, Left: 38, Right: chartWidth - 4, Top: 8, Bottom: chartHeight - 22}
	if len(series) > 1 {
		c.Series = series
	}
	top := ticks[len(ticks)-1]
	height := float64(c.Bottom - c.Top)
	for _, t := range ticks {
		c.Ticks = append(c.Ticks, chartTick{float64(c.Bottom) - t/top*height, label(t)})
	}
	if len(data) == 0 {
		return c
	}
	slot := float64(c.Right-c.Left) / float64(len(data))
	width := min(maxColumn, max(1, slot-columnGap))
	for i, d := range data {
		col := chartColumn{X: float64(c.Left) + float64(i)*slot, Width: slot, Title: d.title}
		x, y := col.X+(slot-width)/2, float64(c.Bottom)
		last := -1
		for j, v := range d.values {
			if v > 0 {
				last = j
			}
		}
		for j, v := range d.values {
			if v <= 0 {
				continue
			}
			// Even one failure among thousands has to be visible.
			h := max(2, v/top*height)
			if j < last {
				col.Parts = append(col.Parts, chartPart{series[j].Class, columnPath(x, y, width, max(1, h-columnGap), 0)})
			} else {
				col.Parts = append(col.Parts, chartPart{series[j].Class, columnPath(x, y, width, h, corner)})
			}
			y -= h
		}
		switch i {
		case 0:
			col.Label, col.Anchor, col.Center = d.date.Format("Jan 2"), "start", x
		case len(data) - 1:
			col.Label, col.Anchor, col.Center = d.date.Format("Jan 2"), "end", x+width
		case (len(data) - 1) / 2:
			col.Label, col.Anchor, col.Center = d.date.Format("Jan 2"), "middle", x+width/2
		}
		c.Columns = append(c.Columns, col)
	}
	return c
}

// columnPath draws a column up from y, with corners of radius r at its top.
func columnPath(x, y, w, h, r float64) string {
	r = min(r, w/2, h)
	return fmt.Sprintf("M%.1f %.1fV%.1fQ%.1f %.1f %.1f %.1fH%.1fQ%.1f %.1f %.1f %.1fV%.1fZ",
		x, y, y-h+r, x, y-h, x+r, y-h, x+w-r, x+w, y-h, x+w, y-h+r, y)
}

// countTicks returns round numbers from 0 to at least top.
func countTicks(top float64) []float64 {
	if top <= 2 {
		return []float64{0, 1, 2}[:max(2, int(math.Ceil(top))+1)]
	}
	for step := 1.0; ; step *= 10 {
		for _, f := range []float64{1, 2, 5} {
			if s := step * f; top <= 4*s {
				var out []float64
				for v := 0.0; ; v += s {
					out = append(out, v)
					if v >= top {
						return out
					}
				}
			}
		}
	}
}

func countLabel(v float64) string {
	if v >= 10_000 {
		return strings.TrimSuffix(fmt.Sprintf("%.1f", v/1000), ".0") + "K"
	}
	return fmt.Sprintf("%.0f", v)
}

// timeTicks returns ticks for milliseconds, in one unit for the whole axis.
func timeTicks(top float64) ([]float64, func(float64) string) {
	for _, u := range []struct {
		ms    float64
		short string
	}{{3_600_000, "h"}, {60_000, "m"}, {1000, "s"}} {
		if top >= 2*u.ms || u.ms == 1000 {
			ticks := countTicks(top / u.ms)
			for i := range ticks {
				ticks[i] *= u.ms
			}
			return ticks, func(v float64) string {
				if v == 0 {
					return "0"
				}
				return countLabel(v/u.ms) + u.short
			}
		}
	}
	return nil, nil
}
