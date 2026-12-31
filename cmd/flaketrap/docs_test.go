package main

import (
	"bytes"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

var updateDocs = flag.Bool("update-docs", false, "rewrite the generated reference pages of the website")

const generatedNote = "<!-- Generated: go test ./cmd/flaketrap -run TestReferencePages -update-docs -->\n"

// TestReferencePages keeps the website's reference in step with the help
// texts and with action.yml.
func TestReferencePages(t *testing.T) {
	for name, page := range map[string]string{"cli.md": cliPage(t), "action.md": actionPage(t)} {
		path := filepath.Join("..", "..", "website", "src", "content", "docs", "reference", name)
		if *updateDocs {
			if err := os.WriteFile(path, []byte(page), 0o644); err != nil {
				t.Fatal(err)
			}
			continue
		}
		got, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(bytes.ReplaceAll(got, []byte("\r\n"), []byte("\n")), []byte(page)) {
			t.Errorf("%s is out of date; run: go test ./cmd/flaketrap -run TestReferencePages -update-docs", name)
		}
	}
}

func cliPage(t *testing.T) string {
	var b strings.Builder
	b.WriteString(`---
title: Command reference
description: Every flaketrap command and flag, with defaults and environment variables.
---

` + generatedNote + `
Every command prints this text with ` + "`-h`" + `. Flags can be written with one or two dashes.
`)
	for _, c := range []struct {
		name string
		args []string
	}{
		{"run", []string{"run"}},
		{"verify", []string{"verify"}},
		{"ingest", []string{"ingest"}},
		{"init", []string{"init"}},
		{"import", []string{"import", "github"}},
		{"report", []string{"report"}},
		{"quarantine", []string{"quarantine"}},
		{"doctor", []string{"doctor"}},
		{"mcp", []string{"mcp"}},
		{"analyze", []string{"analyze"}},
		{"serve", []string{"serve"}},
		{"token", []string{"token", "create"}},
		{"migrate", []string{"migrate"}},
	} {
		r := runCLI(t, nil, append(c.args, "-h")...)
		text := strings.TrimSpace(r.stdout + r.stderr)
		if !strings.HasPrefix(text, "Usage:") {
			t.Fatalf("%s -h printed %q", c.name, text)
		}
		fmt.Fprintf(&b, "\n## flaketrap %s\n\n```text\n%s\n```\n", c.name, strings.ReplaceAll(text, "\t", "    "))
	}
	return b.String()
}

// TestActionsMatch keeps the action at the repository root and the one at its
// first path, which old workflows still name, the same.
func TestActionsMatch(t *testing.T) {
	root, err := os.ReadFile(filepath.Join("..", "..", "action.yml"))
	if err != nil {
		t.Fatal(err)
	}
	old, err := os.ReadFile(filepath.Join("..", "..", "action", "action.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if want := strings.ReplaceAll(string(old), "$GITHUB_ACTION_PATH/", "$GITHUB_ACTION_PATH/action/"); string(root) != want {
		t.Error("action.yml and action/action.yml differ in more than the path of flaketrap.sh")
	}
}

func actionPage(t *testing.T) string {
	raw, err := os.ReadFile(filepath.Join("..", "..", "action.yml"))
	if err != nil {
		t.Fatal(err)
	}
	var action struct {
		Inputs, Outputs yaml.Node
	}
	if err := yaml.Unmarshal(raw, &action); err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	b.WriteString(`---
title: GitHub Action reference
description: Every input and output of the flaketrap GitHub Action, with defaults.
---

` + generatedNote + `
See [Detect flaky tests in GitHub Actions](/flaketrap/ci/github-actions/) for a complete workflow.

## Inputs

| Input | Default | Meaning |
|---|---|---|
`)
	expr := regexp.MustCompile(`^\$\{\{ (.+) \}\}$`)
	for i := 0; i < len(action.Inputs.Content); i += 2 {
		var in struct {
			Description, Default string
			Required             bool
		}
		if err := action.Inputs.Content[i+1].Decode(&in); err != nil {
			t.Fatal(err)
		}
		def := "empty"
		if in.Required {
			def = "required"
		} else if in.Default != "" {
			def = "`" + expr.ReplaceAllString(in.Default, "$1") + "`"
		}
		fmt.Fprintf(&b, "| `%s` | %s | %s |\n", action.Inputs.Content[i].Value, def, cell(in.Description))
	}
	b.WriteString("\n## Outputs\n\n| Output | Meaning |\n|---|---|\n")
	for i := 0; i < len(action.Outputs.Content); i += 2 {
		var out struct{ Description string }
		if err := action.Outputs.Content[i+1].Decode(&out); err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&b, "| `%s` | %s |\n", action.Outputs.Content[i].Value, cell(out.Description))
	}
	b.WriteString("\nThe step fails when `exit-code` is not 0.\n")
	return b.String()
}

// cell keeps globs such as reports/**/*.xml from turning into markdown.
func cell(s string) string {
	return strings.NewReplacer("|", `\|`, "*", `\*`).Replace(s)
}
