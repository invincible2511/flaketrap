package identity

import "testing"

func TestNorm(t *testing.T) {
	n, err := New(DefaultStrip)
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		in, want string
	}{
		{"  TestX  ", "TestX"},
		{"\x1b[31mred\x1b[0m test", "red test"},
		{"a\t\n  b", "a b"},
		{"loads page (1.23s)", "loads page"},
		{"ptr 0xc000123abc leaks", "ptr leaks"},
		{"user 123e4567-e89b-12d3-a456-426614174000 found", "user found"},
		{"café naïve", "café naïve"},
		{"", ""},
	}
	for _, tt := range tests {
		if got := n.Norm(tt.in); got != tt.want {
			t.Errorf("Norm(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

func TestNormNilNormalizer(t *testing.T) {
	var n *Normalizer
	if got := n.Norm(" a  b "); got != "a b" {
		t.Errorf("got %q", got)
	}
}

func TestNewRejectsBadPattern(t *testing.T) {
	if _, err := New([]string{"("}); err == nil {
		t.Fatal("expected error")
	}
}

func TestNamesCollapsesEqualClassname(t *testing.T) {
	n, _ := New(nil)
	c, m := n.Names("sum adds", " sum adds ")
	if c != "" || m != "sum adds" {
		t.Errorf("got %q %q", c, m)
	}
	c, m = n.Names("pkg.Class", "test_x[1]")
	if c != "pkg.Class" || m != "test_x[1]" {
		t.Errorf("got %q %q", c, m)
	}
}

func TestKey(t *testing.T) {
	tests := []struct{ classname, name, file, want string }{
		{"pkg", "TestX", "", "pkg::TestX"},
		{"", "math adds", "a.test.js", "a.test.js::math adds"},
		{"pkg", "TestX", "x_test.go", "pkg::TestX (x_test.go)"},
	}
	for _, tt := range tests {
		if got := Key(tt.classname, tt.name, tt.file); got != tt.want {
			t.Errorf("Key(%q, %q, %q) = %q, want %q", tt.classname, tt.name, tt.file, got, tt.want)
		}
	}
}

func TestHashIsUnambiguous(t *testing.T) {
	if Key("a::b", "c", "") != Key("a", "b::c", "") {
		t.Fatal("premise: the display keys collide")
	}
	if Hash("a::b", "c", "") == Hash("a", "b::c", "") {
		t.Error("hash must keep classname and name apart")
	}
	if Hash("", "t", "a.test.js") == Hash("", "t", "b.test.js") {
		t.Error("hash must include the file")
	}
	if h := Hash("pkg", "T", ""); len(h) != 64 {
		t.Errorf("hash %q is not hex sha256", h)
	}
}

func TestNormRemovesControlCharacters(t *testing.T) {
	var n *Normalizer
	if got := n.Norm("a\x1fb\x00c\x7f"); got != "a b c" {
		t.Errorf("got %q", got)
	}
}
