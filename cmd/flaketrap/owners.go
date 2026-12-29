package main

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/invincible2511/flaketrap/internal/junit"
	"github.com/invincible2511/flaketrap/internal/owners"
	"github.com/invincible2511/flaketrap/internal/source"
)

// ownersTimeout bounds the search for owners, which the build waits for.
const ownersTimeout = 10 * time.Second

// testOwners returns who owns the tests that failed an attempt, by key,
// according to the CODEOWNERS file around the current directory. A test that
// nobody owns gets "", and one whose file is not clear is left out.
func (a *app) testOwners(ctx context.Context, results func() []junit.Result) map[string]string {
	ctx, cancel := context.WithTimeout(ctx, ownersTimeout)
	defer cancel()
	// Gitea and Forgejo have a CODEOWNERS file of their own kind.
	if a.getenv("GITEA_ACTIONS") != "" || a.getenv("FORGEJO_ACTIONS") != "" {
		return nil
	}
	root, err := gitRoot(ctx)
	if err != nil {
		return nil
	}
	rules, err := owners.Load(root, a.host(ctx))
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
	byFile := map[string]string{}
	ownerOf := func(file string) string {
		o, ok := byFile[file]
		if !ok {
			o = strings.Join(rules.Of(file), " ")
			byFile[file] = o
		}
		return o
	}
	out := map[string]string{}
	for _, r := range failed {
		if ctx.Err() != nil {
			a.log.Warn("could not find the owners of the tests in time", "limit", ownersTimeout)
			return nil
		}
		files := loc.TestFiles(r.File, r.Classname, r.Name)
		if len(files) == 0 {
			continue
		}
		owner := ownerOf(files[0])
		if !slices.ContainsFunc(files[1:], func(f string) bool { return ctx.Err() != nil || ownerOf(f) != owner }) {
			out[r.Key] = owner
		}
	}
	return out
}

// host returns where the repository lives. Any CI service can build a
// repository of any host, so without the host's own CI the clone has to tell.
func (a *app) host(ctx context.Context) owners.Host {
	if a.getenv("GITHUB_ACTIONS") != "" {
		return owners.GitHub
	}
	if a.getenv("GITLAB_CI") != "" {
		return owners.GitLab
	}
	remote, err := git(ctx, "config", "--get", "remote.origin.url")
	if err != nil {
		return owners.Unknown
	}
	return remoteHost(remote)
}

// remoteHost reads the host from https://user@host/path or user@host:path.
func remoteHost(remote string) owners.Host {
	remote = strings.TrimSpace(remote)
	if _, after, ok := strings.Cut(remote, "://"); ok {
		remote = after
	}
	remote, _, _ = strings.Cut(remote, "/")
	remote = strings.ToLower(remote[strings.LastIndexByte(remote, '@')+1:])
	remote, _, _ = strings.Cut(remote, ":")
	switch {
	case strings.Contains(remote, "github"):
		return owners.GitHub
	case strings.Contains(remote, "gitlab"):
		return owners.GitLab
	}
	return owners.Unknown
}
