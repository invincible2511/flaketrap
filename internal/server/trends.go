package server

import (
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/invincible2511/flaketrap/internal/api"
	"github.com/invincible2511/flaketrap/internal/store"
)

const (
	day          = 24 * time.Hour
	maxTrendDays = 366
	// dailyUpTo is the longest period with one column per day. Longer ones
	// have one per week, so that columns stay wide enough to point at.
	dailyUpTo = 31
)

type period struct {
	Days int
	Name string
}

var periods = []period{{30, "30 days"}, {91, "3 months"}, {364, "1 year"}}

type trendsData struct {
	scope
	Days    int
	Periods []period
	Weekly  bool
	Charts  []chart
	// Rows has the newest day or week first.
	Rows []store.Day
	// CountedFrom is the first day with a number of flaky tests, if there are
	// older days without one.
	CountedFrom time.Time
}

func (s *Server) trendsPage(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	d := trendsData{Days: periods[0].Days, Periods: periods}
	for _, p := range periods {
		if q.Get("days") == strconv.Itoa(p.Days) {
			d.Days = p.Days
		}
	}
	var err error
	if d.scope, err = s.scope(r.Context(), q.Get("repo"), q.Get("suite")); err != nil {
		s.internalError(w, err)
		return
	}
	now := s.cfg.Now()
	slots := newSlots(now, d.Days)
	days, err := s.st.Trend(r.Context(), d.Repo, d.Suite, slots.start(0))
	if err != nil {
		s.internalError(w, err)
		return
	}
	if len(days) > 0 {
		d.Weekly = slots.size > 1
		d.Rows, d.Charts = trendCharts(slots, days)
		i := slices.IndexFunc(days, func(c store.Day) bool { return c.FlakyTests != nil })
		if i > 0 {
			d.CountedFrom = days[i].Date
		}
	}
	s.render(w, r, http.StatusOK, "trends", pageData{Title: "Trends", Data: d})
}

// slots divides a period that ends today into days or weeks.
type slots struct {
	first time.Time
	// size is the number of days in a slot.
	size, n int
}

func newSlots(now time.Time, days int) slots {
	size := 1
	if days > dailyUpTo {
		size = 7
	}
	n := (days + size - 1) / size
	today := now.UTC().Truncate(day)
	return slots{today.AddDate(0, 0, 1-n*size), size, n}
}

func (s slots) start(i int) time.Time { return s.first.AddDate(0, 0, i*s.size) }

// index returns the slot of a day, or false for a day outside the period.
func (s slots) index(at time.Time) (int, bool) {
	i := int(at.Sub(s.first)/day) / s.size
	return i, !at.Before(s.first) && i < s.n
}

func (s slots) name(i int) string {
	from := s.start(i)
	if s.size == 1 {
		return from.Format("2006-01-02")
	}
	return from.Format("2006-01-02") + " to " + from.AddDate(0, 0, s.size-1).Format("2006-01-02")
}

// trendCharts returns the rows of the table, newest first, and the charts.
func trendCharts(sl slots, days []store.Day) ([]store.Day, []chart) {
	sums := make([]store.Day, sl.n)
	for i := range sums {
		sums[i].Date = sl.start(i)
	}
	var total store.CostSummary
	var counted store.Day
	add := func(to *store.CostSummary, c store.CostSummary) {
		to.Builds += c.Builds
		to.BuildsBroken += c.BuildsBroken
		to.LostMS += c.LostMS
		to.LostEstimated = to.LostEstimated || c.LostEstimated
	}
	for _, d := range days {
		i, ok := sl.index(d.Date)
		if !ok {
			continue
		}
		add(&sums[i].CostSummary, d.CostSummary)
		add(&total, d.CostSummary)
		if d.FlakyTests != nil {
			// The number at the end of the week.
			sums[i].FlakyTests, counted = d.FlakyTests, d
		}
	}

	var flaky, broken, lost []chartData
	for i, d := range sums {
		name := sl.name(i)
		f := chartData{date: d.Date, values: []float64{0}, title: name + ": not counted"}
		if d.FlakyTests != nil {
			f.values[0] = float64(*d.FlakyTests)
			f.title = fmt.Sprintf("%s: %d flaky", name, *d.FlakyTests)
		}
		flaky = append(flaky, f)
		broken = append(broken, chartData{d.Date, []float64{float64(d.BuildsBroken)},
			fmt.Sprintf("%s: %d of %d builds", name, d.BuildsBroken, d.Builds)})
		lost = append(lost, chartData{d.Date, []float64{float64(d.LostMS)}, name + ": " + orNone(d.Lost())})
	}
	one := []chartSeries{{Class: "mark"}}
	latest := "not counted yet"
	if counted.FlakyTests != nil {
		latest = strconv.Itoa(*counted.FlakyTests) + " now"
		if i, _ := sl.index(counted.Date.AddDate(0, 0, 1)); i < sl.n {
			latest = strconv.Itoa(*counted.FlakyTests) + " on " + counted.Date.Format("Jan 2")
		}
	}
	lostTicks, lostLabel := timeTicks(highest(lost))
	charts := []chart{
		newChart("Flaky tests", latest, flaky, one, countTicks(highest(flaky)), countLabel),
		newChart("Builds broken", fmt.Sprintf("%d of %d", total.BuildsBroken, total.Builds), broken, one, countTicks(highest(broken)), countLabel),
		newChart("Time lost", orNone(total.Lost()), lost, one, lostTicks, lostLabel),
	}
	slices.Reverse(sums)
	return sums, charts
}

func orNone(lost string) string {
	if lost == "" {
		return "none"
	}
	return lost
}

// highest returns the height of the highest column.
func highest(data []chartData) float64 {
	var top float64
	for _, d := range data {
		var sum float64
		for _, v := range d.values {
			sum += v
		}
		top = max(top, sum)
	}
	return top
}

type testTrend struct {
	Weekly bool
	Chart  chart
	Rows   []store.TestDay
}

// testTrend returns nil if the test did not run in the period.
func (s *Server) testTrend(r *http.Request, id int64) (*testTrend, error) {
	sl := newSlots(s.cfg.Now(), min(maxTrendDays, max(1, int(s.cfg.Retention/day))))
	days, err := s.st.TestDays(r.Context(), id, sl.start(0))
	if err != nil {
		return nil, err
	}
	sums := make([]store.TestDay, sl.n)
	for i := range sums {
		sums[i].Date = sl.start(i)
	}
	var total store.TestDay
	for _, d := range days {
		i, ok := sl.index(d.Date)
		if !ok {
			continue
		}
		for _, to := range []*store.TestDay{&sums[i], &total} {
			to.Runs += d.Runs
			to.Failed += d.Failed
			to.Retried += d.Retried
		}
	}
	if total.Runs == 0 {
		return nil, nil
	}
	var data []chartData
	t := &testTrend{Weekly: sl.size > 1}
	for i, d := range sums {
		title := sl.name(i) + ": did not run"
		if d.Runs > 0 {
			title = fmt.Sprintf("%s: %d failed, %d passed after retry, of %d runs", sl.name(i), d.Failed, d.Retried, d.Runs)
		}
		data = append(data, chartData{d.Date, []float64{float64(d.Failed), float64(d.Retried)}, title})
	}
	for i := len(sums) - 1; i >= 0; i-- {
		if sums[i].Runs > 0 {
			t.Rows = append(t.Rows, sums[i])
		}
	}
	t.Chart = newChart(fmt.Sprintf("Runs with a failure in the last %d days", sl.n*sl.size), fmt.Sprintf("%d of %d", total.Failed+total.Retried, total.Runs), data,
		[]chartSeries{{"failed", "mark-fail"}, {"passed after retry", "mark-retry"}}, countTicks(highest(data)), countLabel)
	return t, nil
}

func (s *Server) trends(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	n := periods[0].Days
	if v := q.Get("days"); v != "" {
		var err error
		if n, err = strconv.Atoi(v); err != nil || n < 1 || n > maxTrendDays {
			writeError(w, http.StatusBadRequest, fmt.Sprintf("days must be a number from 1 to %d", maxTrendDays))
			return
		}
	}
	days, err := s.st.Trend(r.Context(), q.Get("repo"), q.Get("suite"), s.cfg.Now().UTC().AddDate(0, 0, 1-n))
	if err != nil {
		s.internalError(w, err)
		return
	}
	out := api.Trends{Days: make([]api.Day, 0, len(days))}
	for _, d := range days {
		out.Days = append(out.Days, api.Day{Date: d.Date.Format(time.DateOnly), FlakyTests: d.FlakyTests, CostSummary: d.CostSummary})
	}
	writeJSON(w, http.StatusOK, out)
}
