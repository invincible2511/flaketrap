package source

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// The classnames are shaped like those in testdata/junit.
func TestTestFiles(t *testing.T) {
	root := t.TempDir()
	var files []string
	for name, body := range map[string]string{
		"go.mod":                "module example.com/app\n\ngo 1.25\n",
		"root_test.go":          "package app\n\nfunc TestRoot(t *testing.T) {}\n",
		"store/a_test.go":       "package store\n\nfunc TestLock(t *testing.T) {}\n",
		"store/b_test.go":       "package store\n\nfunc TestLockTwice(t *testing.T) {}\n",
		"store/store.go":        "package store\n",
		"tools/go.mod":          "module \"example.com/app/tools\"\n",
		"tools/store/x_test.go": "package store\n\nfunc TestLock(t *testing.T) {}\n",

		"a/src/test/java/sample/RetryTest.java": "",
		"b/src/test/java/other/RetryTest.java":  "",
		"b/src/test/java/twice/SameTest.java":   "",
		"a/src/test/java/twice/SameTest.java":   "",
		"kt/src/ShortPathTest.kt":               "// Tests.\npackage com.acme\n\nclass ShortPathTest\n",
		"py/tests/test_sample.py":               "",
		"tests/test_sample.py":                  "",
		"py/pkg/test_one.py":                    "",
		"py/orders.py":                          "",
		"net/Billing/CalculatorTests.cs":        "\ufeffusing Xunit;\r\n\r\nnamespace Acme.Tests;\r\n\r\npublic class CalculatorTests {}\r\n",
		"net/Shipping/ParcelTests.cs":           "namespace Acme.Shipping\n{\n    public class ParcelTests {}\n}\n",
		"net/Rates/RateTests.fs":                "module Acme.Rates.RateTests\n\nlet x = 1\n",
		"net/OrderTest.cs":                      "namespace Acme;\n",
		"kt/src/a/UtilTest.kt":                  "package com.a\n",
		"b/src/test/java/com/b/Suite.java":      "package com.b;\n",
		"kt/src/NoPackageTest.kt":               "class NoPackageTest\n",
		"shop/tests.py":                         "",
		"tests/check_orders.py":                 "",
		"services/a/tests/test_mount.py":        "",
		"services/b/tests/test_mount.py":        "",
		"tests/test_mount.py":                   "",
		"tests/math.test.js":                    "",
		"web/tests/math.test.js":                "",
		"web/e2e/login.spec.js":                 "",
		"shop/e2e/login.spec.js":                "",
		"spec/calculator_spec.rb":               "",
	} {
		files = append(files, name)
		if err := os.MkdirAll(filepath.Join(root, filepath.Dir(name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	slices.Sort(files)
	for _, c := range []struct {
		name, dir, file, class, test string
		want                         string
	}{
		{"go", "", "", "example.com/app/store", "TestLock/slow path", "store/a_test.go"},
		{"go, test that is not found", "", "", "example.com/app/store", "TestGone", "store/a_test.go store/b_test.go"},
		{"go, root package", "", "", "example.com/app", "TestRoot", "root_test.go"},
		{"go, nested module", "", "", "example.com/app/tools/store", "TestLock", "tools/store/x_test.go"},
		{"go, other module", "", "", "example.com/apples/store", "TestLock", ""},
		{"java", "", "", "sample.RetryTest", "x()", "a/src/test/java/sample/RetryTest.java"},
		{"java, nested class", "", "", "other.RetryTest$Inner", "x()", "b/src/test/java/other/RetryTest.java"},
		{"java, other package", "", "", "missing.RetryTest", "x()", ""},
		{"java, in two modules", "", "", "twice.SameTest", "x()", "a/src/test/java/twice/SameTest.java b/src/test/java/twice/SameTest.java"},
		{"java, in the module that ran", "b/", "", "twice.SameTest", "x()", "b/src/test/java/twice/SameTest.java"},
		{"kotlin, short directory", "", "", "com.acme.ShortPathTest", "x()", "kt/src/ShortPathTest.kt"},
		{"pytest", "py/", "", "tests.test_sample", "test_x", "py/tests/test_sample.py"},
		{"pytest, class", "py/", "", "pkg.test_one.TestThing", "test_x", "py/pkg/test_one.py"},
		{"pytest, not a test module", "", "", "orders.Thing", "x", ""},
		{"pytest, own name for test modules", "", "", "tests.check_orders.TestX", "test_x", "tests/check_orders.py"},
		{"pytest, module that is not tracked", "", "", "tests.test_new.TestX", "test_x", ""},
		{"one word that is also a module", "", "", "orders", "adds", ""},
		{"kotlin, same class in another package", "", "", "com.b.UtilTest", "x()", ""},
		{"kotlin, no package", "", "", "NoPackageTest", "x()", "kt/src/NoPackageTest.kt"},
		{"java, same class in another language", "", "", "com.b.OrderTest", "x()", ""},
		{"dotnet, same class in another namespace", "", "", "Acme.Shipping.CalculatorTests", "Adds", ""},
		{"dotnet, namespace with braces", "", "", "Acme.Shipping.ParcelTests", "Adds", "net/Shipping/ParcelTests.cs"},
		{"f#, module", "", "", "Acme.Rates.RateTests", "Adds", "net/Rates/RateTests.fs"},
		{"container, any of three directories", "", "/app/tests/test_mount.py", "x", "x", "services/a/tests/test_mount.py services/b/tests/test_mount.py tests/test_mount.py"},
		{"container, longer path", "", "/app/b/tests/test_mount.py", "x", "x", "services/b/tests/test_mount.py"},
		{"container, only the name fits", "", "/app/test_mount.py", "x", "x", ""},
		{"installed package", "", "/usr/lib/python3/site-packages/tests/test_mount.py", "x", "x", ""},
		{"workspace or root", "", "", "tests/math.test.js", "adds", "tests/math.test.js web/tests/math.test.js"},
		{"dotnet", "", "", "Acme.Tests.CalculatorTests+WhenEmpty", "Adds", "net/Billing/CalculatorTests.cs"},
		{"vitest", "web/", "", "tests/math.test.js", "math > adds", "web/tests/math.test.js"},
		{"playwright, two projects", "", "", "login.spec.js", "logs in", "shop/e2e/login.spec.js web/e2e/login.spec.js"},
		{"playwright, in one of them", "shop/", "", "login.spec.js", "logs in", "shop/e2e/login.spec.js"},
		{"jest with a file", "web/", "tests/math.test.js", "math adds", "math adds", "web/tests/math.test.js"},
		{"jest without a file", "web/", "", "math adds two numbers", "math adds two numbers", ""},
		{"rspec", "", "spec/calculator_spec.rb", "spec.calculator_spec", "adds", "spec/calculator_spec.rb"},
		{"absolute path", "", filepath.ToSlash(root) + "/spec/calculator_spec.rb", "X", "adds", "spec/calculator_spec.rb"},
		{"nothing", "", "", "", "x", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			l := NewLocator(Checkout{Root: filepath.ToSlash(root), Dir: c.dir, Files: files})
			if got := strings.Join(l.TestFiles(c.file, c.class, c.test), " "); got != c.want {
				t.Errorf("got %q, want %q", got, c.want)
			}
		})
	}
}
