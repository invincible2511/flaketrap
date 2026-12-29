package junit

import (
	"os"
	"strings"
	"testing"
)

func TestRerun(t *testing.T) {
	failed := func(name, file, variant string) Result {
		return Result{Key: "c::" + name, Classname: "c", Name: name, File: file, Variant: variant, Outcome: Failed, Attempts: 1, FailedAttempts: 1, FailureFP: "aa"}
	}
	passed := func(name, file, variant string) Result {
		return Result{Key: "c::" + name, Classname: "c", Name: name, File: file, Variant: variant, Outcome: Passed, Attempts: 1}
	}
	first := Combine([]Result{failed("t", "", ""), failed("proj", "", "chromium"), failed("proj", "", "firefox"), passed("ok", "", ""),
		passed("same", "a.js", ""), failed("same", "b.js", ""), {Key: "c::skipped", Classname: "c", Name: "skipped", Outcome: Skipped}})
	nowFails := failed("ok", "", "")
	got := Rerun(first, Combine([]Result{passed("t", "", ""), passed("proj", "", "firefox"), nowFails, passed("same", "b.js", ""), passed("unseen", "", ""), passed("skipped", "", "")}))

	want := map[string][3]any{
		"c::t|":            {Passed, 2, 1},
		"c::proj|chromium": {Failed, 1, 1},
		"c::proj|firefox":  {Passed, 2, 1},
		"c::ok|":           {Failed, 2, 1},
		"c::unseen|":       {Passed, 1, 0},
		"c::skipped|":      {Passed, 1, 0},
		first[4].Key + "|": {Passed, 1, 0},
		first[5].Key + "|": {Passed, 2, 1},
	}
	if len(got) != len(want) {
		t.Fatalf("%d results, want %d", len(got), len(want))
	}
	for _, r := range got {
		if w := want[r.Key+"|"+r.Variant]; w != [3]any{r.Outcome, r.Attempts, r.FailedAttempts} {
			t.Errorf("%s %s: %s %d/%d, want %v", r.Key, r.Variant, r.Outcome, r.FailedAttempts, r.Attempts, w)
		}
	}
	if first[0].Outcome != Failed {
		t.Error("the first results changed")
	}
	// Without a file in the new report, either test could be meant.
	two := Combine([]Result{failed("same", "a.js", ""), failed("same", "b.js", "")})
	for _, r := range Rerun(two, []Result{passed("same", "", "")}) {
		if r.Outcome != Failed {
			t.Errorf("%s passed on a guess", r.Key)
		}
	}
}

func TestCrashedAndNotRun(t *testing.T) {
	const panicked = "panic: boom\n\ngoroutine 7 [running]:\ntesting.tRunner()"
	goCase := func(body string) string {
		return `<testsuites><testsuite name="p"><testcase classname="p" name="T"><failure message="Failed">` + body + `</failure></testcase></testsuite></testsuites>`
	}
	playwright := func(props string) string {
		return `<testsuites id=""><testsuite hostname="chromium"><testcase classname="a" name="T">` + props + `<skipped/></testcase></testsuite></testsuites>`
	}
	for _, c := range []struct {
		name, xml       string
		crashed, notRun bool
	}{
		{"plain failure", goCase("=== RUN   T\n    x_test.go:4: got 1\n--- FAIL: T (0.00s)\n"), false, false},
		{"logged panic", goCase("=== RUN   T\n    x_test.go:4: panic: no\n--- FAIL: T (0.00s)\n"), false, false},
		{"panic", goCase("=== RUN   T\n--- FAIL: T (0.00s)\n" + panicked), true, false},
		{"os.Exit", goCase("=== RUN   T\n2026/12/29 11:09:58 no db\n"), true, false},
		{"go-junit-report, process ended", `<testsuite><testcase classname="p" name="T"><error message="No test result found">x</error></testcase></testsuite>`, true, false},
		{"go-junit-report, panic", `<testsuite><testcase classname="p" name="T"><failure message="Failed">x</failure></testcase><system-out><![CDATA[` + panicked + `]]></system-out></testsuite>`, true, false},
		{"playwright skip", playwright(`<properties><property name="skip" value=""/></properties>`), false, false},
		{"playwright did not run", playwright(`<properties><property name="serial" value=""/></properties>`), false, true},
		{"skipped elsewhere", `<testsuite><testcase classname="p" name="T"><skipped/></testcase></testsuite>`, false, false},
	} {
		rs, err := Parse(strings.NewReader(c.xml), Options{})
		if err != nil || len(rs) != 1 || rs[0].Crashed != c.crashed || rs[0].NotRun != c.notRun {
			t.Errorf("%s: %+v, %v", c.name, rs, err)
		}
	}
	for _, f := range []string{"go/gotestsum.xml", "go/go-junit-report.xml", "playwright/report.xml"} {
		in, err := os.Open("../../testdata/junit/" + f)
		if err != nil {
			t.Fatal(err)
		}
		rs, err := Parse(in, Options{})
		in.Close()
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range rs {
			if r.Crashed || r.NotRun {
				t.Errorf("%s: %s: crashed %v, not run %v", f, r.Key, r.Crashed, r.NotRun)
			}
		}
	}
}
