package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/invincible2511/flaketrap/internal/api"
	"github.com/invincible2511/flaketrap/internal/store"
)

type browser struct {
	*env
	c *http.Client
}

func (e *env) browser() *browser {
	jar, _ := cookiejar.New(nil)
	return &browser{e, &http.Client{Jar: jar}}
}

func (b *browser) get(path string) (*http.Response, string) {
	b.t.Helper()
	resp, err := b.c.Get(b.ts.URL + path)
	if err != nil {
		b.t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp, string(body)
}

func (b *browser) post(path, origin string, form url.Values) (*http.Response, string) {
	b.t.Helper()
	req, _ := http.NewRequest("POST", b.ts.URL+path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", origin)
	resp, err := b.c.Do(req)
	if err != nil {
		b.t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp, string(body)
}

func (b *browser) login(token string) {
	b.t.Helper()
	if resp, _ := b.post("/login", b.ts.URL, url.Values{"token": {token}, "next": {"/"}}); resp.StatusCode != 200 || resp.Request.URL.Path != "/" {
		b.t.Fatalf("login: %d %s", resp.StatusCode, resp.Request.URL)
	}
}

func (b *browser) session() string {
	u, _ := url.Parse(b.ts.URL)
	for _, c := range b.c.Jar.Cookies(u) {
		if c.Name == cookieName {
			return c.Value
		}
	}
	return ""
}

func (b *browser) signedIn() bool {
	resp, _ := b.get("/")
	return resp.Request.URL.Path == "/"
}

func TestSessionEnds(t *testing.T) {
	e := newEnv(t, nil)
	ctx := context.Background()
	b := e.browser()
	b.login(e.read)
	secret := b.session()
	if secret == "" || secret == e.read || strings.Contains(secret, e.read) {
		t.Fatalf("cookie = %q; want a secret of its own", secret)
	}
	if resp, _ := e.do("GET", "/api/v1/tests", secret, nil, ""); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("a session works as an API token: %d", resp.StatusCode)
	}
	// The v0.0.1 cookie carried the token itself.
	req, _ := http.NewRequest("GET", e.ts.URL+"/tests/1", nil)
	req.AddCookie(&http.Cookie{Name: cookieName, Value: e.read})
	if resp, err := http.DefaultTransport.RoundTrip(req); err != nil || resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("an API token works as a session: %v %v", resp, err)
	}

	req, _ = http.NewRequest("GET", e.ts.URL+"/login", nil)
	req.AddCookie(&http.Cookie{Name: oldCookie, Value: e.read})
	if resp, err := http.DefaultTransport.RoundTrip(req); err != nil || len(resp.Cookies()) != 1 || resp.Cookies()[0].Name != oldCookie || resp.Cookies()[0].MaxAge >= 0 {
		t.Fatalf("the v0.0.1 cookie is not removed: %v %v", resp, err)
	}

	// Another browser with the same token survives a sign-out here.
	other := e.browser()
	other.login(e.read)
	if resp, _ := b.post("/logout", "https://evil.example", nil); resp.StatusCode != http.StatusForbidden || !b.signedIn() {
		t.Fatalf("cross-site logout: %d", resp.StatusCode)
	}
	b.post("/logout", e.ts.URL, nil)
	if _, err := e.st.VerifySession(ctx, secret, now); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("a copied cookie outlives sign-out: %v", err)
	}
	if b.signedIn() || !other.signedIn() {
		t.Fatal("sign-out ended the wrong sessions")
	}

	toks, _ := e.st.Tokens(ctx)
	if err := e.st.RevokeToken(ctx, toks[1].ID, now); err != nil {
		t.Fatal(err)
	}
	if other.signedIn() {
		t.Fatal("session outlives its token")
	}
}

// Under no-referrer, browsers on plain HTTP send "Origin: null" with our own
// forms, and a Strict cookie is missing when a link in Slack is followed.
func TestLoginWorksInBrowsersOverHTTP(t *testing.T) {
	e := newEnv(t, nil)
	resp, _ := e.do("GET", "/login", "", nil, "")
	if p := resp.Header.Get("Referrer-Policy"); p != "same-origin" {
		t.Fatalf("Referrer-Policy = %q", p)
	}
	req, _ := http.NewRequest("POST", e.ts.URL+"/login", strings.NewReader(url.Values{"token": {e.read}}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", e.ts.URL)
	resp, err := http.DefaultTransport.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if c := resp.Cookies(); len(c) != 1 || c[0].Name != cookieName || c[0].SameSite != http.SameSiteLaxMode || !c[0].HttpOnly {
		t.Fatalf("cookies = %v", c)
	}
}

func (e *env) uploadOne() int64 {
	e.t.Helper()
	res, err := e.client(e.ingest).Upload(context.Background(), api.UploadMeta{Suite: "api"}, []string{writeReport(e.t, reportXML)})
	if err != nil {
		e.t.Fatal(err)
	}
	return res.RunID
}

func (e *env) testPath() string {
	e.t.Helper()
	id, err := e.st.FindTest(context.Background(), store.TestRef{Suite: "api", Key: "pkg::TestFlaky"})
	if err != nil {
		e.t.Fatal(err)
	}
	return "/tests/" + itoa(id)
}

func (e *env) quarantined() []store.QuarantineEntry {
	e.t.Helper()
	q, err := e.st.QuarantineList(context.Background(), store.QuarantineFilter{Suite: "api"}, now)
	if err != nil {
		e.t.Fatal(err)
	}
	return q
}

func TestQuarantineForm(t *testing.T) {
	e := newEnv(t, nil)
	e.uploadOne()
	page := e.testPath()
	good := url.Values{"mode": {"mute"}, "reason": {"<b>lock</b>"}, "owner": {"@db"}, "days": {"7"}}

	anon := e.browser()
	if resp, _ := anon.post(page+"/quarantine", e.ts.URL, good); resp.Request.URL.Path != "/login" || resp.Request.URL.Query().Get("next") != page {
		t.Fatalf("signed out: %s", resp.Request.URL)
	}
	reader := e.browser()
	reader.login(e.read)
	if _, body := reader.get(page); strings.Contains(body, "/quarantine\"") {
		t.Fatal("a reader sees the form")
	}
	if resp, _ := reader.post(page+"/quarantine", e.ts.URL, good); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("reader: %d", resp.StatusCode)
	}

	admin := e.browser()
	admin.login(e.admin)
	if _, body := admin.get(page); !strings.Contains(body, `action="`+page+`/quarantine"`) || strings.Contains(body, "/unquarantine") {
		t.Fatal("an admin does not see the right form")
	}
	for _, p := range []string{"/quarantine", "/unquarantine"} {
		if resp, _ := admin.post(page+p, "https://evil.example", good); resp.StatusCode != http.StatusForbidden {
			t.Fatalf("cross-site %s: %d", p, resp.StatusCode)
		}
	}
	for field, bad := range map[string]string{"mode": "nuke", "days": "-1", "reason": strings.Repeat("x", 501), "owner": strings.Repeat("x", 101)} {
		form := url.Values{"mode": {"skip"}, "reason": {"keep this"}, "owner": {"me"}, "days": {"9"}}
		form.Set(field, bad)
		resp, body := admin.post(page+"/quarantine", e.ts.URL, form)
		if resp.StatusCode != http.StatusBadRequest || !strings.Contains(body, `role="alert"`) || field != "reason" && !strings.Contains(body, "keep this") {
			t.Errorf("bad %s: %d, input kept: %v", field, resp.StatusCode, strings.Contains(body, "keep this"))
		}
	}
	if q := e.quarantined(); len(q) != 0 {
		t.Fatalf("refused forms changed quarantine: %+v", q)
	}

	resp, body := admin.post(page+"/quarantine", e.ts.URL, good)
	if resp.StatusCode != 200 || resp.Request.URL.Path != page || strings.Contains(body, "<b>lock") || !strings.Contains(body, "/unquarantine") {
		t.Fatalf("quarantine: %d %s", resp.StatusCode, resp.Request.URL)
	}
	q := e.quarantined()
	if len(q) != 1 || q[0].Reason != "<b>lock</b>" || q[0].Owner != "@db" || q[0].Source != "manual" || !q[0].ExpiresAt.Equal(now.AddDate(0, 0, 7)) {
		t.Fatalf("entry = %+v", q)
	}
	if !strings.Contains(body, `name="days" type="number" min="0" max="3650" value="7"`) {
		t.Fatal("the form does not keep the expiry")
	}
	good.Set("days", "0")
	if _, body = admin.post(page+"/quarantine", e.ts.URL, good); !e.quarantined()[0].ExpiresAt.IsZero() || !strings.Contains(body, `max="3650" value="0"`) {
		t.Fatalf("no expiry: %+v", e.quarantined())
	}
	for range 2 { // the second one finds nothing to remove
		if resp, _ := admin.post(page+"/unquarantine", e.ts.URL, nil); resp.StatusCode != 200 || resp.Request.URL.Path != page {
			t.Fatalf("unquarantine: %d %s", resp.StatusCode, resp.Request.URL)
		}
	}
	if len(e.quarantined()) != 0 {
		t.Fatal("still quarantined")
	}
	if resp, _ := admin.post("/tests/999/quarantine", e.ts.URL, good); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown test: %d", resp.StatusCode)
	}
	driver, list := "sqlite", `group_concat(actor || ' ' || action, ', ')`
	if store.IsPostgres(e.db) {
		driver, list = "pgx", `string_agg(actor || ' ' || action, ', ')`
	}
	db, err := sql.Open(driver, e.db)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var audit string
	if err := db.QueryRow(`SELECT ` + list + ` FROM (SELECT * FROM audit_events ORDER BY id) a`).Scan(&audit); err != nil ||
		audit != "token:3:root quarantine, token:3:root quarantine, token:3:root unquarantine" {
		t.Fatalf("audit = %q, %v", audit, err)
	}
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

func TestOpenUICannotQuarantineWithoutSigningIn(t *testing.T) {
	e := newEnv(t, func(c *Config) { c.OpenUI = true })
	e.uploadOne()
	page := e.testPath()
	form := url.Values{"mode": {"mute"}, "days": {"7"}}
	b := e.browser()
	if resp, _ := b.post(page+"/quarantine", e.ts.URL, form); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("open UI changed quarantine: %d", resp.StatusCode)
	}
	b.login(e.admin)
	if resp, _ := b.post(page+"/quarantine", e.ts.URL, form); resp.StatusCode != 200 || len(e.quarantined()) != 1 {
		t.Fatalf("signed-in admin: %d", resp.StatusCode)
	}
}

func TestSummaryDoesNotWaitForAFullRescore(t *testing.T) {
	e := newEnv(t, nil)
	ctx := context.Background()
	run := e.uploadOne()
	b := e.browser()
	b.login(e.read)

	release := e.hold(store.LockScore) // a full rescore is running
	start := time.Now()
	sum, err := e.client(e.ingest).RunSummary(ctx, run)
	if err != nil || !sum.Pending || len(sum.Tests) != 1 || sum.Tests[0].State != "" {
		t.Errorf("summary during a rescore = %+v, %v", sum, err)
	}
	if _, body := b.get("/runs/" + itoa(run)); !strings.Contains(body, "waiting to be scored") {
		t.Error("the run page does not say it is pending")
	}
	if d := time.Since(start); d > 2*summaryWait+3*time.Second {
		t.Errorf("two reads took %v", d)
	}
	release()

	if sum, err = e.client(e.ingest).RunSummary(ctx, run); err != nil || sum.Pending || sum.Tests[0].State != "NEW" {
		t.Errorf("summary after the rescore = %+v, %v", sum, err)
	}
	// A scored run needs no lock at all.
	defer e.hold(store.LockScore)()
	start = time.Now()
	if sum, err = e.client(e.ingest).RunSummary(ctx, run); err != nil || sum.Pending || time.Since(start) > summaryWait {
		t.Errorf("scored run: %+v, %v after %v", sum, err, time.Since(start))
	}
}

func TestFailedRescoreKeepsRunsPending(t *testing.T) {
	e := newEnv(t, nil)
	run := e.uploadOne()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := e.srv.scorePending(ctx); err == nil {
		t.Fatal("rescore with a cancelled context succeeded")
	}
	if ids := e.pending(); len(ids) != 1 || ids[0] != run {
		t.Fatalf("pending = %v", ids)
	}
}

func TestScoringOutlivesTheRequest(t *testing.T) {
	e := newEnv(t, nil)
	run := e.uploadOne()
	release := e.hold(store.LockScore)
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(50*time.Millisecond, cancel)
	if e.srv.settle(ctx, time.Minute, run) {
		t.Error("settled while another pass held the lock")
	}
	first := e.srv.scoreSoon()
	if e.srv.scoreSoon() != first {
		t.Error("waiting requests start passes of their own")
	}
	release()
	select {
	case <-first:
	case <-time.After(10 * time.Second):
		t.Fatal("the pass did not finish")
	}
	if len(e.pending()) != 0 {
		t.Fatal("a cancelled request undid the scoring")
	}
}

func TestPendingRunsSurviveARestart(t *testing.T) {
	e := newEnv(t, func(c *Config) { c.RescoreEvery = 20 * time.Millisecond })
	e.uploadOne()
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	e.srv.Run(cancelled)
	if len(e.pending()) != 1 {
		t.Fatal("not pending although nothing scored it")
	}
	srv, err := New(e.srv.cfg)
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); srv.Run(ctx) }()
	defer func() { stop(); <-done }()
	for start := time.Now(); len(e.pending()) != 0; time.Sleep(10 * time.Millisecond) {
		if time.Since(start) > 10*time.Second {
			t.Fatal("still pending after a restart")
		}
	}
}

func TestStalledUploadsHoldNoSlot(t *testing.T) {
	e := newEnv(t, nil)
	for range maxParallelUploads {
		pr, pw := io.Pipe()
		defer pw.Close()
		req, err := http.NewRequest(http.MethodPost, e.ts.URL+"/api/v1/uploads", pr)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+e.ingest)
		req.Header.Set("Content-Type", "multipart/form-data; boundary=x")
		go func() {
			if res, err := http.DefaultClient.Do(req); err == nil {
				res.Body.Close()
			}
		}()
		if _, err := pw.Write([]byte("--x\r\n")); err != nil {
			t.Fatal(err)
		}
	}
	time.Sleep(200 * time.Millisecond)
	if n := len(e.srv.uploads); n != 0 {
		t.Fatalf("stalled uploads hold %d slots", n)
	}
}

func TestUploadsWaitForASlot(t *testing.T) {
	e := newEnv(t, nil)
	for range maxParallelUploads {
		e.srv.uploads <- struct{}{}
	}
	done := make(chan struct{})
	go func() { defer close(done); e.uploadOne() }()
	select {
	case <-done:
		t.Fatal("upload did not wait")
	case <-time.After(200 * time.Millisecond):
	}
	<-e.srv.uploads
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("upload did not get the free slot")
	}
}

func TestOwnersFromUpload(t *testing.T) {
	e := newEnv(t, nil)
	meta := api.UploadMeta{Suite: "api", Owners: map[string]string{"pkg::TestFlaky": "<i>@acme/db"}}
	if _, err := e.client(e.ingest).Upload(context.Background(), meta, []string{writeReport(t, reportXML)}); err != nil {
		t.Fatal(err)
	}
	if err := e.srv.scorePending(context.Background()); err != nil {
		t.Fatal(err)
	}
	admin := e.browser()
	admin.login(e.admin)
	const shown = "&lt;i&gt;@acme/db"
	for _, page := range []string{"/?state=all", "/runs/1", e.testPath()} {
		if _, body := admin.get(page); !strings.Contains(body, shown) {
			t.Errorf("%s does not show the owner", page)
		}
	}
	// The form offers it without making it an owner given by hand.
	form := url.Values{"mode": {"mute"}, "owner": {""}, "days": {"7"}}
	_, body := admin.post(e.testPath()+"/quarantine", e.ts.URL, form)
	if !strings.Contains(body, `name="owner" value="" placeholder="`+shown+`"`) {
		t.Error("the form does not suggest the owner")
	}
	if q := e.quarantined(); len(q) != 1 || q[0].Owner != "<i>@acme/db" || q[0].OwnerGiven != "" {
		t.Errorf("entry = %+v", q)
	}
}

func TestCostsInUI(t *testing.T) {
	e := newEnv(t, nil)
	upload := func(meta api.UploadMeta, xml string) {
		t.Helper()
		meta.Suite, meta.SHA, meta.RunID = "api", "abc", "9"
		if _, err := e.client(e.ingest).Upload(context.Background(), meta, []string{writeReport(t, xml)}); err != nil {
			t.Fatal(err)
		}
	}
	upload(api.UploadMeta{Attempt: 1}, `<testsuite><testcase classname="pkg" name="TestA" time="30"><failure message="race"/></testcase></testsuite>`)
	upload(api.UploadMeta{Attempt: 2, DurationMS: 7 * 60_000}, `<testsuite><testcase classname="pkg" name="TestA" time="30"/></testsuite>`)
	upload(api.UploadMeta{Attempt: 3, DurationMS: -5}, `<testsuite><testcase classname="pkg" name="TestB" time="30"/></testsuite>`)
	if err := e.srv.scorePending(context.Background()); err != nil {
		t.Fatal(err)
	}
	admin := e.browser()
	admin.login(e.admin)
	_, body := admin.get("/?state=all")
	for _, want := range []string{
		"In the last 14 days, <strong>1 of 3 builds</strong>", "Time lost: <strong>7m</strong>",
		`<td class="num">1</td>` + "\n" + `    <td class="num">7m</td>`, `<td class="num">0</td>` + "\n" + `    <td class="num">-</td>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the list does not show %q", want)
		}
	}
	if _, body := admin.get("/tests/1"); !strings.Contains(body, `<td class="num">1</td><td class="num">7m</td>`) {
		t.Error("the test page does not show the cost")
	}
	if resp, body := e.do("GET", "/api/v1/tests?state=all", e.admin, nil, ""); resp.StatusCode != 200 || !strings.Contains(body, `"builds_broken": 1`) || !strings.Contains(body, `"lost_ms": 450000`) {
		t.Errorf("API: %d %s", resp.StatusCode, body)
	}
	if _, body := admin.get("/?suite=none"); strings.Contains(body, "In the last") {
		t.Error("shows costs of a suite without builds")
	}
}

func TestTrendsInUI(t *testing.T) {
	e := newEnv(t, nil)
	admin := e.browser()
	admin.login(e.admin)
	if _, body := admin.get("/trends"); !strings.Contains(body, "No builds in this period.") {
		t.Error("no empty state")
	}
	if _, body := e.do("GET", "/api/v1/trends", e.read, nil, ""); strings.TrimSpace(body) != "{\n  \"days\": []\n}" {
		t.Errorf("API without data: %s", body)
	}
	// Five builds that fail, and pass when somebody runs them again.
	for i := range 10 {
		c := ""
		if i%2 == 0 {
			c = `<failure message="race"/>`
		}
		xml := `<testsuite><testcase classname="pkg" name="TestA" time="30">` + c + `</testcase></testsuite>`
		meta := api.UploadMeta{Suite: "a&b", SHA: fmt.Sprint("sha", i/2), RunID: fmt.Sprint(i / 2), Attempt: i%2 + 1, DurationMS: 7 * 60_000}
		if _, err := e.client(e.ingest).Upload(context.Background(), meta, []string{writeReport(t, xml)}); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.srv.scorePending(context.Background()); err != nil {
		t.Fatal(err)
	}
	today := now.UTC().Format("2006-01-02")
	for path, want := range map[string][]string{
		"/trends":                     {`<option value="30" selected>`, "Flaky tests <strong>1 now</strong>", "Builds broken <strong>5 of 10</strong>", "Time lost <strong>37m</strong>", "<title>" + today + ": 5 of 10 builds</title>", "<title>" + today + ": 37m</title>", `<path class="mark" d="M`, "<td>" + today + `</td><td class="num">1</td><td class="num">10</td><td class="num">5</td><td class="num">37m</td>`},
		"/trends?suite=a%26b&days=91": {"<h1>Trends of a&amp;b</h1>", `<option value="91" selected>`, " to " + today + ": 5 of 10 builds</title>", "<th>Week from</th>"},
		"/trends?days=364":            {"Builds broken <strong>5 of 10</strong>"},
		"/trends?days=x":              {`<option value="30" selected>`},
		"/trends?suite=none":          {"No builds in this period."},
		"/":                           {`<a href="/trends?repo=&amp;suite=">`},
		"/?suite=a%26b":               {`<a href="/trends?repo=&amp;suite=a%26b">`, `<option value="a&amp;b" selected>a&amp;b</option>`},
		"/tests/1":                    {"Runs with a failure in the last 30 days <strong>5 of 10</strong>", "<title>" + today + ": 5 failed, 0 passed after retry, of 10 runs</title>", `<path class="mark-fail" d="M`, "<td>" + today + `</td><td class="num">10</td><td class="num">5</td><td class="num">0</td>`},
	} {
		resp, body := admin.get(path)
		if resp.StatusCode != http.StatusOK {
			t.Errorf("%s: status %d", path, resp.StatusCode)
		}
		for _, w := range want {
			if !strings.Contains(body, w) {
				t.Errorf("%s does not show %q", path, w)
			}
		}
		// The content security policy blocks inline styles.
		if strings.Contains(body, "style=") || strings.Contains(body, "ZgotmplZ") || strings.Contains(body, "NaN") {
			t.Errorf("%s has an inline style or an unsafe value", path)
		}
	}
	want := `{"days":[{"date":"` + today + `","flaky_tests":1,"builds":10,"builds_broken":5,"lost_ms":2250000}]}`
	for path, code := range map[string]int{"?suite=a%26b": 200, "?repo=acme/api&days=1": 200, "?days=0": 400, "?days=367": 400, "?days=x": 400} {
		resp, body := e.do("GET", "/api/v1/trends"+path, e.read, nil, "")
		if resp.StatusCode != code || code == 200 && strings.Join(strings.Fields(body), "") != want {
			t.Errorf("API %s: %d %s", path, resp.StatusCode, body)
		}
	}
	if resp, _ := e.do("GET", "/api/v1/trends", e.ingest, nil, ""); resp.StatusCode != http.StatusForbidden {
		t.Errorf("an ingest token reads trends: %d", resp.StatusCode)
	}
}

func TestListPagesAndFilters(t *testing.T) {
	e := newEnv(t, nil)
	var b strings.Builder
	b.WriteString("<testsuite>")
	for i := range 230 {
		fmt.Fprintf(&b, `<testcase classname="pkg" name="Test%03d"/>`, i)
	}
	b.WriteString(`<testcase classname="pkg" name="TestLock"><failure message="connection refused by 100% of hosts"/></testcase></testsuite>`)
	for _, suite := range []string{"api", "e2e"} {
		if _, err := e.client(e.ingest).Upload(context.Background(), api.UploadMeta{Suite: suite, SHA: "abc"}, []string{writeReport(t, b.String())}); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.srv.scorePending(context.Background()); err != nil {
		t.Fatal(err)
	}
	admin := e.browser()
	admin.login(e.admin)
	for path, want := range map[string][]string{
		"/":                                      {"No tests match.", `<a href="/?state=new"><span class="badge state-new">NEW</span> 462</a>`, `<option value="flaky,broken" selected>`},
		"/?state=all":                            {"1 to 100 of 462", `<a rel="next" href="/?page=2&amp;state=all">`, `<option value="all" selected>`},
		"/?state=all&page=5&suite=":              {"401 to 462 of 462", `<a rel="prev" href="/?page=4&amp;state=all">`},
		"/?state=all&page=99":                    {"401 to 462 of 462"},
		"/?state=all&page=-1":                    {"1 to 100 of 462"},
		"/?state=new&suite=api&sort=name&page=2": {"101 to 200 of 231", `<a rel="next" href="/?page=3&amp;sort=name&amp;state=new&amp;suite=api">`, `<option value="api" selected>api</option>`, `<option value="name" selected>`},
		"/?state=all&q=REFUSED+testlock":         {"1 to 2 of 2", "TestLock", `value="REFUSED testlock"`, `NEW</span> 2</a>`},
		"/?state=all&q=100%25":                   {"1 to 2 of 2"},
		"/?state=all&q=%22%3E%3Cb%3E":            {"No tests match.", `value="&#34;&gt;&lt;b&gt;"`},
		"/?state=all&owner=none&quarantined=0":   {"1 to 100 of 462", `<option value="false" selected>`},
		"/?state=flaky,new":                      {"1 to 100 of 462", `<option value="flaky,new" selected>FLAKY,NEW</option>`},
		"/?suite=gone":                           {`<option value="gone" selected>gone</option>`},
	} {
		resp, body := admin.get(path)
		if resp.StatusCode != http.StatusOK {
			t.Errorf("%s: status %d", path, resp.StatusCode)
		}
		for _, w := range want {
			if !strings.Contains(body, w) {
				t.Errorf("%s does not show %q", path, w)
			}
		}
	}
	if _, body := admin.get("/?state=all&q=lock"); strings.Contains(body, "In the last") {
		t.Error("shows the cost of the suite above a list with a filter")
	}
	for _, q := range []string{"sort=bogus", "quarantined=maybe", "state=bogus", "q=" + strings.Repeat("a", 201), "q=" + strings.Repeat("a+", 11), "owner=" + strings.Repeat("a", 1001)} {
		if resp, _ := admin.get("/?" + q); resp.StatusCode != http.StatusBadRequest {
			t.Errorf("/?%s: status %d", q, resp.StatusCode)
		}
		if resp, _ := e.do("GET", "/api/v1/tests?"+q, e.read, nil, ""); resp.StatusCode != http.StatusBadRequest {
			t.Errorf("API %s: status %d", q, resp.StatusCode)
		}
	}
	if resp, _ := e.do("GET", "/api/v1/tests?offset=-1", e.read, nil, ""); resp.StatusCode != http.StatusBadRequest {
		t.Errorf("negative offset: status %d", resp.StatusCode)
	}
	var list api.TestList
	_, body := e.do("GET", "/api/v1/tests?limit=2&offset=1&sort=name&suite=api&q=pkg", e.read, nil, "")
	if err := json.Unmarshal([]byte(body), &list); err != nil {
		t.Fatal(err)
	}
	if list.Total != 231 || len(list.Tests) != 2 || list.Tests[0].Name != "Test001" {
		t.Errorf("API: %d of %d, %+v", len(list.Tests), list.Total, list.Tests)
	}
}

func TestOwnerLinkKeepsFilters(t *testing.T) {
	e := newEnv(t, nil)
	xml := `<testsuite><testcase classname="pkg" name="TestA"><failure message="race"/></testcase></testsuite>`
	for _, repo := range []string{"acme/api", ""} {
		meta := api.UploadMeta{Repo: repo, Suite: "api", SHA: "abc"}
		token := e.ingest
		if repo == "" {
			token = e.admin
		}
		if _, err := e.client(token).Upload(context.Background(), meta, []string{writeReport(t, xml)}); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.srv.scorePending(context.Background()); err != nil {
		t.Fatal(err)
	}
	// Two spaces, which a CODEOWNERS file cannot have.
	req := store.QuarantineRequest{TestRef: store.TestRef{Repo: "acme/api", Suite: "api", Key: "pkg::TestA"}, Owner: "Jane  Doe", Actor: "me"}
	if err := e.st.Quarantine(context.Background(), req, now); err != nil {
		t.Fatal(err)
	}
	admin := e.browser()
	admin.login(e.admin)
	_, body := admin.get("/?state=new&suite=api&sort=score&page=1&quarantined=true")
	link := "/?owner=Jane++Doe&quarantined=true&sort=score&state=new&suite=api"
	if !strings.Contains(html.UnescapeString(body), `href="`+link+`"`) {
		t.Errorf("no link %s", link)
	}
	if _, body := admin.get(link); !strings.Contains(body, "1 to 1 of 1") || !strings.Contains(body, `value="Jane  Doe"`) {
		t.Error("the link of an owner does not find the test")
	}
	if _, body := admin.get("/?state=all&owner=NONE"); !strings.Contains(body, "1 to 1 of 1") || !strings.Contains(body, "(no repository) / api") {
		t.Error("does not find the test without an owner and a repository")
	}
}

func TestSearchesWaitForEachOther(t *testing.T) {
	e := newEnv(t, nil)
	for range maxParallelSearches {
		e.srv.searches <- struct{}{}
	}
	e.srv.searchWait = 10 * time.Millisecond
	admin := e.browser()
	admin.login(e.admin)
	if resp, body := admin.get("/?q=lock"); resp.StatusCode != http.StatusServiceUnavailable || !strings.Contains(body, busySearching) || !strings.Contains(body, `value="lock"`) {
		t.Errorf("page: %d", resp.StatusCode)
	}
	if resp, _ := e.do("GET", "/api/v1/tests?q=lock", e.read, nil, ""); resp.StatusCode != http.StatusServiceUnavailable {
		t.Errorf("API: %d", resp.StatusCode)
	}
	if resp, _ := admin.get("/"); resp.StatusCode != http.StatusOK {
		t.Errorf("a list without a search waits: %d", resp.StatusCode)
	}
	<-e.srv.searches
	for range 3 {
		if resp, _ := admin.get("/?q=lock"); resp.StatusCode != http.StatusOK {
			t.Errorf("with a free place: %d", resp.StatusCode)
		}
	}
}
