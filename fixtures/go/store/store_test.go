package store

import (
	"os"
	"path/filepath"
	"testing"
)

func TestPutGet(t *testing.T) {
	s := New()
	s.Put("a", "1")
	if v, ok := s.Get("a"); !ok || v != "1" {
		t.Errorf("Get(a) = %q, %v; want \"1\", true", v, ok)
	}
}

func TestStore(t *testing.T) {
	t.Run("get", func(t *testing.T) {
		t.Run("missing key", func(t *testing.T) {
			if _, ok := New().Get("nope"); ok {
				t.Error("Get(nope) found a value")
			}
		})
		t.Run("present key", func(t *testing.T) {
			s := New()
			s.Put("k", "v")
			if _, ok := s.Get("k"); !ok {
				t.Error("Get(k) found nothing")
			}
		})
	})
	t.Run("overwrite", func(t *testing.T) {
		s := New()
		s.Put("k", "old")
		s.Put("k", "new")
		if v, _ := s.Get("k"); v != "old" {
			t.Errorf("Get(k) = %q, want %q", v, "old")
		}
	})
}

func TestPersist(t *testing.T) {
	t.Skip("needs a real disk backend")
}

// TestFlaky fails on its first run and passes afterwards. The attempt count
// lives in a file in os.TempDir() named by FT_GO_FLAKY_COUNTER; delete it
// before each run.
func TestFlaky(t *testing.T) {
	name := os.Getenv("FT_GO_FLAKY_COUNTER")
	if name == "" {
		name = "flaketrap-go-flaky.count"
	}
	path := filepath.Join(os.TempDir(), name)
	if _, err := os.Stat(path); err == nil {
		return
	}
	if err := os.WriteFile(path, []byte("1"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Error("first attempt fails: connection reset by peer")
}

func TestAlwaysFails(t *testing.T) {
	t.Error("store is read-only")
}
