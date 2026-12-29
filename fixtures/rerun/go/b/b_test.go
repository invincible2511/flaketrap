package b

import (
	"os"
	"path/filepath"
	"testing"
)

func TestOtherPackage(t *testing.T) {
	p := filepath.Join(os.Getenv("FT_ONCE"), "b")
	if _, err := os.Stat(p); err != nil {
		_ = os.WriteFile(p, nil, 0o644)
		t.Error("first attempt fails")
	}
}
