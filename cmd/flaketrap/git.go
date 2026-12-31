package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/invincible2511/flaketrap/internal/api"
	"github.com/invincible2511/flaketrap/internal/junit"
	"github.com/invincible2511/flaketrap/internal/source"
)

// git runs a command that only reads the local clone.
func git(ctx context.Context, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	// In container jobs the checkout often belongs to another user, which git
	// refuses because its settings can start programs. The commands used here
	// start none but the file system monitor.
	cmd := exec.CommandContext(ctx, "git", append([]string{"-c", "safe.directory=*", "-c", "core.fsmonitor=false"}, args...)...)
	// A partial clone would download what is missing.
	cmd.Env = append(os.Environ(), "GIT_NO_LAZY_FETCH=1", "GIT_ALLOW_PROTOCOL=none")
	cmd.WaitDelay = time.Second
	out, err := cmd.Output()
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return "", fmt.Errorf("git %s: %s", args[0], strings.TrimSpace(string(ee.Stderr)))
	}
	return string(out), err
}

var commitID = regexp.MustCompile(`^[0-9a-f]{7,64}$`)

// gitTree returns the tree of commit sha, or "" if the current directory is
// not a clone that has it. It asks for sha instead of HEAD, because the
// directory can belong to other code than the reports.
func gitTree(ctx context.Context, sha string) string {
	if !commitID.MatchString(sha) {
		return ""
	}
	out, err := git(ctx, "cat-file", "commit", sha)
	if err != nil {
		return ""
	}
	line, _, _ := strings.Cut(out, "\n")
	tree, ok := strings.CutPrefix(line, "tree ")
	if !ok || !api.ValidTree(tree) {
		return ""
	}
	return tree
}

// localCommit returns the commit and branch of the working tree around the
// current directory, or nothing if it has changes: two versions of the code
// must not pass for one commit. reports of earlier runs do not count, if git
// does not know them.
func localCommit(ctx context.Context, reports map[string]fileState) (sha, branch string) {
	root, err := gitRoot(ctx)
	if err != nil {
		return "", ""
	}
	// The clone around the directory can be another project that ignores it.
	if own, err := git(ctx, "ls-files", "-z", "--", "."); err != nil || own == "" {
		return "", ""
	}
	var known []os.FileInfo
	isReport := func(name string) bool {
		if known == nil {
			for r := range reports {
				if info, err := os.Stat(r); err == nil {
					known = append(known, info)
				}
			}
		}
		name = filepath.Join(root, filepath.FromSlash(name))
		info, err := os.Stat(name)
		if err != nil || !slices.ContainsFunc(known, func(k os.FileInfo) bool { return os.SameFile(k, info) }) {
			return false
		}
		// The pattern can match other files, such as a pom.xml.
		f, err := os.Open(name)
		if err != nil {
			return false
		}
		defer f.Close()
		return junit.IsReport(f)
	}
	// Status can start the filters that the settings name, so here git does
	// check who owns the directory.
	out, err := git(ctx, "-c", "safe.directory=", "--no-optional-locks", "status", "--porcelain", "-z", "--untracked-files=all")
	if err != nil {
		return "", ""
	}
	for entry := range strings.SplitSeq(strings.TrimSuffix(out, "\x00"), "\x00") {
		if name, untracked := strings.CutPrefix(entry, "?? "); entry != "" && (!untracked || !isReport(name)) {
			return "", ""
		}
	}
	if sha, err = git(ctx, "rev-parse", "HEAD"); err != nil {
		return "", ""
	}
	// This fails when no branch is checked out.
	branch, _ = git(ctx, "symbolic-ref", "--short", "HEAD")
	return strings.TrimSpace(sha), strings.TrimSpace(branch)
}

// gitRoot returns the top directory of the working tree around the current
// directory.
func gitRoot(ctx context.Context) (string, error) {
	out, err := git(ctx, "rev-parse", "--show-toplevel")
	return strings.TrimRight(out, "\r\n"), err
}

// checkout lists the git working tree around the current directory.
func checkout(ctx context.Context) (source.Checkout, error) {
	var co source.Checkout
	root, err := gitRoot(ctx)
	if err != nil {
		return co, err
	}
	dir, err := git(ctx, "rev-parse", "--show-prefix")
	if err != nil {
		return co, err
	}
	files, err := git(ctx, "ls-files", "-z", "--full-name", ":/")
	if err != nil {
		return co, err
	}
	co.Root, co.Dir = root, strings.TrimRight(dir, "\r\n")
	co.Files = strings.Split(strings.TrimSuffix(files, "\x00"), "\x00")
	return co, nil
}
