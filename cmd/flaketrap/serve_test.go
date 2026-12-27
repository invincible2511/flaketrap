package main

import (
	"strings"
	"testing"
)

func TestServeNotificationFlags(t *testing.T) {
	db := t.TempDir() + "/ft.db"
	for name, tt := range map[string]struct {
		env  map[string]string
		args []string
		want string
	}{
		"bad Slack URL":          {env: map[string]string{"FLAKETRAP_SLACK_WEBHOOK": "hooks.slack.com/s3cret"}, want: "-slack-webhook: want an http or https URL"},
		"webhook needs a secret": {args: []string{"-webhook-url", "https://example.com"}, want: "a signing secret is required"},
		"stray argument":         {args: []string{"-open-ui", "true", "-webhook-secret", "s3cret"}, want: "takes no arguments, got 3"},
		"bad public URL":         {args: []string{"-public-url", "ft.example.com"}, want: "-public-url: want an http or https URL"},
		"negative reminder":      {args: []string{"-remind-before", "-1h"}, want: "-remind-before must be between"},
		"reminder too early":     {args: []string{"-remind-before", "2000h"}, want: "-remind-before must be between"},
	} {
		t.Run(name, func(t *testing.T) {
			r := runCLI(t, tt.env, append([]string{"serve", "-db", db}, tt.args...)...)
			if r.code != 2 || !strings.Contains(r.stderr, tt.want) || strings.Contains(r.stderr, "s3cret") {
				t.Errorf("exit %d, stderr %q; want 2 and %q", r.code, r.stderr, tt.want)
			}
		})
	}
}

func TestServeHelpHidesNotificationSecrets(t *testing.T) {
	r := runCLI(t, map[string]string{"FLAKETRAP_SLACK_WEBHOOK": "https://hooks.slack.com/s3cret", "FLAKETRAP_WEBHOOK_SECRET": "s3cret", "FLAKETRAP_WEBHOOK_URL": "https://example.com/s3cret"}, "serve", "-h")
	if out := r.stdout + r.stderr; !strings.Contains(out, "slack-webhook") || strings.Contains(out, "s3cret") {
		t.Errorf("help = %q", out)
	}
}

func TestSinksFromEnv(t *testing.T) {
	a := &app{getenv: func(k string) string {
		return map[string]string{"FLAKETRAP_SLACK_WEBHOOK": "https://hooks.slack.com/x", "FLAKETRAP_WEBHOOK_SECRET": "k"}[k]
	}}
	sinks, err := a.sinks("", "https://example.com/hook", "")
	if err != nil || len(sinks) != 2 || sinks[0].Name() != "slack" || sinks[1].Name() != "webhook" {
		t.Fatalf("sinks = %v, %v", sinks, err)
	}
	a.getenv = func(string) string { return "" }
	if sinks, err := a.sinks("", "", ""); err != nil || len(sinks) != 0 {
		t.Fatalf("unset = %v, %v", sinks, err)
	}
}

func TestDatabasePasswordIsNeverPrinted(t *testing.T) {
	const u = "postgres://ft:s3cret@127.0.0.1:1/ft?sslmode=disable&password=s3cret"
	env := map[string]string{"FLAKETRAP_DB": u}
	for _, args := range [][]string{
		{"serve", "-h"}, {"ingest", "-h"}, {"report", "-h"}, {"quarantine", "list", "-h"}, {"token", "create", "-h"}, {"migrate", "-h"},
		{"migrate"}, {"report"}, {"serve"}, {"migrate", "-db", "postgres://ft:s3cret/x@db/ft"}, {"migrate", "-db", "postgres://ft:%zzs3cret@db/ft"},
	} {
		r := runCLI(t, env, args...)
		if out := r.stdout + r.stderr; out == "" || strings.Contains(out, "s3cret") {
			t.Errorf("%v printed %q", args, out)
		}
	}
	if r := runCLI(t, env, "migrate", "-h"); !strings.Contains(r.stderr, "postgres://ft@127.0.0.1:1/ft") {
		t.Errorf("help does not show the database: %q", r.stderr)
	}
}
