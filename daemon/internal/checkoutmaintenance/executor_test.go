package checkoutmaintenance_test

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io/fs"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"

	mt "github.com/freeside-ai/freeside/daemon/internal/checkoutmaintenance/maintenancetest"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/execfixture"
	"golang.org/x/sys/unix"
)

func fixture(t *testing.T, local bool) *mt.Fixture {
	t.Helper()
	s := domain.MaintenanceScope{Scope: domain.AutomationScope{Role: domain.MergeCleanup, Project: "project", RepositoryID: 12}, Host: domain.DaemonHostID, Name: "run", UID: 501, Action: domain.RemoveCheckout}
	return mt.New(t, domain.MaintenanceRegistration{Scope: s, Root: "root", Clone: "clone", Checkout: "checkout", Worktree: "worktree", Revision: 1}, local)
}

func request(t *testing.T, f *mt.Fixture, action domain.AutomationAction, data []byte) domain.MaintenanceApply {
	t.Helper()
	f.Registration.Scope.Action = action
	f.Proof.Registration = f.Registration
	m := &domain.MaintenanceComparison{Registration: f.Registration, HeadRef: "refs/heads/change", BaseRef: "refs/heads/main", MergeCommit: f.Target}
	digest := func(v any) domain.Digest { d, err := domain.AutomationDigest(v); mt.Must(t, err); return d }
	d := digest("proof")
	e := domain.AutomationEffect{Action: action, Occurrence: d, Head: f.Head, Maintenance: m, Host: &domain.AutomationHost{ID: domain.DaemonHostID, Checkout: f.Registration.Checkout, Account: domain.HostRunAccount{DaemonOwner: true}}}
	if action == domain.PruneLocalRef {
		e.Branch = &m.HeadRef
	}
	if action == domain.FastForwardLocalBase {
		e.Branch = &m.BaseRef
		m.Base = &domain.MaintenanceBase{Old: f.Old, Target: f.Target}
		if data != nil {
			m.Base.Bundle = mt.Bundle(f.Old, data)
		}
	}
	key, err := e.Key()
	mt.Must(t, err)
	i := domain.AutomationIntent{Obligation: key, Payload: digest(e), Grant: domain.AutomationGrantID(d), ControlRevision: 1, Epoch: 1, Fence: 1, Number: 1, Started: time.Date(2026, 12, 28, 0, 0, 0, 0, time.UTC)}
	a := domain.MaintenanceApply{Effect: e, Intent: i, Attempt: digest(i), Generation: 1}
	mt.Must(t, a.Validate())
	return a
}

func apply(t *testing.T, f *mt.Fixture, a domain.MaintenanceApply, data []byte, want domain.MaintenanceStatus) {
	t.Helper()
	got, err := f.Executor().CompareAndApply(t.Context(), a, data)
	if want == domain.MaintenancePreserved {
		if err == nil || got.Settles(a.Effect, a.Attempt) || got.Absent || got.ResultOID != "" {
			t.Fatalf("unsafe result %+v %v", got, err)
		}
		return
	}
	if err != nil || got.Status != want || !got.Settles(a.Effect, a.Attempt) || got.Settles(a.Effect, a.Intent.Payload) {
		t.Fatalf("want %s: %+v %v", want, got, err)
	}
}

func contents(t *testing.T, f *mt.Fixture, name, want string) {
	t.Helper()
	data, err := fs.ReadFile(os.DirFS(f.Root), name)
	if err != nil || string(data) != want {
		t.Fatalf("%s: %q %v", name, data, err)
	}
}

func absent(t *testing.T, f *mt.Fixture, names ...string) {
	t.Helper()
	for _, name := range names {
		if _, err := os.Lstat(f.Root + "/" + name); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("%s: %v", name, err)
		}
	}
}

const (
	admin  = "repo/.git/worktrees/tree"
	change = "repo/.git/refs/heads/change"
	base   = "repo/.git/refs/heads/main"
)

func TestOnlyRemoveProvenTreeAndSeparatelyPruneIdleBranch(t *testing.T) {
	t.Parallel()
	f := fixture(t, false)
	f.Git(t, "repo", "worktree", "add", "-b", "sibling", "../sibling")
	f.Write(t, "sibling/file", "dirty")
	f.Write(t, "tree/ignored", "build")
	f.Disposable = func(p string) bool { return p == "ignored" }
	execfixture.Write(t, f.Root+"/trip", []byte("#!/bin/sh\ntouch '"+f.Root+"/ran'\n"), 0o700)
	for _, key := range []string{"core.fsmonitor", "filter.trap.clean", "credential.helper"} {
		f.Git(t, "repo", "config", key, f.Root+"/trip")
	}
	mt.Must(t, os.MkdirAll(f.Root+"/repo/.git/info", 0o700))
	f.Write(t, "repo/.git/info/attributes", "file filter=trap\n")
	mt.Must(t, os.MkdirAll(f.Root+"/repo/.git/hooks", 0o700))
	execfixture.Write(t, f.Root+"/repo/.git/hooks/reference-transaction", []byte("#!/bin/sh\ntouch '"+f.Root+"/ran'\n"), 0o700)
	apply(t, f, request(t, f, domain.PruneLocalRef, nil), nil, domain.MaintenancePreserved)
	a := request(t, f, domain.RemoveCheckout, nil)
	apply(t, f, a, nil, domain.MaintenanceCompleted)
	absent(t, f, "tree", admin)
	contents(t, f, change, f.Head+"\n")
	apply(t, f, a, nil, domain.MaintenanceAlreadyComplete)
	a = request(t, f, domain.PruneLocalRef, nil)
	apply(t, f, a, nil, domain.MaintenanceCompleted)
	absent(t, f, change, "ran")
	apply(t, f, a, nil, domain.MaintenanceAlreadyComplete)
	contents(t, f, "sibling/file", "dirty")
	contents(t, f, "repo/.git/worktrees/sibling/HEAD", "ref: refs/heads/sibling\n")
	contents(t, f, base, f.Old+"\n")
}

func TestPreserveLocalWorkAndIdentity(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"dirty", "staged", "hidden", "untracked", "ignored", "locked", "ref lock", "unpushed", "reflog", "mode", "keep", "busy", "reused", "revision", "symlink", "replacement", "admin", "wrong link", "alternate", "symbolic", "interrupted"} {
		t.Run(name, func(t *testing.T) {
			f := fixture(t, false)
			a := request(t, f, domain.RemoveCheckout, nil)
			file, want, head := "tree/file", "topic", f.Head
			switch name {
			case "dirty", "hidden":
				if name == "hidden" {
					f.Git(t, "tree", "update-index", "--assume-unchanged", "file")
				}
				f.Write(t, file, "edit")
				want = "edit"
			case "staged":
				f.Write(t, file, "staged")
				f.Git(t, "tree", "add", "file")
				f.Write(t, file, want)
			case "untracked", "ignored":
				file, want = "tree/"+name, "user"
				f.Write(t, file, want)
			case "locked":
				f.Write(t, admin+"/locked", "locked")
			case "ref lock":
				f.Write(t, change+".lock", "lock")
			case "unpushed":
				f.Git(t, "tree", "commit", "--allow-empty", "-m", "local")
				head = f.Git(t, "tree", "rev-parse", "HEAD")
			case "reflog":
				local := f.Git(t, "tree", "commit-tree", "HEAD^{tree}", "-p", "HEAD", "-m", "unpublished")
				f.Git(t, "tree", "switch", "--detach", local)
				f.Git(t, "tree", "switch", "change")
				defer func() {
					if f.Git(t, "tree", "rev-parse", "HEAD@{1}") != local {
						t.Fatal("lost detached work")
					}
				}()
			case "mode":
				mt.Must(t, os.Chmod(f.Root+"/tree/tool", 0o610)) //nolint:gosec // G302: exercise group-only execute on a disposable tracked file
			case "busy":
				f.Busy.Store(true)
			case "keep":
				f.Proof.Keep = true
			case "reused":
				f.Proof.Unreused = false
			case "revision":
				f.Registration.Revision++
			case "symlink", "replacement":
				f.Check = func() error {
					f.Check = nil
					mt.Must(t, os.Rename(f.Root+"/tree", f.Root+"/saved"))
					if name == "symlink" {
						mt.Must(t, os.Symlink("saved", f.Root+"/tree"))
					} else {
						mt.Must(t, os.CopyFS(f.Root+"/tree", os.DirFS(f.Root+"/saved")))
					}
					return nil
				}
			case "admin":
				mt.Must(t, os.Rename(f.Root+"/"+admin, f.Root+"/saved"))
				mt.Must(t, os.CopyFS(f.Root+"/"+admin, os.DirFS(f.Root+"/saved")))
			case "wrong link":
				f.Write(t, admin+"/gitdir", f.Root+"/repo/.git\n")
			case "alternate":
				f.Write(t, "repo/.git/objects/info/alternates", f.Root+"/source/.git/objects\n")
			case "symbolic":
				head = "ref: refs/heads/main"
				f.Write(t, change, head+"\n")
			case "interrupted":
				f.Check = func() error { _, err := os.Lstat(f.Root + "/tree"); return err }
			}
			apply(t, f, a, nil, domain.MaintenancePreserved)
			if name == "interrupted" {
				absent(t, f, "tree")
				apply(t, f, a, nil, domain.MaintenancePreserved)
			} else {
				contents(t, f, file, want)
			}
			contents(t, f, admin+"/HEAD", "ref: refs/heads/change\n")
			contents(t, f, change, head+"\n")
			if name == "staged" && f.Git(t, "tree", "show", ":file") != "staged" {
				t.Fatal("lost index")
			}
		})
	}
}

func TestBaseRequiresIdleAndBothAncestors(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"local", "bundle", "occupied", "moved", "divergent", "replacement history", "missing merge", "interrupted", "late move"} {
		t.Run(name, func(t *testing.T) {
			f := fixture(t, name != "bundle" && name != "interrupted" && name != "late move")
			var data []byte
			want, oid := domain.MaintenancePreserved, f.Old
			switch name {
			case "local":
				want, oid = domain.MaintenanceCompleted, f.Target
			case "bundle":
				data, want, oid = f.Bundle, domain.MaintenanceCompleted, f.Target
			case "occupied":
				f.Git(t, "repo", "switch", "main")
			case "replacement history":
				f.Git(t, "repo", "replace", "--graft", f.Target)
				if f.Git(t, "repo", "rev-list", "--parents", "-1", f.Target) != f.Target {
					t.Fatal("replacement still has parents")
				}
			case "moved":
				oid = f.Head
				f.Write(t, base, oid+"\n")
			case "divergent":
				f.Old, oid = f.Head, f.Head
				f.Write(t, base, oid+"\n")
			case "missing merge":
				f.Target = f.Head
			case "interrupted", "late move":
				data = f.Bundle
				before := f.Git(t, "repo", "count-objects", "-v")
				f.Check = func() error {
					if before == f.Git(t, "repo", "count-objects", "-v") {
						return nil
					}
					if name == "interrupted" {
						return domain.ErrAutomationDenied
					}
					oid = f.Head
					f.Write(t, base, oid+"\n")
					return nil
				}
			}
			a := request(t, f, domain.FastForwardLocalBase, data)
			if name == "missing merge" {
				a.Effect.Maintenance.MergeCommit = strings.Repeat("a", 40)
				a.Intent.Payload, _ = domain.AutomationDigest(a.Effect)
				a.Attempt, _ = domain.AutomationDigest(a.Intent)
				mt.Must(t, a.Validate())
			}
			apply(t, f, a, data, want)
			contents(t, f, base, oid+"\n")
			contents(t, f, change, f.Head+"\n")
			contents(t, f, "tree/file", "topic")
			if want == domain.MaintenanceCompleted {
				apply(t, f, a, data, domain.MaintenanceAlreadyComplete)
				if f.Git(t, "repo", "show", "main:file") != "merged" {
					t.Fatal("missing target content")
				}
			}
		})
	}
}

func TestBundleRejectedBeforeImport(t *testing.T) {
	t.Parallel()
	f := fixture(t, false)
	before := f.Git(t, "repo", "count-objects", "-v")
	for _, name := range []string{"digest", "truncated", "corrupt", "excess", "prerequisite", "extra ref", "invalid ref", "wrong target", "missing object", "extra objects", "unrelated merge"} {
		t.Run(name, func(t *testing.T) {
			data := bytes.Clone(f.Bundle)
			idx := bytes.Index(data, []byte("PACK"))
			switch name {
			case "truncated":
				data = data[:len(data)-1]
			case "corrupt":
				data[len(data)-1] ^= 1
			case "excess":
				binary.BigEndian.PutUint32(data[idx+8:], 1<<24)
			case "prerequisite":
				data = bytes.Replace(data, []byte(f.Old), []byte(f.Head), 1)
			case "extra ref":
				data = bytes.Replace(data, []byte("\n\n"), []byte("\n"+f.Head+" refs/heads/other\n\n"), 1)
			case "invalid ref":
				data = bytes.Replace(data, []byte("refs/heads/idle"), []byte("refs/heads/../other"), 1)
			case "wrong target":
				data = bytes.Replace(data, []byte(f.Target), []byte(f.Head), 1)
			case "missing object", "extra objects":
				f.Git(t, "source", "commit", "--allow-empty", "-m", name)
				newer := f.Git(t, "source", "rev-parse", "HEAD")
				if name == "missing object" {
					data = bytes.Replace(data, []byte(f.Target), []byte(newer), 1)
				} else {
					f.Git(t, "source", "bundle", "create", "../extra.bundle", "refs/heads/idle", "^"+f.Old)
					var err error
					data, err = os.ReadFile(f.Root + "/extra.bundle")
					mt.Must(t, err)
					data = bytes.Replace(data, []byte(newer), []byte(f.Target), 1)
				}
			}
			a := request(t, f, domain.FastForwardLocalBase, data)
			if name == "unrelated merge" {
				a.Effect.Maintenance.MergeCommit = f.Head
				a.Intent.Payload, _ = domain.AutomationDigest(a.Effect)
				a.Attempt, _ = domain.AutomationDigest(a.Intent)
				mt.Must(t, a.Validate())
			}
			if name == "digest" {
				data[len(data)-1] ^= 1
			}
			apply(t, f, a, data, domain.MaintenancePreserved)
			contents(t, f, base, f.Old+"\n")
			if f.Git(t, "repo", "count-objects", "-v") != before {
				t.Fatal("imported rejected objects")
			}
		})
	}
}

func TestPruneRequiresExactUnusedRefAndCurrentProof(t *testing.T) {
	t.Parallel()
	f := fixture(t, false)
	a := request(t, f, domain.PruneLocalRef, nil)
	f.Git(t, "tree", "switch", "--detach")
	for _, name := range []string{"same name reused", "moved", "account", "UID", "revision", "active", "malformed HEAD", "sibling"} {
		t.Run(name, func(t *testing.T) {
			proof := f.Proof
			defer func() { f.Proof = proof }()
			oid := f.Head
			switch name {
			case "same name reused":
				f.Proof.Unreused = false
			case "moved":
				oid = f.Old
				f.Write(t, change, oid+"\n")
				defer f.Write(t, change, f.Head+"\n")
			case "account":
				f.Proof.Account = "other"
			case "UID":
				f.Proof.UID = 0
			case "revision":
				f.Proof.Registration.Revision++
			case "active":
				f.Proof.Exclusive = false
			case "malformed HEAD":
				f.Write(t, "repo/.git/HEAD", "ref: refs/heads/change\x00other\n")
				defer f.Write(t, "repo/.git/HEAD", "ref: refs/heads/idle\n")
			case "sibling":
				f.Git(t, "repo", "worktree", "add", "../other", "change")
			}
			apply(t, f, a, nil, domain.MaintenancePreserved)
			contents(t, f, change, oid+"\n")
		})
	}
	contents(t, f, "other/file", "topic")
}

func TestInspectMissingHeadAcrossRefDirectoryBoundaries(t *testing.T) {
	t.Parallel()
	f := fixture(t, false)
	f.Git(t, "repo", "branch", "nested/topic")
	for _, name := range []string{"nested", "change/child"} {
		p := domain.MaintenanceProbe{Registration: f.Registration, HeadRef: "refs/heads/" + name, BaseRef: "refs/heads/main", Target: f.Target}
		got, err := f.Executor().Inspect(t.Context(), p)
		if err != nil || !got.Head.Absent || got.Base.OID != f.Old || got.TargetPresent {
			t.Fatal(name, got, err)
		}
	}
}

func TestRequireCompleteGraphAndUnchangedIndex(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"intent to add", "resolve undo", "missing head blob", "missing target blob"} {
		t.Run(name, func(t *testing.T) {
			f := fixture(t, true)
			action := domain.RemoveCheckout
			switch name {
			case "resolve undo":
				f.Git(t, "tree", "read-tree", "-m", f.Old, f.Head, f.Target)
				f.Git(t, "tree", "add", "file")
				if f.Git(t, "tree", "ls-files", "--resolve-undo") == "" || f.Git(t, "tree", "diff", "--cached", "--name-only") != "" {
					t.Fatal("expected a clean index with recoverable conflict stages")
				}
			case "intent to add":
				f.Git(t, "tree", "rm", "--cached", "empty")
				f.Git(t, "tree", "add", "-N", "empty")
				if f.Git(t, "tree", "diff", "--cached", "--ita-invisible-in-index", "--name-only") != "empty" {
					t.Fatal("missing staged deletion")
				}
			case "missing head blob", "missing target blob":
				commit := f.Head
				if name == "missing target blob" {
					commit = f.Target
					action = domain.FastForwardLocalBase
				}
				id := f.Git(t, "repo", "rev-parse", commit+":file")
				mt.Must(t, os.Rename(f.Root+"/repo/.git/objects/"+id[:2]+"/"+id[2:], f.Root+"/saved-object"))
			}
			apply(t, f, request(t, f, action, nil), nil, domain.MaintenancePreserved)
			contents(t, f, base, f.Old+"\n")
			contents(t, f, "tree/file", "topic")
			contents(t, f, admin+"/HEAD", "ref: refs/heads/change\n")
		})
	}
}

func TestPreserveDataOutsideGitBlob(t *testing.T) {
	t.Parallel()
	f := fixture(t, false)
	attr := "user.extra"
	if runtime.GOOS == "darwin" {
		attr = "com.apple.ResourceFork"
	}
	path := f.Root + "/tree/file"
	mt.Must(t, unix.Setxattr(path, attr, []byte("private"), 0))
	apply(t, f, request(t, f, domain.RemoveCheckout, nil), nil, domain.MaintenancePreserved)
	var buf [16]byte
	n, err := unix.Getxattr(path, attr, buf[:])
	mt.Must(t, err)
	if string(buf[:n]) != "private" {
		t.Fatal("lost extended data")
	}
	contents(t, f, admin+"/HEAD", "ref: refs/heads/change\n")
}
