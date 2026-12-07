package calc

import "testing"

func TestAdd(t *testing.T) {
	if got := Add(2, 3); got != 5 {
		t.Errorf("Add(2, 3) = %d, want 5", got)
	}
}

func TestSub(t *testing.T) {
	if got := Sub(5, 3); got != 2 {
		t.Errorf("Sub(5, 3) = %d, want 2", got)
	}
}

func TestMul(t *testing.T) {
	t.Skip("multiplication is not implemented yet")
}

func TestDiv(t *testing.T) {
	cases := []struct {
		name   string
		a, b   int
		want   int
		wantOK bool
	}{
		{"even split", 10, 2, 5, true},
		{"by zero", 1, 0, 0, false},
		{"café", 9, 3, 3, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := Div(tc.a, tc.b)
			if got != tc.want || ok != tc.wantOK {
				t.Errorf("Div(%d, %d) = %d, %v; want %d, %v", tc.a, tc.b, got, ok, tc.want, tc.wantOK)
			}
		})
	}
}
