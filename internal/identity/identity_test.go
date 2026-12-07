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

func TestHashIsSuiteScopedAndUnambiguous(t *testing.T) {
	if Hash("api", Key("a", "b")) == Hash("web", Key("a", "b")) {
		t.Error("suites must not share hashes")
	}
	if Hash("a", "b::c") == Hash("ab", "::c") {
		t.Error("concatenation must be unambiguous")
	}
	if k := "k"; Hash("api", k) != Hash("api", "k") || len(Hash("api", k)) != 64 {
		t.Error("hash must be deterministic")
	}
}
