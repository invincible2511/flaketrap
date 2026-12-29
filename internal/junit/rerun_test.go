package junit

import "testing"

func TestRerun(t *testing.T) {
	failed := func(name, file, variant string) Result {
		return Result{Key: "c::" + name, Classname: "c", Name: name, File: file, Variant: variant, Outcome: Failed, Attempts: 1, FailedAttempts: 1, FailureFP: "aa"}
	}
	passed := func(name, file, variant string) Result {
		return Result{Key: "c::" + name, Classname: "c", Name: name, File: file, Variant: variant, Outcome: Passed, Attempts: 1}
	}
	first := Combine([]Result{failed("t", "", ""), failed("proj", "", "chromium"), failed("proj", "", "firefox"), passed("ok", "", ""),
		passed("same", "a.js", ""), failed("same", "b.js", "")})
	nowFails := failed("ok", "", "")
	got := Rerun(first, Combine([]Result{passed("t", "", ""), passed("proj", "", "firefox"), nowFails, passed("same", "b.js", ""), passed("unseen", "", "")}))

	want := map[string][3]any{
		"c::t|":            {Passed, 2, 1},
		"c::proj|chromium": {Failed, 1, 1},
		"c::proj|firefox":  {Passed, 2, 1},
		"c::ok|":           {Passed, 1, 0},
		first[4].Key + "|": {Passed, 1, 0},
		first[5].Key + "|": {Passed, 2, 1},
	}
	if len(got) != len(first) {
		t.Fatalf("%d results, want %d", len(got), len(first))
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
