package junit

import (
	"bufio"
	"io"
)

// sanitizer replaces the C0 control characters that XML 1.0 forbids (all
// but tab, newline and carriage return) with a space, whether raw or
// written as a character reference. Runners copy test output into reports
// verbatim, and one ANSI escape would otherwise make encoding/xml reject
// the whole file.
type sanitizer struct {
	r   *bufio.Reader
	err error
}

func newSanitizer(r io.Reader) io.Reader {
	return &sanitizer{r: bufio.NewReaderSize(r, 64<<10)}
}

func (s *sanitizer) Read(p []byte) (int, error) {
	if s.err != nil {
		return 0, s.err
	}
	n := 0
	for n < len(p) {
		b, err := s.r.ReadByte()
		if err != nil {
			s.err = err
			if n > 0 {
				return n, nil
			}
			return 0, err
		}
		switch {
		case b < 0x20 && b != '\t' && b != '\n' && b != '\r':
			b = ' '
		case b == '&':
			if next, _ := s.r.Peek(12); len(next) > 0 && next[0] == '#' {
				if l := illegalRef(next); l > 0 {
					_, _ = s.r.Discard(l)
					b = ' '
				}
			}
		}
		p[n] = b
		n++
	}
	return n, nil
}

// illegalRef returns the length of ref, which follows an '&', if it is a
// character reference to a forbidden control character, or 0.
func illegalRef(ref []byte) int {
	i, base := 1, 10
	if i < len(ref) && (ref[i] == 'x' || ref[i] == 'X') {
		i, base = 2, 16
	}
	v, digits := 0, 0
	for ; i < len(ref) && ref[i] != ';'; i++ {
		d := digitValue(ref[i])
		if d < 0 || d >= base {
			return 0
		}
		v = v*base + d
		digits++
		if v > 0xff {
			return 0
		}
	}
	if i == len(ref) || digits == 0 || v >= 0x20 || v == '\t' || v == '\n' || v == '\r' {
		return 0
	}
	return i + 1
}

func digitValue(c byte) int {
	switch {
	case c >= '0' && c <= '9':
		return int(c - '0')
	case c >= 'a' && c <= 'f':
		return int(c-'a') + 10
	case c >= 'A' && c <= 'F':
		return int(c-'A') + 10
	}
	return -1
}
