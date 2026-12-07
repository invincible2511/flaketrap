package junit

import (
	"bytes"
	"encoding/json"
	"flag"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/invincible2511/flaketrap/internal/identity"
)

var update = flag.Bool("update", false, "rewrite golden files")

const (
	fixtureDir = "../../testdata/junit"
	goldenDir  = "../../testdata/golden"
)

func defaultOptions(t testing.TB) Options {
	t.Helper()
	n, err := identity.New(identity.DefaultStrip)
	if err != nil {
		t.Fatal(err)
	}
	r, err := NewRedactor(nil)
	if err != nil {
		t.Fatal(err)
	}
	return Options{Normalizer: n, Redactor: r}
}

func TestGolden(t *testing.T) {
	var files []string
	err := filepath.WalkDir(fixtureDir, func(path string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && strings.HasSuffix(path, ".xml") {
			files = append(files, path)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(files) < 9 {
		t.Fatalf("found %d fixtures, want at least one per dialect", len(files))
	}
	opt := defaultOptions(t)
	for _, path := range files {
		rel, _ := filepath.Rel(fixtureDir, path)
		t.Run(filepath.ToSlash(rel), func(t *testing.T) {
			f, err := os.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			results, err := Parse(f, opt)
			if err != nil {
				t.Fatalf("Parse: %v", err)
			}
			got, err := json.MarshalIndent(results, "", "  ")
			if err != nil {
				t.Fatal(err)
			}
			got = append(got, '\n')
			golden := filepath.Join(goldenDir, strings.TrimSuffix(rel, ".xml")+".json")
			if *update {
				if err := os.MkdirAll(filepath.Dir(golden), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(golden, got, 0o644); err != nil {
					t.Fatal(err)
				}
				return
			}
			want, err := os.ReadFile(golden)
			if err != nil {
				t.Fatalf("read golden (run with -update to create): %v", err)
			}
			if !bytes.Equal(bytes.ReplaceAll(want, []byte("\r\n"), []byte("\n")), got) {
				t.Errorf("output differs from %s; rerun with -update and review the diff\n%s", golden, got)
			}
		})
	}
}
