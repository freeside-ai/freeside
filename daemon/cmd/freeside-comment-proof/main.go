package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"strings"

	"github.com/freeside-ai/freeside/daemon/internal/gocomment"
	"github.com/freeside-ai/freeside/daemon/internal/procbound"
)

func main() {
	os.Exit(run(os.Args[1:], "", os.Environ(), os.Stdout, os.Stderr))
}

type change struct {
	status string
	path   string
}

type repository struct {
	dir string
	env []string
}

func run(args []string, dir string, env []string, stdout, stderr io.Writer) int {
	if len(args) < 2 {
		_, _ = fmt.Fprintln(stderr, "usage: freeside-comment-proof <base> <head> [<path>...]")
		return 2
	}
	base, head, paths := args[0], args[1], args[2:]
	repo := repository{dir: dir, env: env}
	changes, err := repo.changes(base, head, paths)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "freeside-comment-proof:", err)
		return 2
	}
	if len(changes) == 0 {
		_, _ = fmt.Fprintln(stderr, "freeside-comment-proof: no changed files to compare")
		return 2
	}
	differ := 0
	for _, c := range changes {
		reason, err := repo.check(base, head, c)
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "freeside-comment-proof: %s: %v\n", c.path, err)
			return 2
		}
		if reason != "" {
			differ++
			_, _ = fmt.Fprintf(stdout, "%s: %s\n", c.path, reason)
		}
	}
	_, _ = fmt.Fprintf(stdout, "%d files compared, %d differ\n", len(changes), differ)
	if differ > 0 {
		return 1
	}
	return 0
}

func (r repository) changes(base, head string, paths []string) ([]change, error) {
	args := append([]string{"diff", "--name-status", "-z", "--no-renames", base, head, "--"}, paths...)
	out, err := r.git(args...)
	if err != nil {
		return nil, err
	}
	fields := strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00")
	if len(fields) == 1 && fields[0] == "" {
		return nil, nil
	}
	if len(fields)%2 != 0 {
		return nil, fmt.Errorf("unexpected git diff output %q", out)
	}
	changes := make([]change, 0, len(fields)/2)
	for i := 0; i < len(fields); i += 2 {
		changes = append(changes, change{status: fields[i], path: fields[i+1]})
	}
	return changes, nil
}

func (r repository) check(base, head string, c change) (string, error) {
	switch {
	case c.status == "A":
		return "added", nil
	case c.status == "D":
		return "deleted", nil
	case c.status != "M":
		return "changed with status " + c.status, nil
	case path.Ext(c.path) != ".go":
		return "not a Go file", nil
	}
	baseSrc, err := r.git("cat-file", "blob", base+":"+c.path)
	if err != nil {
		return "", err
	}
	headSrc, err := r.git("cat-file", "blob", head+":"+c.path)
	if err != nil {
		return "", err
	}
	if err := gocomment.Compare(c.path, baseSrc, headSrc); err != nil {
		return err.Error(), nil
	}
	return "", nil
}

func (r repository) git(args ...string) ([]byte, error) {
	cmd := exec.CommandContext(context.Background(), "git", args...) //nolint:gosec // G204: git with the caller's revisions and pathspecs, no shell
	cmd.Dir = r.dir
	cmd.Env = r.env
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := procbound.Run(cmd, procbound.DefaultWaitDelay); err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return nil, fmt.Errorf("git %s: %s", strings.Join(args, " "), strings.TrimSpace(stderr.String()))
		}
		return nil, err
	}
	return stdout.Bytes(), nil
}
