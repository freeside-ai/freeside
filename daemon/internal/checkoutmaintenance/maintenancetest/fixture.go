package maintenancetest

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	cm "github.com/freeside-ai/freeside/daemon/internal/checkoutmaintenance"
	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/execfixture"
	"github.com/freeside-ai/freeside/daemon/internal/gitenv"
	"github.com/freeside-ai/freeside/daemon/internal/procbound"
)

type Fixture struct {
	cm.Binding
	Proof             cm.Proof
	Old, Head, Target string
	Bundle            []byte
	Busy              atomic.Bool
	Check             func() error
}

func Must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func (f *Fixture) Git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", append([]string{"-c", "user.name=fixture", "-c", "user.email=fixture@example.invalid", "-c", "core.hooksPath=/dev/null"}, args...)...) //nolint:gosec // G204: test-owned git fixtures and arguments
	cmd.Dir = filepath.Join(f.Root, dir)
	cmd.Env = append(gitenv.Scrubbed(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null")
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := procbound.Run(cmd, procbound.DefaultWaitDelay); err != nil {
		t.Fatalf("git %s: %v: %s", args, err, out.String())
	}
	return strings.TrimSpace(out.String())
}

func (f *Fixture) Write(t *testing.T, name, body string) {
	t.Helper()
	Must(t, os.WriteFile(filepath.Join(f.Root, name), []byte(body), 0o600))
}

func New(t *testing.T, reg domain.MaintenanceRegistration, local bool) *Fixture {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	Must(t, err)
	f := &Fixture{Binding: cm.Binding{Registration: reg, Root: root, Clone: "repo", Tree: "tree", Admin: "tree"}}
	f.Proof = cm.Proof{Registration: reg, Account: "run", UID: 501, Exclusive: true, Unreused: true}
	f.Git(t, ".", "init", "--template=", "-b", "idle", "repo")
	f.Write(t, "repo/file", "base")
	f.Write(t, "repo/empty", "")
	f.Write(t, "repo/.gitignore", "ignored\n")
	execfixture.Write(t, root+"/repo/tool", []byte("#!/bin/sh\nexit 0\n"), 0o700)
	f.Git(t, "repo", "add", ".")
	f.Git(t, "repo", "commit", "-m", "base")
	f.Old = f.Git(t, "repo", "rev-parse", "HEAD")
	f.Git(t, "repo", "branch", "main")
	if local {
		Must(t, os.Rename(root+"/repo", root+"/source"))
	} else {
		Must(t, os.CopyFS(root+"/source", os.DirFS(root+"/repo")))
	}
	f.Write(t, "source/file", "merged")
	f.Git(t, "source", "commit", "-am", "merged")
	f.Target = f.Git(t, "source", "rev-parse", "HEAD")
	f.Git(t, "source", "bundle", "create", "../update.bundle", "refs/heads/idle", "^"+f.Old)
	f.Bundle, err = os.ReadFile(filepath.Join(root, "update.bundle"))
	Must(t, err)
	if local {
		Must(t, os.CopyFS(root+"/repo", os.DirFS(root+"/source")))
	}
	f.Git(t, "repo", "switch", "-c", "change")
	f.Write(t, "repo/file", "topic")
	f.Git(t, "repo", "commit", "-am", "topic")
	f.Head = f.Git(t, "repo", "rev-parse", "HEAD")
	f.Git(t, "repo", "switch", "idle")
	f.Git(t, "repo", "worktree", "add", "../tree", "change")
	stat := func(name string) os.FileInfo {
		info, err := os.Lstat(filepath.Join(root, name))
		Must(t, err)
		return info
	}
	f.RootID, f.CloneID, f.CommonID, f.TreeID, f.AdminID = stat("."), stat("repo"), stat("repo/.git"), stat("tree"), stat("repo/.git/worktrees/tree")
	return f
}

func (f *Fixture) Executor() cm.Executor {
	return cm.Executor{Acquire: func(_ context.Context, r domain.MaintenanceRegistration, a *domain.MaintenanceApply) (*cm.Lease, error) {
		if f.Busy.Swap(true) {
			return nil, domain.ErrAutomationDenied
		}
		return &cm.Lease{Binding: f.Binding, Release: func() { f.Busy.Store(false) }, Check: func() (cm.Proof, error) {
			if f.Check != nil {
				if err := f.Check(); err != nil {
					return cm.Proof{}, err
				}
			}
			return f.Proof, nil
		}}, nil
	}}
}

func Bundle(old string, data []byte) *domain.MaintenanceBundle {
	return &domain.MaintenanceBundle{Bytes: int64(len(data)), Digest: domain.Digest(contentaddr.Sum(data)), Prerequisites: []string{old}}
}
