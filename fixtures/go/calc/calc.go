// Package calc is a fixture package for producing JUnit reports.
package calc

func Add(a, b int) int { return a + b }

func Sub(a, b int) int { return a + b } // deliberately wrong so TestSub fails

func Div(a, b int) (int, bool) {
	if b == 0 {
		return 0, false
	}
	return a / b, true
}
