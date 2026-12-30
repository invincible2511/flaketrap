package store

import (
	"cmp"
	"context"
	"database/sql"
	"database/sql/driver"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode"

	"modernc.org/sqlite"

	"github.com/invincible2511/flaketrap/internal/score"
)

// NoOwner as Filter.Owner selects the tests that nobody owns.
const NoOwner = "none"

// Sort is the order of a list of statuses.
type Sort string

const (
	// SortBuilds is the default: the tests that broke the most builds first.
	SortBuilds Sort = "builds"
	SortTime   Sort = "time"
	SortScore  Sort = "score"
	// SortSince starts with the tests whose state changed last.
	SortSince Sort = "since"
	SortName  Sort = "name"
)

var orders = map[Sort]string{
	SortBuilds: `ts.builds_broken DESC, ts.lost_ms DESC, ts.rank DESC, ts.score DESC, `,
	SortTime:   `ts.lost_ms DESC, ts.builds_broken DESC, ts.rank DESC, ts.score DESC, `,
	SortScore:  `ts.score DESC, ts.rank DESC, `,
	SortSince:  `ts.since DESC, `,
	SortName:   ``,
}

// Valid reports whether the order is known.
func (s Sort) Valid() bool { _, ok := orders[s]; return ok }

// Filter selects statuses. Empty fields match everything.
type Filter struct {
	Repo   string
	Suite  string
	TestID int64
	// Owner matches one of several owners as well. See NoOwner.
	Owner string
	// Search has words that must all be in the key, the file or a stored
	// failure message of the test, in any case.
	Search string
	// Quarantined selects the tests that are in quarantine, or are not.
	Quarantined *bool
	// Error selects the tests that a SharedError with this ID counts.
	Error  string
	States []score.State
	Sort   Sort
	Limit  int
	// Offset needs a Limit.
	Offset int

	// errors has the tests with a stored failure message that contains the
	// word, for each word of Search. See FindErrors.
	errors [][]int64
}

// FindErrors searches the stored failure messages, which is the slow part of
// a search. Queries with the filter that it returns do not search them again.
func (s *Store) FindErrors(ctx context.Context, f Filter) (Filter, error) {
	words := strings.Fields(f.Search)
	if len(f.errors) == len(words) {
		return f, nil
	}
	f.errors = make([][]int64, len(words))
	for i, w := range words {
		// PostgreSQL needs three times as long for ILIKE in long texts.
		condition, arg := `fs.message ~* ?`, regexp.QuoteMeta(w)
		if !s.db.postgres {
			condition, arg = contains(false, `fs.message`, w)
		}
		args := []any{arg}
		if f.Repo != "" || f.Suite != "" {
			condition += ` AND fs.test_id IN (SELECT t.id FROM tests t JOIN suites su ON su.id = t.suite_id JOIN repos re ON re.id = su.repo_id
				WHERE (? = '' OR re.name = ?) AND (? = '' OR su.name = ?))`
			args = append(args, f.Repo, f.Repo, f.Suite, f.Suite)
		}
		rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT fs.test_id FROM failure_samples fs WHERE `+condition, args...)
		if err != nil {
			return f, fmt.Errorf("store: search failures: %w", err)
		}
		for rows.Next() {
			var id int64
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return f, fmt.Errorf("store: scan found failure: %w", err)
			}
			f.errors[i] = append(f.errors[i], id)
		}
		if err := rows.Err(); err != nil {
			return f, fmt.Errorf("store: read found failures: %w", err)
		}
	}
	return f, nil
}

// from returns the FROM and WHERE clauses for everything but the states. f
// comes from FindErrors.
func (f Filter) from(postgres bool, now time.Time) (string, []any, error) {
	from := ` FROM test_status ts
		JOIN tests t ON t.id = ts.test_id
		JOIN suites su ON su.id = t.suite_id
		JOIN repos re ON re.id = su.repo_id` + activeJoin + `
		WHERE 1 = 1`
	args := []any{now.UnixMilli()}
	and := func(condition string, values ...any) {
		from += ` AND ` + condition
		args = append(args, values...)
	}
	if f.Repo != "" {
		and(`re.name = ?`, f.Repo)
	}
	if f.Suite != "" {
		and(`su.name = ?`, f.Suite)
	}
	if f.TestID != 0 {
		and(`t.id = ?`, f.TestID)
	}
	switch f.Owner {
	case "":
	case NoOwner:
		and(ownerSQL + ` = ''`)
	default:
		condition, arg := contains(postgres, `(' ' || `+ownerSQL+` || ' ')`, " "+f.Owner+" ")
		and(condition, arg)
	}
	if f.Quarantined != nil {
		if *f.Quarantined {
			and(`q.test_id IS NOT NULL`)
		} else {
			and(`q.test_id IS NULL`)
		}
	}
	if f.Error != "" {
		// The variant is left out, as in the count.
		and(`t.id IN (SELECT ts.test_id`+errorTests+` AND fs.error_id = ?)`, f.Error)
	}
	for i, w := range strings.Fields(f.Search) {
		key, arg := contains(postgres, `t.key`, w)
		file, _ := contains(postgres, `t.file`, w)
		either, values := key+` OR `+file, []any{arg, arg}
		if ids := f.errors[i]; len(ids) > 0 {
			in, list, err := among(postgres, ids)
			if err != nil {
				return "", nil, err
			}
			if postgres {
				in = `IN (SELECT unnest(CAST(? AS BIGINT[])))` // hashed, also before PostgreSQL 14
			}
			either, values = either+` OR t.id `+in, append(values, list)
		}
		and(`(`+either+`)`, values...)
	}
	return from, args, nil
}

func init() {
	sqlite.MustRegisterDeterministicScalarFunction("contains_fold", 2, func(_ *sqlite.FunctionContext, args []driver.Value) (driver.Value, error) {
		text, _ := args[0].(string)
		part, _ := args[1].(string)
		if strings.Contains(strings.ToLower(text), part) {
			return int64(1), nil
		}
		return int64(0), nil
	})
}

// contains returns the condition that column has text in it, in any case, and
// its argument.
func contains(postgres bool, column, text string) (condition, arg string) {
	text = storableText(text) // also for SQLite, which ends a text at a NUL
	pattern := "%" + strings.NewReplacer("!", "!!", "%", "!%", "_", "!_").Replace(text) + "%"
	if postgres {
		// Keys have the collation "C", which knows only the case of ASCII.
		return column + ` COLLATE "default" ILIKE ? ESCAPE '!'`, pattern
	}
	// The LIKE of SQLite is fast, but it also knows only the case of ASCII.
	if strings.ContainsFunc(text, func(r rune) bool { return r > unicode.MaxASCII }) {
		return `contains_fold(` + column + `, ?)`, strings.ToLower(text)
	}
	return column + ` LIKE ? ESCAPE '!'`, pattern
}

// Statuses lists stored statuses, those that broke the most builds first
// unless f says otherwise.
func (s *Store) Statuses(ctx context.Context, f Filter, now time.Time) ([]TestStatus, error) {
	f, err := s.FindErrors(ctx, f)
	if err != nil {
		return nil, err
	}
	from, args, err := f.from(s.db.postgres, now)
	if err != nil {
		return nil, err
	}
	query := `SELECT t.id, re.name, su.name, t.key, t.classname, t.name, t.file, ` + ownerSQL + `, ts.variant, ts.state, ts.score, ts.rank,
			ts.runs, ts.red_runs, ts.commits, ts.mixed_commits, ts.flips, ts.last_evidence, ts.since,
			ts.builds_broken, ts.lost_ms, ts.lost_estimated, COALESCE(q.mode, '')` + from
	if len(f.States) > 0 {
		states := make([]string, len(f.States))
		for i, st := range f.States {
			states[i] = string(st)
		}
		in, inArgs := anyOf(s.db.postgres, states)
		query += ` AND ts.state ` + in
		args = append(args, inArgs...)
	}
	order, ok := orders[cmp.Or(f.Sort, SortBuilds)]
	if !ok {
		return nil, fmt.Errorf("store: unknown sort %q", f.Sort)
	}
	query += ` ORDER BY ` + order + `su.name, t.key, ts.variant, t.id`
	if f.Limit > 0 {
		query += ` LIMIT ? OFFSET ?`
		args = append(args, f.Limit, f.Offset)
	}
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("store: query statuses: %w", err)
	}
	defer rows.Close()
	var out []TestStatus
	for rows.Next() {
		var (
			ts    TestStatus
			cost  Cost
			state string
			last  sql.NullInt64
			since int64
		)
		if err := rows.Scan(&ts.TestID, &ts.Repo, &ts.Suite, &ts.Key, &ts.Classname, &ts.Name, &ts.File, &ts.Owner, &ts.Variant, &state,
			&ts.Status.Score, &ts.Rank, &ts.Runs, &ts.RedRuns, &ts.Commits, &ts.MixedCommits, &ts.Flips,
			&last, &since, &cost.BuildsBroken, &cost.LostMS, &cost.LostEstimated, &ts.Quarantine); err != nil {
			return nil, fmt.Errorf("store: scan status: %w", err)
		}
		ts.Cost = &cost
		ts.State = score.State(state)
		ts.Since = time.UnixMilli(since).UTC()
		if last.Valid {
			ts.LastEvidence = time.UnixMilli(last.Int64).UTC()
		}
		out = append(out, ts)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: read statuses: %w", err)
	}
	return out, s.addLastFailures(ctx, out)
}

// addLastFailures fills in the last failure message. The query for the list
// leaves it out, because databases then read it for all skipped rows too.
func (s *Store) addLastFailures(ctx context.Context, list []TestStatus) error {
	if len(list) == 0 {
		return nil
	}
	ids := make([]int64, len(list))
	for i, ts := range list {
		ids[i] = ts.TestID
	}
	in, arg, err := among(s.db.postgres, ids)
	if err != nil {
		return err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT t.id, COALESCE((SELECT fs.message FROM failure_samples fs WHERE fs.test_id = t.id
			ORDER BY fs.created_at DESC, fs.id DESC LIMIT 1), '')
		FROM tests t WHERE t.id `+in, arg)
	if err != nil {
		return fmt.Errorf("store: last failures: %w", err)
	}
	defer rows.Close()
	last := map[int64]string{}
	for rows.Next() {
		var (
			id  int64
			msg string
		)
		if err := rows.Scan(&id, &msg); err != nil {
			return fmt.Errorf("store: scan last failure: %w", err)
		}
		last[id] = msg
	}
	for i := range list {
		list[i].LastFailure = last[list[i].TestID]
	}
	return rows.Err()
}

// StateCounts returns how many statuses are in each state. It ignores the
// states, the order and the limits of f.
func (s *Store) StateCounts(ctx context.Context, f Filter, now time.Time) (map[score.State]int, error) {
	f, err := s.FindErrors(ctx, f)
	if err != nil {
		return nil, err
	}
	from, args, err := f.from(s.db.postgres, now)
	if err != nil {
		return nil, err
	}
	if f.Repo == "" && f.Suite == "" && f.TestID == 0 && f.Owner == "" && f.Search == "" && f.Error == "" && f.Quarantined == nil {
		from, args = ` FROM test_status ts`, nil
	}
	rows, err := s.db.QueryContext(ctx, `SELECT ts.state, COUNT(*)`+from+` GROUP BY ts.state`, args...)
	if err != nil {
		return nil, fmt.Errorf("store: state counts: %w", err)
	}
	defer rows.Close()
	out := map[score.State]int{}
	for rows.Next() {
		var (
			st string
			n  int
		)
		if err := rows.Scan(&st, &n); err != nil {
			return nil, fmt.Errorf("store: scan state count: %w", err)
		}
		out[score.State(st)] = n
	}
	return out, rows.Err()
}

// Suites lists all suites, by repository and name.
func (s *Store) Suites(ctx context.Context) ([]SuiteRef, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT re.name, su.name FROM suites su JOIN repos re ON re.id = su.repo_id ORDER BY re.name, su.name`)
	if err != nil {
		return nil, fmt.Errorf("store: list suites: %w", err)
	}
	defer rows.Close()
	var out []SuiteRef
	for rows.Next() {
		var r SuiteRef
		if err := rows.Scan(&r.Repo, &r.Suite); err != nil {
			return nil, fmt.Errorf("store: scan suite: %w", err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
