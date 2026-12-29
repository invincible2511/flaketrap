package a

import (
	"os"
	"path/filepath"
	"testing"
)

func once(t *testing.T, name string) {
	p := filepath.Join(os.Getenv("FT_ONCE"), name)
	if _, err := os.Stat(p); err != nil {
		_ = os.WriteFile(p, nil, 0o644)
		t.Error("first attempt fails")
	}
}

func TestPasses(t *testing.T) {}

func TestTop(t *testing.T) {
	t.Run(`sub (one) $HOME "q" 's'`, func(t *testing.T) { once(t, "sub") })
	t.Run("other", func(t *testing.T) {})
}

func TestTopLevel(t *testing.T) { once(t, "top") }
