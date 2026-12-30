package junit

import (
	"encoding/xml"
	"regexp"
	"strings"
)

// detector finds out which test runner wrote a report. The names are those of
// quarantine.SelectFormats.
type detector struct {
	runner string
	// single is set when the root is one suite, as in Java.
	single bool
	// bare is set when that suite lists properties but has none. Gradle does
	// that; other Java tools write the system properties.
	bare bool
}

var runnerNames = map[string]string{
	"jest tests":   "jest",
	"vitest tests": "vitest",
	"pytest tests": "pytest",
	"pytest":       "pytest",
	"rspec":        "rspec",
}

func (d *detector) element(t xml.StartElement, root bool) {
	switch t.Name.Local {
	case "testsuites", "testsuite":
		if root {
			d.single = t.Name.Local == "testsuite"
		}
		pkg := attr(t, "package")
		switch {
		case d.runner != "":
		case strings.Contains(attr(t, "noNamespaceSchemaLocation"), "surefire"):
			d.runner = "surefire"
		case strings.HasSuffix(pkg, ".dll"), pkg == "not available": // JUnitXml.TestLogger, trx2junit
			d.runner = "dotnet"
		default:
			d.runner = runnerNames[strings.TrimSpace(attr(t, "name"))]
		}
	case "properties":
		d.bare = d.single
	case "property":
		d.bare = false
		if d.runner == "" && attr(t, "name") == "go.version" {
			d.runner = "go"
		}
	}
}

var (
	goTestName  = regexp.MustCompile(`^(?:Test|Example|Fuzz)(?:[^\sa-z]\S*)?$`)
	goPackage   = regexp.MustCompile(`^[\w.~-]+(?:/[\w.~-]+)*$`)
	javaClassRE = regexp.MustCompile(`^[\pL_][\pL\pN_$]*(?:\.[\pL_][\pL\pN_$]*)+$`)
)

// result returns the runner, or "" if it is not clear.
func (d *detector) result(cases []*rawCase, playwright bool) string {
	switch {
	case d.runner != "":
		return d.runner
	case playwright:
		return "playwright"
	case len(cases) == 0:
		return ""
	}
	all := func(f func(*rawCase) bool) bool {
		for _, c := range cases {
			if !f(c) {
				return false
			}
		}
		return true
	}
	switch {
	case all(func(c *rawCase) bool {
		return strings.Contains(c.file, ".cy.") || strings.HasPrefix(c.file, "cypress/")
	}):
		return "cypress"
	case all(func(c *rawCase) bool {
		return c.classname == c.suite && goPackage.MatchString(c.suite) && (goTestName.MatchString(c.name) || strings.HasPrefix(c.name, "["))
	}):
		return "go" // go-junit-report
	case d.bare && all(func(c *rawCase) bool { return c.classname == c.suite && javaClassRE.MatchString(c.suite) }):
		return "gradle"
	}
	return ""
}
