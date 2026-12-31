package junit

import (
	"bufio"
	"bytes"
	"io"
	"strings"
)

// sanitizer replaces the C0 control characters that XML 1.0 forbids (all
// but tab, newline and carriage return) with a space, whether raw or
// written as a character reference. Runners copy test output into reports
// verbatim, and one ANSI escape would otherwise make encoding/xml reject
// the whole file.
//
// It also cuts long texts into pieces, because encoding/xml keeps a text in
// memory until its end, and some tests print many megabytes. An empty comment
// in a text changes nothing but that the decoder returns it in two parts.
type sanitizer struct {
	r   *bufio.Reader
	err error

	// A text is cut at the first line end after soft bytes, or anywhere safe
	// after hard bytes.
	soft, hard int
	in         markup
	// size is how long the text, or the part of it since the last cut, is.
	size int
	// quote is the open quotation mark of an attribute, or 0.
	quote byte
	// last are the two bytes before the current one.
	last [2]byte
	// skip counts the bytes that belong to the start of the markup.
	skip int
	// ref counts the bytes since a "&" that is not closed yet, or is 0.
	ref     int
	pending string
}

// markup is the part of an XML document that a byte belongs to.
type markup int

const (
	inText markup = iota
	inCDATA
	inTag
	inComment
	inInstruction
	// inUnknown follows a document type, which can hold anything.
	inUnknown
)

func newSanitizer(r io.Reader) io.Reader { return newCutter(r, 64<<10, 1<<20) }

func newCutter(r io.Reader, soft, hard int) *sanitizer {
	return &sanitizer{r: bufio.NewReaderSize(r, 64<<10), soft: soft, hard: hard}
}

func (s *sanitizer) Read(p []byte) (int, error) {
	n := 0
	for n < len(p) {
		if s.pending != "" {
			c := copy(p[n:], s.pending)
			n, s.pending = n+c, s.pending[c:]
			continue
		}
		if s.err != nil {
			break
		}
		if c := s.copyPlain(p[n:]); c > 0 {
			n += c
			continue
		}
		b, err := s.r.ReadByte()
		if err != nil {
			s.err = err
			break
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
		s.follow(b)
	}
	if n > 0 || len(p) == 0 {
		return n, nil
	}
	return 0, s.err
}

// plain are the bytes that neither need a change nor end anything.
var plain = func() (t [256]bool) {
	for b := range t {
		t[b] = b >= 0x20 && !strings.ContainsRune("&<>\"'", rune(b)) || b == '\t' || b == '\n' || b == '\r'
	}
	return t
}()

// copyPlain copies the plain bytes that come next, which are most of a report,
// without looking at where they are. It returns 0 where that matters.
func (s *sanitizer) copyPlain(p []byte) int {
	room := min(len(p), s.r.Buffered())
	if s.in == inText || s.in == inCDATA {
		room = min(room, s.soft-s.size-1)
	}
	if room <= 0 || s.skip > 0 || s.ref > 0 {
		return 0
	}
	next, _ := s.r.Peek(room)
	n := 0
	for n < len(next) && plain[next[n]] {
		n++
	}
	if n == 0 {
		return 0
	}
	copy(p, next[:n])
	_, _ = s.r.Discard(n)
	if s.last[0] = s.last[1]; n > 1 {
		s.last[0] = next[n-2]
	}
	s.last[1] = next[n-1]
	s.size += n
	return n
}

// follow keeps track of where in the document b is, and cuts texts.
func (s *sanitizer) follow(b byte) {
	if s.skip > 0 {
		s.skip--
		return
	}
	switch s.in {
	case inText:
		if b == '<' {
			s.open()
			return
		}
		switch {
		case b == '&':
			s.ref = 1
		case b == ';' || s.ref > maxRef:
			s.ref = 0
		case s.ref > 0:
			s.ref++
		}
		if s.size++; s.ref == 0 && s.mayCut(b) {
			s.pending, s.size = "<!---->", 0
		}
	case inCDATA:
		if b == '>' && s.last == [2]byte{']', ']'} {
			s.in, s.size, s.ref = inText, 0, 0
		} else if s.size++; s.mayCut(b) {
			s.pending, s.size, b = "]]><![CDATA[", 0, 0
		}
	case inTag:
		switch {
		case s.quote != 0:
			if b == s.quote {
				s.quote = 0
			}
		case b == '"' || b == '\'':
			s.quote = b
		case b == '>':
			s.in, s.size, s.ref = inText, 0, 0
		}
	case inComment:
		if b == '>' && s.last == [2]byte{'-', '-'} {
			s.in, s.size, s.ref = inText, 0, 0
		}
	case inInstruction:
		if b == '>' && s.last[1] == '?' {
			s.in, s.size, s.ref = inText, 0, 0
		}
	}
	s.last = [2]byte{s.last[1], b}
}

// maxRef is longer than any reference in a report that can be read.
const maxRef = 64

func (s *sanitizer) mayCut(b byte) bool {
	if s.size < s.soft {
		return false
	}
	// Not inside a character of several bytes, or in "]]>".
	return b == '\n' || s.size >= s.hard && (b == ' ' || b >= '0' && b <= '9' || b >= 'A' && b <= 'Z' || b >= 'a' && b <= 'z')
}

// open finds out what a "<" starts.
func (s *sanitizer) open() {
	s.last, s.quote = [2]byte{}, 0
	next, _ := s.r.Peek(8)
	switch {
	case bytes.HasPrefix(next, []byte("![CDATA[")):
		s.in, s.skip, s.size = inCDATA, 8, 0
	case bytes.HasPrefix(next, []byte("!--")):
		s.in, s.skip = inComment, 3
	case bytes.HasPrefix(next, []byte("!")):
		s.in = inUnknown
	case bytes.HasPrefix(next, []byte("?")):
		s.in, s.skip = inInstruction, 1
	default:
		s.in = inTag
	}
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
