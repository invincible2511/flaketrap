// Package e2e produces the JUnit series for flaketrap's end-to-end CLI test.
package e2e

import (
	"os"
	"path/filepath"
	"testing"
)

func TestStable(t *testing.T) {}

// TestFlaky fails on its first attempt only when FT_FLAKY_FAIL_ONCE=1. The
// attempt count lives in os.TempDir()/flaketrap-e2e-flaky.count; delete it
// before each run.
func TestFlaky(t *testing.T) {
	if os.Getenv("FT_FLAKY_FAIL_ONCE") != "1" {
		return
	}
	path := filepath.Join(os.TempDir(), "flaketrap-e2e-flaky.count")
	if _, err := os.Stat(path); err == nil {
		return
	}
	if err := os.WriteFile(path, []byte("1"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Error("first attempt fails: timed out waiting for server")
}

func TestBroken(t *testing.T) {
	t.Error("expected status 200, got 500")
}
