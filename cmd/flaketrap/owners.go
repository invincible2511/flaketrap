package main

import (
	"context"
	"slices"
	"strings"

	"github.com/invincible2511/flaketrap/internal/junit"
	"github.com/invincible2511/flaketrap/internal/owners"
	"github.com/invincible2511/flaketrap/internal/source"
)

// testOwners returns who owns the tests that failed an attempt, by key,
// according to the CODEOWNERS file around the current directory. A test that
// nobody owns gets "", and one whose file is not clear is left out.
func (a *app) testOwners(ctx context.Context, results func() []junit.Result) map[string]string {
	root, err := gitRoot(ctx)
	if err != nil {
		return nil
	}
	rules, err := owners.Load(root, a.getenv("GITLAB_CI") != "")
	if err != nil {
		a.log.Warn("could not read the owners of the tests", "err", err)
		return nil
	}
	if rules == nil {
		return nil
	}
	failed := slices.DeleteFunc(slices.Clone(results()), func(r junit.Result) bool { return r.FailedAttempts == 0 })
	if len(failed) == 0 {
		return nil
	}
	co, err := checkout(ctx)
	if err != nil {
		a.log.Warn("could not read the owners of the tests", "err", err)
		return nil
	}
	loc := source.NewLocator(co)
	out := map[string]string{}
	for _, r := range failed {
		files := loc.TestFiles(r.File, r.Classname, r.Name)
		if len(files) == 0 {
			continue
		}
		owner := strings.Join(rules.Of(files[0]), " ")
		if !slices.ContainsFunc(files[1:], func(f string) bool { return strings.Join(rules.Of(f), " ") != owner }) {
			out[r.Key] = owner
		}
	}
	return out
}
