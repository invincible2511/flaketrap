// Package quarantine reads and writes the committed quarantine file and
// renders quarantine lists as skip arguments for each test runner.
package quarantine

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/invincible2511/flaketrap/internal/store"
)

// DefaultPath is where the file is committed by convention.
const DefaultPath = ".flaketrap/quarantine.yaml"

// maxFileBytes bounds the file read by the run wrapper.
const maxFileBytes = 8 << 20

const dateLayout = "2006-01-02"

// File is the committed quarantine list for one suite. It lets the run
// wrapper decide without the server.
type File struct {
	Version int     `yaml:"version"`
	Suite   string  `yaml:"suite"`
	Tests   []Entry `yaml:"tests"`
}

// Entry is one quarantined test. Expires is a UTC date; the entry stops
// applying the day after it.
type Entry struct {
	Key     string `yaml:"key"`
	File    string `yaml:"file,omitempty"`
	Mode    string `yaml:"mode"`
	Reason  string `yaml:"reason,omitempty"`
	Owner   string `yaml:"owner,omitempty"`
	Expires string `yaml:"expires,omitempty"`
	// Known lists the errors that mode mute-known mutes.
	Known []string `yaml:"known,omitempty,flow"`
}

// Active reports whether the entry still applies at now.
func (e Entry) Active(now time.Time) bool {
	if e.Expires == "" {
		return true
	}
	d, err := time.Parse(dateLayout, e.Expires)
	if err != nil {
		return false
	}
	return now.UTC().Before(d.AddDate(0, 0, 1))
}

// FromEntries builds the file for suite from store entries. BROKEN tests
// are left out because they are never muted.
func FromEntries(suite string, entries []store.QuarantineEntry) File {
	f := File{Version: 1, Suite: suite, Tests: []Entry{}}
	for _, e := range entries {
		if e.Suite != suite || !e.Muted() {
			continue
		}
		var exp string
		if !e.ExpiresAt.IsZero() {
			// The file counts whole days; the last full day before the
			// server's expiry keeps the file from muting longer than it.
			exp = e.ExpiresAt.UTC().Truncate(24*time.Hour).AddDate(0, 0, -1).Format(dateLayout)
		}
		f.Tests = append(f.Tests, Entry{Key: e.Key, File: e.File, Mode: e.Mode, Reason: e.Reason, Owner: e.Owner, Expires: exp, Known: e.KnownFailures})
	}
	return f
}

// Write encodes f as YAML.
func Write(w io.Writer, f File) error {
	enc := yaml.NewEncoder(w)
	enc.SetIndent(2)
	if err := enc.Encode(f); err != nil {
		return fmt.Errorf("quarantine: encode: %w", err)
	}
	return enc.Close()
}

// Read decodes a quarantine file. Unknown fields are rejected so a typo in
// a hand-edited file does not silently disable an entry.
func Read(r io.Reader) (File, error) {
	body, err := io.ReadAll(io.LimitReader(r, maxFileBytes+1))
	if err != nil {
		return File{}, fmt.Errorf("quarantine: read: %w", err)
	}
	if len(body) > maxFileBytes {
		return File{}, errors.New("quarantine: file exceeds 8 MB")
	}
	var f File
	dec := yaml.NewDecoder(bytes.NewReader(body))
	dec.KnownFields(true)
	if err := dec.Decode(&f); err != nil && !errors.Is(err, io.EOF) {
		return File{}, fmt.Errorf("quarantine: decode: %w", err)
	}
	if f.Version != 1 {
		return File{}, fmt.Errorf("quarantine: unsupported version %d (want 1)", f.Version)
	}
	for i, e := range f.Tests {
		if e.Key == "" {
			return File{}, fmt.Errorf("quarantine: entry %d has no key", i+1)
		}
		if e.Mode != "" && !store.ValidMode(e.Mode) {
			return File{}, fmt.Errorf("quarantine: entry %q: unknown mode %q", e.Key, e.Mode)
		}
		if e.Expires != "" {
			if _, err := time.Parse(dateLayout, e.Expires); err != nil {
				return File{}, fmt.Errorf("quarantine: entry %q: expires must be YYYY-MM-DD", e.Key)
			}
		}
	}
	return f, nil
}

// ReadFile reads the file at path.
func ReadFile(path string) (File, error) {
	fh, err := os.Open(path)
	if err != nil {
		return File{}, err
	}
	defer fh.Close()
	return Read(fh)
}
