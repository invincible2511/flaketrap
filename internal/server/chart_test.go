package server

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/invincible2511/flaketrap/internal/store"
)

func TestTicks(t *testing.T) {
	for top, want := range map[float64][]float64{
		0: {0, 1}, 1: {0, 1}, 2: {0, 1, 2}, 3: {0, 1, 2, 3}, 5: {0, 2, 4, 6}, 8: {0, 2, 4, 6, 8}, 17: {0, 5, 10, 15, 20},
		40: {0, 10, 20, 30, 40}, 41: {0, 20, 40, 60}, 12345: {0, 5000, 10000, 15000},
	} {
		if got := countTicks(top); !slices.Equal(got, want) {
			t.Errorf("countTicks(%v) = %v, want %v", top, got, want)
		}
	}
	for ms, want := range map[float64]string{0: "0 1s", 300: "0 1s", 45_000: "0 20s 40s 60s", 90 * 60_000: "0 50m 100m", 5 * 3_600_000: "0 2h 4h 6h", 30_000 * 3_600_000: "0 10Kh 20Kh 30Kh"} {
		ticks, label := timeTicks(ms)
		var got []string
		for _, v := range ticks {
			got = append(got, label(v))
		}
		if s := strings.Join(got, " "); s != want {
			t.Errorf("timeTicks(%v) = %s, want %s", ms, s, want)
		}
	}
}

func TestChartStaysInThePlot(t *testing.T) {
	series := []chartSeries{{"a", "a"}, {"b", "b"}}
	for _, n := range []int{1, 2, 30, 53, 366} {
		var data []chartData
		for i := range n {
			data = append(data, chartData{time.Unix(0, 0).AddDate(0, 0, i), []float64{float64(i % 3), float64(i % 2 * 1000)}, ""})
		}
		c := newChart("", "", data, series, countTicks(highest(data)), countLabel)
		if len(c.Columns) != n {
			t.Fatalf("%d columns, want %d", len(c.Columns), n)
		}
		labels := 0
		for i, col := range c.Columns {
			if col.X < float64(c.Left)-0.01 || col.X+col.Width > float64(c.Right)+0.01 {
				t.Errorf("%d columns: column %d is outside", n, i)
			}
			if want := min(i%3, 1) + i%2; len(col.Parts) != want {
				t.Errorf("%d columns: column %d has %d parts, want %d", n, i, len(col.Parts), want)
			}
			if col.Label != "" {
				labels++
			}
		}
		if labels != min(n, 3) {
			t.Errorf("%d columns: %d labels", n, labels)
		}
	}
}

func TestSlots(t *testing.T) {
	now := time.Date(2026, 3, 10, 23, 59, 0, 0, time.UTC)
	for days, want := range map[int]slots{
		1:   {time.Date(2026, 3, 10, 0, 0, 0, 0, time.UTC), 1, 1},
		30:  {time.Date(2026, 2, 9, 0, 0, 0, 0, time.UTC), 1, 30},
		91:  {time.Date(2025, 12, 10, 0, 0, 0, 0, time.UTC), 7, 13},
		366: {time.Date(2025, 3, 5, 0, 0, 0, 0, time.UTC), 7, 53},
	} {
		s := newSlots(now, days)
		if s != want {
			t.Errorf("newSlots(%d) = %v, want %v", days, s, want)
		}
		today := now.Truncate(day)
		if i, ok := s.index(today); !ok || i != s.n-1 {
			t.Errorf("%d days: today is in slot %d, %v", days, i, ok)
		}
		if i, ok := s.index(s.first); !ok || i != 0 {
			t.Errorf("%d days: the first day is in slot %d, %v", days, i, ok)
		}
		for _, at := range []time.Time{s.first.AddDate(0, 0, -1), today.AddDate(0, 0, 1)} {
			if i, ok := s.index(at); ok {
				t.Errorf("%d days: %v is in slot %d", days, at, i)
			}
		}
	}
}

func TestFlakyTestsNow(t *testing.T) {
	sl, n := newSlots(now, 91), 4
	today := now.UTC().Truncate(day)
	for ago, want := range map[int]string{0: "4 now", 1: "4 on " + today.AddDate(0, 0, -1).Format("Jan 2"), 20: "4 on " + today.AddDate(0, 0, -20).Format("Jan 2")} {
		days := []store.Day{{Date: today.AddDate(0, 0, -ago), FlakyTests: &n}}
		if ago > 0 {
			days = append(days, store.Day{Date: today, CostSummary: store.CostSummary{Builds: 1}})
		}
		if _, charts := trendCharts(sl, days); charts[0].Total != want {
			t.Errorf("counted %d days ago: %q, want %q", ago, charts[0].Total, want)
		}
	}
}
