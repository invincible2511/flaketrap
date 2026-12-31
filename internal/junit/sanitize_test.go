package junit

import (
	"encoding/xml"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
)

// tokens returns what the decoder reads, with neighbouring texts joined and
// without empty comments.
func tokens(r io.Reader) (out []any, ok bool) {
	d := xml.NewDecoder(r)
	d.CharsetReader = charsetReader
	for {
		tok, err := d.Token()
		if err != nil {
			return out, err == io.EOF
		}
		switch t := tok.(type) {
		case xml.CharData:
			if n := len(out); n > 0 {
				if s, ok := out[n-1].(string); ok {
					out[n-1] = s + string(t)
					continue
				}
			}
			if len(t) > 0 {
				out = append(out, string(t))
			}
		case xml.Comment:
			if len(t) > 0 {
				out = append(out, t.Copy())
			}
		default:
			out = append(out, xml.CopyToken(tok))
		}
	}
}

// Cutting a text must not change the document, whatever is in it.
func FuzzCut(f *testing.F) {
	for _, s := range []string{
		"<a>one\ntwo\n\nthree &amp;\n&#10;x</a>", "<a><![CDATA[one\ntwo]]\n]]>x\n]]&gt;\n</a>", "<a b='>\n' c=\"'>\n\">\n\n</a>",
		"<a><!-- x\n>\n- -->\n\n</a>", "<?xml version=\"1.0\"?>\n\n<a/>\n\n", "<!DOCTYPE a [<!ENTITY b \"\n>\n\">]>\n<a>\n\n</a>",
		"<a>\u00e9\u00e9\u00e9 \u4e16\u754c 0123456789 abcdefghij</a>", "<a><![CDATA[]]]]><![CDATA[>\n\n]]></a>", "<a><?p >\n?>\n\n</a>", "<a>&\n;</a>", "<a>\r\n\r\n</a>",
	} {
		f.Add(s)
	}
	files, _ := filepath.Glob("../../testdata/junit/*/*.xml")
	if len(files) == 0 {
		f.Fatal("no reports")
	}
	for _, file := range files {
		b, err := os.ReadFile(file)
		if err != nil {
			f.Fatal(err)
		}
		f.Add(string(b))
	}
	f.Fuzz(func(t *testing.T, s string) {
		want, ok := tokens(newCutter(strings.NewReader(s), 1<<30, 1<<30))
		for _, soft := range []int{2, 20} {
			got, gotOK := tokens(newCutter(strings.NewReader(s), soft, soft+4))
			if ok != gotOK {
				t.Fatalf("read without an error: %v, and %v when it is cut after %d bytes", ok, gotOK, soft)
			}
			if ok && !reflect.DeepEqual(got, want) {
				t.Errorf("cut after %d bytes\ngot  %q\nwant %q", soft, got, want)
			}
		}
	})
}

// output makes n bytes of log lines.
type output struct{ n int }

func (o *output) Read(p []byte) (int, error) {
	if o.n <= 0 {
		return 0, io.EOF
	}
	p = p[:min(len(p), o.n)]
	for i := range p {
		p[i] = "2026-12-31 INFO connected\n"[(o.n-i)%26]
	}
	o.n -= len(p)
	return len(p), nil
}

func withOutput(size int, before, after string) io.Reader {
	return io.MultiReader(strings.NewReader(before), &output{size}, strings.NewReader(after))
}

func TestLongOutputNeedsNoMemory(t *testing.T) {
	const size = 64 << 20
	for name, r := range map[string]io.Reader{
		"text":  withOutput(size, `<testsuite><testcase classname="a" name="T"><system-out>`, `</system-out></testcase></testsuite>`),
		"CDATA": withOutput(size, `<testsuite><testcase classname="a" name="T"><system-out><![CDATA[`, `]]></system-out></testcase></testsuite>`),
	} {
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		rs, err := Parse(r, Options{})
		runtime.ReadMemStats(&after)
		if err != nil || len(rs) != 1 || rs[0].Outcome != Passed {
			t.Fatalf("%s: %+v, %v", name, rs, err)
		}
		if used := (after.TotalAlloc - before.TotalAlloc) >> 20; used > 4 {
			t.Errorf("%s: read %d MB of output with %d MB of memory", name, size>>20, used)
		}
	}
}

func TestPanicAfterLongOutput(t *testing.T) {
	const before = `<testsuite><testcase classname="p" name="T"><failure message="Failed">x</failure></testcase><system-out><![CDATA[`
	for size := 64<<10 - 40; size < 64<<10+40; size++ {
		rs, err := Parse(withOutput(size, before, "\npanic: boom\n\ngoroutine 7 [running]:\n]]></system-out></testsuite>"), Options{})
		if err != nil || len(rs) != 1 || !rs[0].Crashed {
			t.Fatalf("after %d bytes: %+v, %v", size, rs, err)
		}
	}
	rs, err := Parse(withOutput(2<<20, before, " panic: no\n goroutine 7\n]]></system-out></testsuite>"), Options{})
	if err != nil || rs[0].Crashed {
		t.Errorf("no panic: %+v, %v", rs, err)
	}
}

func BenchmarkParse(b *testing.B) {
	files, _ := filepath.Glob("../../testdata/junit/*/*.xml")
	var docs []string
	size := 0
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			b.Fatal(err)
		}
		docs = append(docs, string(raw))
		size += len(raw)
	}
	b.SetBytes(int64(size))
	b.ReportAllocs()
	for b.Loop() {
		for _, d := range docs {
			_, _ = Parse(strings.NewReader(d), Options{})
		}
	}
}

func BenchmarkSanitize(b *testing.B) {
	b.SetBytes(16 << 20)
	for b.Loop() {
		_, _ = io.Copy(io.Discard, newSanitizer(withOutput(16<<20, "<a>", "</a>")))
	}
}
