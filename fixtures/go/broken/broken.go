// Package broken does not compile on purpose: it produces the build-failure fixtures.
package broken

func Answer() int {
	return "forty-two"
}
