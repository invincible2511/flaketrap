package setup

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

const gotestsum = "go run gotest.tools/gotestsum@v1.13.0 --junitfile reports/unit.xml --"

func TestForCommand(t *testing.T) {
	scripts := map[string]string{
		"test": "npm run test:unit", "test:unit": "jest", "e2e": "playwright test", "both": "eslint . && jest",
		"lint": "eslint .", "ci": "vitest run", "loop": "npm run loop", "env": "CI=1 vitest run", "hooked": "jest", "posthooked": "echo",
	}
	const (
		jest   = " --reporters=default --reporters=jest-junit"
		vitest = " --reporter=default --reporter=junit --outputFile.junit=reports/unit.xml"
	)
	for line, want := range map[string]string{
		"go test ./...":                       "go: " + gotestsum + " ./...",
		"go test -race -count=1 ./...":        "go: " + gotestsum + " -race -count=1 ./...",
		"CGO_ENABLED=1 go test ./...":         "go: CGO_ENABLED=1 " + gotestsum + " ./...",
		"gotestsum -- ./...":                  "go: gotestsum --junitfile reports/unit.xml -- ./...",
		"gotestsum --junitfile out.xml ./...": "go: gotestsum --junitfile out.xml ./...",
		"go test ./... | tee out.txt":         "go: ",
		"go test -run=^$ -bench=. ./...":      "",
		"go test -c ./cmd":                    "",
		"go vet ./...":                        "",
		"# go test ./...":                     "",
		"echo go test":                        "",
		"cd api && go test ./...":             "go: ",
		"make && echo pytest":                 "",
		"npm install":                         "",
		"pytest -q tests":                     "pytest: pytest -q tests --junitxml=reports/unit.xml",
		"uv run python -m pytest":             "pytest: uv run python -m pytest --junitxml=reports/unit.xml",
		"pytest --junitxml=out/a.xml":         "pytest: pytest --junitxml=out/a.xml",
		"pytest --junitxml=$OUT":              "pytest: ",
		"pytest -- tests":                     "pytest: ",
		"pytest --version":                    "",
		"pip install pytest":                  "",
		"npx jest --ci":                       "jest: npx jest --ci" + jest,
		"npx jest --reporters=jest-junit":     "jest: npx jest --reporters=jest-junit",
		"npm test":                            "jest: npm test -- --" + jest,
		"npm run test:unit":                   "jest: npm run test:unit --" + jest,
		"npm run test:unit -- --ci":           "jest: npm run test:unit -- --ci" + jest,
		"yarn test:unit":                      "jest: yarn test:unit" + jest,
		"pnpm run ci":                         "vitest: pnpm run ci" + vitest,
		"npm run env":                         "vitest: npm run env --" + vitest,
		"npm ci":                              "",
		"npm run lint":                        "",
		"npm run loop":                        "",
		"npm run both":                        "jest: ",
		"npm run missing":                     "",
		"bun test":                            "",
		"npm run e2e":                         "playwright: npm run e2e",
		"npx playwright install":              "",
		"npx cypress run --browser chrome":    "cypress: npx cypress run --browser chrome",
		"bundle exec rspec":                   "rspec: bundle exec rspec --format progress --format RspecJunitFormatter --out reports/unit.xml",
		"mvn -B verify":                       "surefire: mvn -B verify",
		"mvn -B verify | tee build.log":       "surefire: mvn -B verify | tee build.log",
		"npm run hooked":                      "jest: ",
		"npx playwright test ${{ a || b }}":   "playwright: npx playwright test ${{ a || b }}",
		"npx playwright test; echo":           "playwright: ",
		"pytest --junitxml=a.xml && echo":     "pytest: ",
		"mvn -B package -DskipTests":          "",
		"./gradlew :api:test --continue":      "gradle: ./gradlew :api:test --continue",
		"./gradlew build -x test":             "",
		"dotnet test --no-build":              `dotnet: dotnet test --no-build --logger "junit;LogFilePath=$PWD/reports/{assembly}.xml;MethodFormat=Class"`,
	} {
		p, ok := ForCommand(line, scripts)
		got := ""
		if ok {
			got = p.Runner + ": " + p.Command
		}
		if got != want {
			t.Errorf("%s\n got %q\nwant %q", line, got, want)
		}
		if ok && p.JUnit == "" {
			t.Errorf("%s: no pattern for the reports", line)
		}
	}
}

// A muted failure must not hide that other tests did not run.
func TestForCommandThatStopsEarly(t *testing.T) {
	scripts := map[string]string{"test": "jest --bail", "unit": "vitest run"}
	for line, early := range map[string]bool{
		"pytest -x":                                      true,
		"pytest -xvs tests":                              true,
		"pytest --maxfail=2":                             true,
		"pytest --cov --cov-fail-under=80":               true,
		"pytest --exitfirst | tee x":                     true,
		"go test -failfast ./...":                        true,
		"npx jest --bail=1":                              true,
		"npm test":                                       true,
		"npm run unit -- --bail 1":                       true,
		"npx vitest run --coverage.thresholds.lines=80":  true,
		"npx playwright test -x":                         true,
		"npx playwright test --max-failures=3":           true,
		"bundle exec rspec --fail-fast":                  true,
		"dotnet test /p:Threshold=80":                    true,
		"npx cypress run --auto-cancel-after-failures 1": true,
		"pytest -v --cov tests/x":                        false,
		"go test -x ./...":                               false,
		"npm run unit":                                   false,
		"mvn verify --fail-fast":                         false, // its step stays as it is
	} {
		p, ok := ForCommand(line, scripts)
		if !ok || early != (p.Why != "") || early != (p.Command == "") {
			t.Errorf("%s: %+v", line, p)
		}
	}
}

func change(t *testing.T, src string) (string, []Step) {
	t.Helper()
	out, steps, used, err := Workflow([]byte(src), Options{Name: "ci", Version: "1.2.3", Server: "https://flaketrap.acme.dev"})
	if err != nil || used {
		t.Fatalf("used %v, error %v", used, err)
	}
	return string(out), steps
}

const workflow = `# The tests.
on: [push, pull_request]

jobs:
  unit:
    runs-on: ubuntu-latest
    strategy:
      matrix:
        go: ['1.25', '1.26']   # both
    steps:
      - uses: actions/checkout@v4

      # Fast ones first.
      - name: Test
        working-directory: api
        env: {CGO_ENABLED: 1}
        run: go test ./...
        timeout-minutes: 5

      - run: echo done
  e2e:
    runs-on: ubuntu-latest
    steps:
      - run: |
          npm ci
          npx playwright test

      - run: echo done
`

func TestWorkflow(t *testing.T) {
	want := strings.NewReplacer(`        working-directory: api
        env: {CGO_ENABLED: 1}
        run: go test ./...
`, `        env: {CGO_ENABLED: 1}
        uses: invincible2511/flaketrap@v1.2.3
        with:
          suite: ci-unit
          variant: ${{ matrix.go }}
          working-directory: api
          junit: reports/*.xml
          command: |
            set -e
            `+goInstall+`
            "$RUNNER_TEMP/gotestsum" --junitfile reports/unit.xml -- ./...
          server-url: https://flaketrap.acme.dev
          token: ${{ secrets.FLAKETRAP_TOKEN }}
`, `      - run: |
          npm ci
          npx playwright test
`, `      - uses: invincible2511/flaketrap@v1.2.3
        with:
          suite: ci-e2e
          junit: reports/*.xml
          command: |
            set -e
            npm ci
            npx playwright test
          server-url: https://flaketrap.acme.dev
          token: ${{ secrets.FLAKETRAP_TOKEN }}
`).Replace(workflow)
	got, steps := change(t, workflow)
	if got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
	if len(steps) != 2 || steps[0].Line != 17 || steps[1].Line != 24 || steps[0].Reason+steps[1].Reason != "" || steps[0].CanComment {
		t.Errorf("steps %+v", steps)
	}
	crlf, _ := change(t, strings.ReplaceAll(workflow, "\n", "\r\n"))
	if crlf != strings.ReplaceAll(want, "\n", "\r\n") {
		t.Errorf("with the line endings of Windows:\n%q", crlf)
	}
	if _, steps, used, err := Workflow([]byte(got), Options{Name: "ci", Version: "1.2.3"}); err != nil || !used || len(steps) != 0 {
		t.Errorf("a second time: %v, used %v, error %v", steps, used, err)
	}
}

func TestWorkflowLeavesSteps(t *testing.T) {
	job := func(keys, step string) string {
		return "on: push\njobs:\n  test:\n" + keys + "    steps:\n" + step
	}
	const linux = "    runs-on: ubuntu-latest\n"
	for _, tc := range []struct{ name, src, reason string }{
		{"several commands", job(linux, "      - run: |\n          go test ./a\n          go test ./b\n"), "several test commands"},
		{"cd", job(linux, "      - run: |\n          cd web\n          pytest\n"), "changes the directory"},
		{"pipe", job(linux, "      - run: go test ./... | tee out\n"), partOfMore},
		{"continued line", job(linux, "      - run: |\n          xvfb-run \\\n          npx cypress run\n"), partOfMore},
		{"shell", job(linux, "      - run: pytest\n        shell: python\n"), "shell python"},
		{"shell of the job", job(linux+"    defaults:\n      run:\n        shell: pwsh\n", "      - run: pytest\n"), "shell pwsh"},
		{"PowerShell", job("    runs-on: windows-latest\n", "      - run: |\n          $env:A = 1\n          pytest\n"), "PowerShell"},
		{"PowerShell in a matrix", job("    strategy: {matrix: {os: [ubuntu-latest, windows-latest]}}\n    runs-on: ${{ matrix.os }}\n", "      - run: dotnet test\n"), "PowerShell"},
		{"container", job(linux+"    container: golang:1.26\n", "      - run: go test ./...\n"), "container"},
		{"outputs", job(linux, "      - id: t\n        run: |\n          echo a=b >> $GITHUB_OUTPUT\n          go test ./...\n"), "outputs"},
		{"braces", job(linux, "      - {run: pytest}\n"), "braces"},
		{"comment", job(linux, "      - run: pytest # all\n"), "cannot change"},
		{"two lines", job(linux, "      - run: pytest\n          -q\n"), "cannot change"},
		{"report option and pipe", job(linux, "      - run: pytest --junitxml=r.xml; coverage report\n"), partOfMore},
		{"no option needed, and pipe", job(linux, "      - run: npx playwright test | tee out\n        shell: bash\n"), partOfMore},
		{"command after the tests", job(linux, "      - run: |\n          pytest\n\n          ./integration.sh\n"), "commands follow the tests"},
		{"loop", job(linux, "      - run: |\n          for d in a b; do\n            pytest $d\n          done\n"), "commands follow the tests"},
		{"heredoc", job(linux, "      - run: |\n          cat >run.sh <<X\n          pytest\n          X\n"), "commands follow the tests"},
		{"token", job(linux, "      - run: go test ./...\n        env:\n          GITHUB_TOKEN: ${{ secrets.GITHUB_TOKEN }}\n"), "GitHub token"},
		{"token of the job", job(linux+"    env: {GH_TOKEN: x}\n", "      - run: go test ./...\n"), "GitHub token"},
		{"computed matrix", job(linux+"    strategy:\n      matrix: ${{ fromJSON(needs.a.outputs.m) }}\n", "      - run: pytest\n"), "its matrix"},
		{"computed axis", job(linux+"    strategy:\n      matrix:\n        os: ${{ fromJSON(needs.a.outputs.m) }}\n", "      - run: pytest\n"), "its matrix"},
		{"Maven in a loop", job(linux, "      - run: |\n          for d in a b; do\n            mvn -f $d test\n          done\n"), "in a loop"},
		{"stops early", job(linux, "      - run: |\n          pip install .\n          pytest -x\n"), "stops at the first failure"},
		{"alias", "x: &e {GH_TOKEN: a}\n" + job(linux+"    env: *e\n", "      - run: pytest\n"), "anchors"},
		{"merged alias", "x: &e {A: b}\n" + job(linux+"    env:\n      <<: *e\n", "      - run: pytest\n"), "anchors"},
		{"steps for two jobs", "jobs:\n  a:\n" + linux + "    steps: &s\n      - run: pytest\n  b:\n    runs-on: windows-latest\n    steps: *s\n", "anchors"},
		{"inputs of the caller", "on:\n  workflow_call:\n    inputs: {os: {type: string}}\njobs:\n  a:\n    runs-on: ${{ inputs.os }}\n    steps:\n      - run: pytest\n", "with inputs"},
		{"inputs in another step", "on: [workflow_call]\njobs:\n  a:\n" + linux + "    steps:\n      - uses: actions/setup-python@v6\n        with: {python-version: '${{ inputs.py }}'}\n      - run: pytest\n", "with inputs"},
		{"shell first", job(linux, "      - shell: bash\n        run: pytest\n"), "cannot change"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, steps := change(t, tc.src)
			if got != tc.src {
				t.Errorf("changed to\n%s", got)
			}
			if len(steps) != 1 || !strings.Contains(steps[0].Reason, tc.reason) {
				t.Errorf("steps %+v, want the reason %q", steps, tc.reason)
			}
		})
	}
	got, _ := change(t, job("    runs-on: windows-latest\n", "      - run: go test ./...\n"))
	if !strings.Contains(got, `"$RUNNER_TEMP/gotestsum" --junitfile`) {
		t.Errorf("a plain command on Windows was not changed:\n%s", got)
	}
}

// These steps do more than run tests, so nothing about them may change.
func TestWorkflowUploadsAfterBuildTools(t *testing.T) {
	const src = `jobs:
  build:
    runs-on: windows-latest
    env: {GITHUB_TOKEN: x}
    steps:
      # Builds all.
      - name: Build
        run: mvn -B verify ${{ matrix.args || '' }} | tee build.log
        working-directory: app

      # Then this.
      - run: echo done
  last:
    runs-on: ubuntu-latest
    steps:
      - run: |
          ./gradlew check
          ./gradlew --stop
`
	const with = `        if: ${{ !cancelled() && github.event.pull_request.head.repo.fork != true }}
        continue-on-error: true
        with:
          suite: ci-NAME
          junit: 'GLOB'
          server-url: https://flaketrap.acme.dev
          token: ${{ secrets.FLAKETRAP_TOKEN }}
`
	upload := func(name, dir, glob string) string {
		return "      - uses: invincible2511/flaketrap@v1.2.3\n" +
			strings.NewReplacer("NAME\n", name+"\n"+dir, "GLOB", glob).Replace(with)
	}
	want := strings.Replace(src, "        working-directory: app\n", "        working-directory: app\n"+
		upload("build", "          working-directory: app\n", "**/target/surefire-reports/TEST-*.xml"), 1) +
		upload("last", "", "**/build/test-results/**/TEST-*.xml")
	got, steps := change(t, src)
	if got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
	if len(steps) != 2 || !steps[0].Upload || steps[0].Reason+steps[1].Reason != "" {
		t.Errorf("steps %+v", steps)
	}
	crlf, _ := change(t, strings.ReplaceAll(src, "\n", "\r\n"))
	if crlf != strings.ReplaceAll(want, "\n", "\r\n") {
		t.Errorf("with the line endings of Windows:\n%q", crlf)
	}
	out, steps, _, err := Workflow([]byte(src), Options{Name: "ci", Version: "1.2.3"})
	if err != nil || string(out) != src || !strings.Contains(steps[0].Reason, "-server") {
		t.Errorf("without a server: %+v, %v", steps, err)
	}
}

func TestWorkflowUploadsOncePerJob(t *testing.T) {
	got, steps := change(t, `on:
  workflow_dispatch:
    inputs: {args: {type: string}}
jobs:
  a:
    runs-on: ubuntu-latest
    steps:
      - run: mvn -B test ${{ inputs.args }}
      - run: mvn -B verify -Pit
      - run: go test ./...
      - run: ./gradlew test
  b:
    runs-on: ubuntu-latest
    steps:
      - run: mvn -B test
`)
	var lines []int
	for _, s := range steps {
		if lines = append(lines, s.Line); s.Reason != "" {
			t.Errorf("%+v", s)
		}
	}
	if !slices.Equal(lines, []int{9, 10, 11, 15}) {
		t.Errorf("lines %v", lines)
	}
	second, upload, tests := strings.Index(got, "-Pit"), strings.Index(got, "surefire-reports"), strings.Index(got, "gotestsum")
	if strings.Count(got, "surefire-reports") != 2 || second > upload || upload > tests {
		t.Errorf("got\n%s", got)
	}
}

func TestVariants(t *testing.T) {
	for matrix, want := range map[string]string{
		"{os: [a, b], go: ['1', '2']}":                             "${{ matrix.os }}-${{ matrix.go }}",
		"{os: [a, b], exclude: [{os: a}]}":                         "${{ matrix.os }}",
		"{include: [{os: a, py: '3.9'}, {os: a, py: '3.13'}]}":     "${{ matrix.os }}-${{ matrix.py }}",
		"{os: [a], include: [{os: mac, db: x}, {os: mac, db: y}]}": "${{ matrix.os }}-${{ matrix.db }}",
		"{cfg: [{name: a, n: 1}, {name: b}]}":                      "${{ matrix.cfg.name }}-${{ matrix.cfg.n }}",
		"{cfg: [{a: {b: c}}]}":                                     "-",
		"{cfg: [[a, b]]}":                                          "-",
		"{include: '${{ fromJSON(x) }}', os: [a]}":                 "-",
		"{'a b': [c]}":                                             "-",
	} {
		got, steps := change(t, "jobs:\n  a:\n    strategy:\n      matrix: "+matrix+"\n    steps:\n      - run: pytest\n")
		if want == "-" {
			if !strings.Contains(steps[0].Reason, "its matrix") {
				t.Errorf("%s: %+v", matrix, steps)
			}
		} else if !strings.Contains(got, "variant: "+want+"\n") {
			t.Errorf("%s:\n%s", matrix, got)
		}
	}
}

func TestSuiteNames(t *testing.T) {
	_, steps := change(t, `jobs:
  a:
    steps:
      - run: pytest a
      - run: pytest b
      - run: npx vitest
  b:
    steps:
      - run: pytest
`)
	var got []string
	for _, s := range steps {
		got = append(got, s.Suite)
	}
	if want := "ci-a-pytest ci-a-pytest-2 ci-a-vitest ci-b"; strings.Join(got, " ") != want {
		t.Errorf("got %v, want %s", got, want)
	}
	if _, steps = change(t, "jobs:\n  ci:\n    steps:\n      - run: pytest\n  ci-e2e:\n    steps:\n      - run: npm ci\n      - run: make test\n      - run: npx cypress run\n"); len(steps) != 3 ||
		steps[0].Suite != "ci" || steps[1].Runner+steps[1].Suite != "" || steps[1].Command != "make test" || steps[2].Suite != "ci-e2e" {
		t.Errorf("jobs with the name of the workflow: %+v", steps)
	}
	if _, steps = change(t, "jobs: {}\n"); len(steps) != 0 {
		t.Errorf("no jobs: %v", steps)
	}
	if _, steps = change(t, ""); len(steps) != 0 {
		t.Errorf("empty file: %v", steps)
	}
	if _, steps = change(t, "jobs:\n  a:\n    steps:\n      - run: pytest\n"); len(steps) != 1 || steps[0].Suite != "ci" {
		t.Errorf("one step: %+v", steps)
	}
}

func TestCommands(t *testing.T) {
	steps, err := Commands([]byte("unit:\n  script:\n    - npm ci\n    - npm test\n    - |\n      make\n      go test ./... | tee x\n"), map[string]string{"test": "vitest run"})
	if err != nil || len(steps) != 2 || steps[0].Line != 4 || !strings.HasPrefix(steps[0].Command, "npm test -- --reporter=default") ||
		steps[1].Line != 7 || steps[1].Reason == "" {
		t.Errorf("%+v, error %v", steps, err)
	}
}

func TestDiff(t *testing.T) {
	a := "1\n2\n3\n4\n5\n6\n7\n8\n9\n10\n11\n12\n13\n14\n"
	b := strings.NewReplacer("5\n6", "five\n6", "13\n", "").Replace(a)
	want := "  2\n  3\n  4\n- 5\n+ five\n  6\n  7\n  8\n...\n  10\n  11\n  12\n- 13\n  14\n"
	if got := Diff([]byte(a), []byte(b)); strings.TrimSpace(got) != strings.TrimSpace(want) {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
	if got := Diff([]byte(a), []byte(a)); got != "" {
		t.Errorf("no change: %q", got)
	}
}

// Every workflow of this repository goes through, whatever is in it.
func FuzzWorkflow(f *testing.F) {
	f.Add(workflow)
	files, _ := filepath.Glob("../../.github/workflows/*.yml")
	if len(files) == 0 {
		f.Fatal("no workflows")
	}
	for _, file := range files {
		b, err := os.ReadFile(file)
		if err != nil {
			f.Fatal(err)
		}
		f.Add(strings.ReplaceAll(string(b), "uses: ./", "uses: x/"))
	}
	f.Fuzz(func(t *testing.T, src string) {
		out, _, _, err := Workflow([]byte(src), Options{Name: "ci", Version: "1.2.3", Server: "https://a.dev"})
		if err != nil {
			return
		}
		var v any
		if yaml.Unmarshal([]byte(src), &v) == nil && yaml.Unmarshal(out, &v) != nil {
			t.Errorf("not valid any more:\n%s", out)
		}
		Diff([]byte(src), out)
	})
}
