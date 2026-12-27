package junit

import (
	"fmt"
	"regexp"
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

// Redactor removes secrets from failure text before it is stored.
type Redactor struct {
	res []*regexp.Regexp
}

// NewRedactor builds a redactor from the built-in secret patterns plus extra.
func NewRedactor(extra []string) (*Redactor, error) {
	r := &Redactor{}
	for _, p := range append(append([]string{}, defaultSecrets...), extra...) {
		re, err := regexp.Compile(p)
		if err != nil {
			return nil, fmt.Errorf("junit: compile redact pattern %q: %w", p, err)
		}
		r.res = append(r.res, re)
	}
	return r, nil
}

// Clean redacts s and truncates it to MaxMessageBytes on a rune boundary.
// Redaction runs first so a secret cannot survive half-cut.
func (r *Redactor) Clean(s string) string {
	if r != nil {
		for _, re := range r.res {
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
