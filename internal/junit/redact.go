package junit

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

// MaxMessageBytes caps a stored failure message.
const MaxMessageBytes = 4096

const redacted = "[REDACTED]"

var defaultSecrets = []string{
	`gh[pousr]_[A-Za-z0-9]{36,}`,
	`fts?_[0-9a-f]{64}`,
	`github_pat_[A-Za-z0-9_]{22,}`,
	`\b(AKIA|ASIA)[0-9A-Z]{16}\b`,
	`(?i)aws_secret_access_key\s*[=:]\s*\S+`,
	`eyJ[A-Za-z0-9_-]+\.eyJ[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+`,
	`(?i)bearer\s+[A-Za-z0-9._~+/-]+=*`,
}

// secretHints are the texts that a match of defaultSecrets contains, in lower
// case. The last is a letter that patterns in any case take for an "s".
var secretHints = []string{"ghp_", "gho_", "ghu_", "ghs_", "ghr_", "ft_", "fts_", "github_pat_", "akia", "asia", "aws_secret", "eyj", "bearer", "\u017f"}

// mayHaveSecret is false for a text without a built-in secret. Nearly all
// texts have none, and trying the patterns takes a hundred times longer.
func mayHaveSecret(s string) bool {
	s = strings.ToLower(s)
	return slices.ContainsFunc(secretHints, func(h string) bool { return strings.Contains(s, h) })
}

// Redactor removes secrets from failure text before it is stored.
type Redactor struct {
	builtin, extra []*regexp.Regexp
}

// NewRedactor builds a redactor from the built-in secret patterns plus extra.
func NewRedactor(extra []string) (*Redactor, error) {
	r := &Redactor{}
	for _, l := range []struct {
		patterns []string
		into     *[]*regexp.Regexp
	}{{defaultSecrets, &r.builtin}, {extra, &r.extra}} {
		for _, p := range l.patterns {
			re, err := regexp.Compile(p)
			if err != nil {
				return nil, fmt.Errorf("junit: compile redact pattern %q: %w", p, err)
			}
			*l.into = append(*l.into, re)
		}
	}
	return r, nil
}

// Clean redacts s and truncates it to MaxMessageBytes on a rune boundary.
// Redaction runs first so a secret cannot survive half-cut.
func (r *Redactor) Clean(s string) string {
	if r != nil {
		if mayHaveSecret(s) {
			for _, re := range r.builtin {
				s = re.ReplaceAllString(s, redacted)
			}
		}
		for _, re := range r.extra {
			s = re.ReplaceAllString(s, redacted)
		}
	}
	return truncate(s, MaxMessageBytes)
}

func truncate(s string, max int) string {
	if len(s) <= max {
		return s
	}
	cut := max
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}
