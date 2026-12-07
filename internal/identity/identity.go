// Package identity turns runner-specific test names into stable keys.
package identity

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"regexp"
	"strings"
)

// DefaultStrip removes volatile fragments that some runners embed in test
// names, so the same test keeps one identity across runs.
var DefaultStrip = []string{
	`\(\d+(\.\d+)?\s?(ns|us|µs|ms|s)\)`,
	`\b0x[0-9a-fA-F]{6,}\b`,
	`\b[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}\b`,
}

var (
	ansiRE  = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]`)
	spaceRE = regexp.MustCompile(`[\s\x00-\x1f\x7f]+`)
)

// Normalizer normalises class names and test names. The zero value strips
// only ANSI escapes and whitespace; use New for configurable regexes.
type Normalizer struct {
	strip []*regexp.Regexp
}

// New compiles the strip patterns. Each match is removed from names.
func New(strip []string) (*Normalizer, error) {
	n := &Normalizer{}
	for _, p := range strip {
		re, err := regexp.Compile(p)
		if err != nil {
			return nil, fmt.Errorf("identity: compile strip pattern %q: %w", p, err)
		}
		n.strip = append(n.strip, re)
	}
	return n, nil
}

// Norm trims s, removes ANSI escapes and strip matches, and collapses
// runs of whitespace and control characters into one space.
func (n *Normalizer) Norm(s string) string {
	s = ansiRE.ReplaceAllString(s, "")
	if n != nil {
		for _, re := range n.strip {
			s = re.ReplaceAllString(s, "")
		}
	}
	return strings.TrimSpace(spaceRE.ReplaceAllString(s, " "))
}

// Names returns the normalised classname and name. When the name already
// contains the classname (jest-junit uses the full title for both;
// mocha-junit-reporter uses the title as classname and the full title as
// name) the classname is dropped so the key does not repeat it.
func (n *Normalizer) Names(classname, name string) (string, string) {
	c, m := n.Norm(classname), n.Norm(name)
	if c == m || (c != "" && strings.HasSuffix(m, " "+c)) {
		c = ""
	}
	return c, m
}

// Key is the human-readable identity: classname "::" name. A non-empty file
// is part of the identity when the classname alone cannot tell two tests
// apart; it stands in for an empty classname and is appended otherwise.
func Key(classname, name, file string) string {
	switch {
	case file == "":
		return classname + "::" + name
	case classname == "":
		return file + "::" + name
	}
	return classname + "::" + name + " (" + file + ")"
}

// Hash is the identity stored as tests.key_hash, unique within a suite.
// Norm removes control characters from names, so the unit separator keeps
// ("a::b", "c") and ("a", "b::c") apart.
func Hash(classname, name, file string) string {
	sum := sha256.Sum256([]byte(classname + "\x1f" + name + "\x1f" + file))
	return hex.EncodeToString(sum[:])
}
