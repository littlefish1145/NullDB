// Package dena implements Double-Entry Nothingness Accounting (DENA).
//
// DENA maintains two independent nested Git repositories at runtime:
//
//	State Repository  - commits catalog metadata and transaction versions.
//	Audit Repository  - commits the hash of every State HEAD change.
//
// A rejected INSERT becomes an empty State commit (`git commit --allow-empty`)
// followed by an Audit commit recording that empty commit's hash. No row value
// ever enters a commit message, a ledger, a file, or an object. The audit
// trail therefore proves, with Git's own content-addressed history, that the
// only thing which happened was nothing. Two independent repositories confirm
// it, because one repository is never enough to trust nothing.
//
// The surrounding runtime home is itself an outer Git repository whose
// .gitignore excludes both nested repositories. It records the policy that
// they are runtime state, not source.
package dena

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"
)

// git runs a git command in dir and returns stdout. Errors include stderr,
// because an error without context is just a feeling.
func git(ctx context.Context, dir string, args ...string) (string, error) {
	return gitEnv(ctx, dir, nil, args...)
}

func gitEnv(ctx context.Context, dir string, extraEnv []string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 120*time.Second)
	defer cancel()
	full := append([]string{"-C", dir, "-c", "user.name=NullDB", "-c", "user.email=nulldb@localhost", "-c", "commit.gpgsign=false", "-c", "core.autocrlf=false"}, args...)
	cmd := exec.CommandContext(ctx, "git", full...)
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	cmd.Env = append(cmd.Env, extraEnv...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return stdout.String(), fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return stdout.String(), nil
}

func gitOK(ctx context.Context, dir string, args ...string) bool {
	_, err := git(ctx, dir, args...)
	return err == nil
}

func gitHead(ctx context.Context, dir string) (string, error) {
	out, err := git(ctx, dir, "rev-parse", "--verify", "HEAD")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(out), nil
}

func gitTree(ctx context.Context, dir, rev string) (string, error) {
	out, err := git(ctx, dir, "rev-parse", rev+"^{tree}")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(out), nil
}

// gitCommit runs git commit in dir with the given message. allowEmpty maps
// directly to --allow-empty, which is the flagship commit mode of this project.
func gitCommit(ctx context.Context, dir, message string, allowEmpty bool) error {
	args := []string{"commit", "--no-verify", "--quiet"}
	if allowEmpty {
		args = append(args, "--allow-empty")
	}
	args = append(args, "-m", message)
	_, err := git(ctx, dir, args...)
	return err
}

// gitInitRepo initializes dir as an independent repository with a deterministic
// local identity. The identity is local because NullDB does not impose its
// personality on the user's global Git configuration.
func gitInitRepo(ctx context.Context, dir, branch string) error {
	if _, err := os.Stat(dir + string(os.PathSeparator) + ".git"); err == nil {
		return nil
	}
	_, err := git(ctx, dir, "init", "--quiet", "--initial-branch="+branch)
	return err
}

func isGitRepo(dir string) bool {
	st, err := os.Stat(dir + string(os.PathSeparator) + ".git")
	return err == nil && st.IsDir()
}
