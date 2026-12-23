package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/daemonlock"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

type checkDatabaseFixture struct {
	dbPath, stateDir string
}

func newCheckDatabaseFixture(t *testing.T) checkDatabaseFixture {
	t.Helper()
	stateDir := filepath.Join(t.TempDir(), "daemon")
	if err := os.Mkdir(stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	return checkDatabaseFixture{dbPath: filepath.Join(stateDir, "freeside.db"), stateDir: stateDir}
}

func (f checkDatabaseFixture) args() []string {
	return []string{"-environment", "ephemeral", "-db", f.dbPath, "-state-dir", f.stateDir}
}

func (f checkDatabaseFixture) run(t *testing.T, ctx context.Context, seams checkDatabaseSeams) (string, error) {
	t.Helper()
	var out bytes.Buffer
	err := runCheckDatabaseCommand(ctx, f.args(), &out, io.Discard, seams)
	return out.String(), err
}

func (f checkDatabaseFixture) requireNoCopy(t *testing.T) {
	t.Helper()
	if _, err := os.Lstat(filepath.Join(f.stateDir, checkDatabaseDirName)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("copy directory after the check: %v, want it removed", err)
	}
}

func writeLiveDatabaseAt(t *testing.T, path string, version int) {
	t.Helper()
	body, err := store.TemplateDatabaseAt(t.Context(), version)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestCheckDatabaseStoppedOlderSchema(t *testing.T) {
	t.Parallel()
	f := newCheckDatabaseFixture(t)
	head, err := store.CurrentSchemaVersion()
	if err != nil {
		t.Fatal(err)
	}
	writeLiveDatabaseAt(t, f.dbPath, head-1)
	before, err := os.ReadFile(f.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	out, err := f.run(t, t.Context(), checkDatabaseSeams{})
	if err != nil {
		t.Fatalf("check-database: %v", err)
	}
	want := fmt.Sprintf("database check passed: schema %d to %d, ", head-1, head)
	if !strings.HasPrefix(out, want) || !strings.Contains(out, "tables not walked") {
		t.Fatalf("output = %q, want a pass from %d to %d", out, head-1, head)
	}
	after, err := os.ReadFile(f.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Fatal("the check changed the live database")
	}
	f.requireNoCopy(t)
	if _, err := os.Lstat(f.dbPath + ".daemon.lock"); err != nil {
		t.Fatalf("daemon lock file: %v", err)
	}
}

func TestCheckDatabaseThroughRunningDaemon(t *testing.T) {
	t.Parallel()
	f := newCheckDatabaseFixture(t)
	seedTemplateStore(t, f.dbPath)
	h, err := run(t.Context(), nil, config{Environment: environmentEphemeral, DBPath: f.dbPath, ListenAddr: "127.0.0.1:0"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := h.Close(); err != nil {
			t.Error(err)
		}
	})
	out, err := f.run(t, t.Context(), checkDatabaseSeams{})
	if err != nil {
		t.Fatalf("check-database through the daemon: %v", err)
	}
	if !strings.HasPrefix(out, "database check passed: ") {
		t.Fatalf("output = %q, want a pass", out)
	}
	f.requireNoCopy(t)
}

func TestCheckDatabaseRepresentativeFixture(t *testing.T) {
	t.Parallel()
	f := newCheckDatabaseFixture(t)
	seedTemplateStore(t, f.dbPath)
	h, err := run(t.Context(), nil, config{
		Environment: environmentEphemeral, DBPath: f.dbPath, ListenAddr: "127.0.0.1:0", SeedFixture: "representative",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := h.Close(); err != nil {
			t.Error(err)
		}
	})
	if out, err := f.run(t, t.Context(), checkDatabaseSeams{}); err != nil {
		t.Fatalf("check-database over the representative fixture: %v (output %q)", err, out)
	}
	f.requireNoCopy(t)
}

func TestCheckDatabaseNamesFailedMigration(t *testing.T) {
	t.Parallel()
	f := newCheckDatabaseFixture(t)
	seedTemplateStore(t, f.dbPath)
	const secret = "migration-error-sentinel"
	_, err := f.run(t, t.Context(), checkDatabaseSeams{
		open: func(context.Context, string, store.Options) (*store.Store, error) {
			return nil, &store.MigrationError{Name: "0999_example.sql", Err: errors.New(secret)}
		},
	})
	if err == nil || !strings.Contains(err.Error(), "migration 0999_example.sql failed on the copy") {
		t.Fatalf("err = %v, want the failing migration named", err)
	}
	if strings.Contains(err.Error(), secret) {
		t.Fatalf("err = %v, carries the migration's own error text", err)
	}
	f.requireNoCopy(t)
}

func TestCheckDatabaseNamesBelowBaselineRefusal(t *testing.T) {
	t.Parallel()
	f := newCheckDatabaseFixture(t)
	seedTemplateStore(t, f.dbPath)
	refusal := &store.BelowBaselineError{Database: 119, Baseline: 120}
	_, err := f.run(t, t.Context(), checkDatabaseSeams{
		open: func(context.Context, string, store.Options) (*store.Store, error) {
			return nil, refusal
		},
	})
	if err == nil || !strings.Contains(err.Error(), refusal.Error()) ||
		!strings.HasSuffix(err.Error(), "; the live database is unchanged") {
		t.Fatalf("err = %v, want the below-baseline refusal and the live database unchanged", err)
	}
	f.requireNoCopy(t)
}

func TestCheckDatabaseNamesFailedKindsOnly(t *testing.T) {
	t.Parallel()
	f := newCheckDatabaseFixture(t)
	seedTemplateStore(t, f.dbPath)
	const sentinel = "stored-row-sentinel-31d7"
	live, err := sql.Open("sqlite", "file:"+f.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := live.ExecContext(t.Context(),
		`INSERT INTO projects (project_id, repository_id, body) VALUES (?, 1, ?)`,
		"p-"+sentinel, `{"`+sentinel); err != nil {
		t.Fatal(err)
	}
	if err := live.Close(); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	err = runCheckDatabaseCommand(t.Context(), f.args(), &stdout, &stderr, checkDatabaseSeams{})
	if err == nil || !strings.Contains(err.Error(), "failed to decode on the copy: project") {
		t.Fatalf("err = %v, want the project kind named", err)
	}
	for _, text := range []string{err.Error(), stdout.String(), stderr.String()} {
		if strings.Contains(text, sentinel) {
			t.Fatalf("output carries row content: %q", text)
		}
	}
	f.requireNoCopy(t)
}

func TestCheckDatabaseRemovesStaleCopy(t *testing.T) {
	t.Parallel()
	f := newCheckDatabaseFixture(t)
	seedTemplateStore(t, f.dbPath)
	stale := filepath.Join(f.stateDir, checkDatabaseDirName)
	if err := os.Mkdir(stale, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stale, "freeside.db"), []byte("left by a killed run"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := f.run(t, t.Context(), checkDatabaseSeams{}); err != nil {
		t.Fatalf("check-database over a stale copy: %v", err)
	}
	f.requireNoCopy(t)
}

func TestCheckDatabaseCanceledAfterCopy(t *testing.T) {
	t.Parallel()
	f := newCheckDatabaseFixture(t)
	seedTemplateStore(t, f.dbPath)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var copied bool
	_, err := f.run(t, ctx, checkDatabaseSeams{
		open: func(ctx context.Context, path string, opts store.Options) (*store.Store, error) {
			info, err := os.Lstat(path)
			copied = err == nil && info.Mode().Perm() == 0o600
			cancel()
			return store.Open(ctx, path, opts)
		},
	})
	if !copied {
		t.Fatal("the check opened no owner-only copy")
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	f.requireNoCopy(t)
}

func TestCheckDatabaseRejectsBadArguments(t *testing.T) {
	t.Parallel()
	f := newCheckDatabaseFixture(t)
	cases := map[string][]string{
		"missing environment": {"-db", f.dbPath, "-state-dir", f.stateDir},
		"missing db":          {"-environment", "ephemeral", "-state-dir", f.stateDir},
		"missing state dir":   {"-environment", "ephemeral", "-db", f.dbPath},
		"unknown tier":        {"-environment", "staging", "-db", f.dbPath, "-state-dir", f.stateDir},
		"extra argument":      append(f.args(), "extra"),
	}
	for name, args := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			err := runCheckDatabaseCommand(t.Context(), args, io.Discard, io.Discard, checkDatabaseSeams{})
			if !errors.Is(err, errCheckDatabaseUsage) {
				t.Fatalf("check-database %v: err = %v, want a usage error", args, err)
			}
		})
	}
}

func TestCheckDatabaseNeedsALiveDatabase(t *testing.T) {
	t.Parallel()
	f := newCheckDatabaseFixture(t)
	if _, err := f.run(t, t.Context(), checkDatabaseSeams{}); err == nil {
		t.Fatal("check-database with no live database succeeded")
	}
	entries, err := os.ReadDir(f.stateDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("state directory holds %d entries, want none", len(entries))
	}
}

func TestCheckDatabaseContainsAPanic(t *testing.T) {
	t.Parallel()
	f := newCheckDatabaseFixture(t)
	seedTemplateStore(t, f.dbPath)
	const sentinel = "panic-sentinel-5e02"
	out, err := f.run(t, t.Context(), checkDatabaseSeams{
		open: func(context.Context, string, store.Options) (*store.Store, error) {
			panic(sentinel)
		},
	})
	if err == nil || !strings.Contains(err.Error(), "the check panicked") {
		t.Fatalf("err = %v, want the panic reported", err)
	}
	if strings.Contains(err.Error(), sentinel) || strings.Contains(out, sentinel) {
		t.Fatalf("output carries the panic value: %v %q", err, out)
	}
	f.requireNoCopy(t)
}

func TestCheckDatabaseRefusesADatabaseInsideItsCopyDirectory(t *testing.T) {
	t.Parallel()
	f := newCheckDatabaseFixture(t)
	inside := filepath.Join(f.stateDir, checkDatabaseDirName, "freeside.db")
	if err := os.Mkdir(filepath.Dir(inside), 0o700); err != nil {
		t.Fatal(err)
	}
	seedTemplateStore(t, inside)
	err := runCheckDatabaseCommand(t.Context(),
		[]string{"-environment", "ephemeral", "-db", inside, "-state-dir", f.stateDir},
		io.Discard, io.Discard, checkDatabaseSeams{})
	if !errors.Is(err, errCheckDatabaseUsage) {
		t.Fatalf("err = %v, want a usage error", err)
	}
	if _, err := os.Stat(inside); err != nil {
		t.Fatalf("the named database after the refusal: %v", err)
	}
}

func TestCheckDatabaseThroughRunningDaemonWithRelativePaths(t *testing.T) {
	f := newCheckDatabaseFixture(t)
	seedTemplateStore(t, f.dbPath)
	h, err := run(t.Context(), nil, config{Environment: environmentEphemeral, DBPath: f.dbPath, ListenAddr: "127.0.0.1:0"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := h.Close(); err != nil {
			t.Error(err)
		}
	})
	t.Chdir(f.stateDir)
	var out bytes.Buffer
	err = runCheckDatabaseCommand(t.Context(),
		[]string{"-environment", "ephemeral", "-db", "freeside.db", "-state-dir", "."},
		&out, io.Discard, checkDatabaseSeams{})
	if err != nil {
		t.Fatalf("check-database with relative paths through the daemon: %v", err)
	}
	if !strings.HasPrefix(out.String(), "database check passed: ") {
		t.Fatalf("output = %q, want a pass", out.String())
	}
	f.requireNoCopy(t)
}

func TestCheckDatabaseRefusesAnotherTiersPaths(t *testing.T) {
	t.Parallel()
	f := newCheckDatabaseFixture(t)
	seedTemplateStore(t, f.dbPath)
	err := runCheckDatabaseCommand(t.Context(),
		[]string{"-environment", "prod", "-db", f.dbPath, "-state-dir", f.stateDir},
		io.Discard, io.Discard, checkDatabaseSeams{})
	if !errors.Is(err, errCheckDatabaseUsage) {
		t.Fatalf("err = %v, want a usage error for an ephemeral path checked as prod", err)
	}
	f.requireNoCopy(t)
}

func TestCheckDatabaseReleasesTheDaemonLockAfterAStoppedCheck(t *testing.T) {
	t.Parallel()
	f := newCheckDatabaseFixture(t)
	seedTemplateStore(t, f.dbPath)
	if _, err := f.run(t, t.Context(), checkDatabaseSeams{}); err != nil {
		t.Fatalf("check-database: %v", err)
	}
	lock, err := daemonlock.Acquire(f.dbPath)
	if err != nil {
		t.Fatalf("daemon lock after the check: %v", err)
	}
	if err := lock.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestRemoveCheckDatabaseDirReportsACopyItCannotRemove(t *testing.T) {
	t.Parallel()
	notADirectory := filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(notADirectory, []byte("file"), 0o600); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(notADirectory, checkDatabaseDirName)
	err := removeCheckDatabaseDir(dir)
	if err == nil || !strings.Contains(err.Error(), dir) {
		t.Fatalf("removeCheckDatabaseDir = %v, want the unremovable copy reported by path", err)
	}
}

func approvableDigest(err error) domain.Digest {
	const flag = "-review-config-digest "
	_, rest, _ := strings.Cut(err.Error(), flag)
	digest, _, _ := strings.Cut(rest, ",")
	return domain.Digest(digest)
}

func (f cordonedInstallation) checkDatabase(t *testing.T, extra ...string) (string, string, error) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	args := append([]string{"-environment", "ephemeral", "-db", f.prod.dbPath, "-state-dir", f.prod.appState}, extra...)
	err := runCheckDatabaseCommand(t.Context(), args, &stdout, &stderr, checkDatabaseSeams{})
	if _, statErr := os.Lstat(filepath.Join(f.prod.appState, checkDatabaseDirName)); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("copy directory after the check: %v, want it removed", statErr)
	}
	return stdout.String(), stderr.String(), err
}

func TestCheckDatabaseRequiresTheCandidateReviewerApproval(t *testing.T) {
	t.Parallel()
	const requireApproval = "-require-review-approval"
	imageOnly := func(t *testing.T, f cordonedInstallation) {
		warded := f.reviewConfiguration()
		warded.Cordon.CodexCLI, warded.Cordon.CodexCLISHA256 = "", ""
		f.approve(t, warded)
	}
	for _, tc := range []struct {
		name        string
		change      func(*testing.T, cordonedInstallation)
		want        error
		alsoApprove string
	}{
		{name: "the cordoned launch is approved"},
		{
			name: "the profile names another repository", want: errReviewRepositoryMismatch,
			change: func(t *testing.T, f cordonedInstallation) {
				f.approveRepository(t, f.reviewConfiguration(), "acme/widgets", 77)
			},
		},
		{name: "only the image reviewer is approved", change: imageOnly, want: errReviewApprovalMissing},
		{
			name: "another CLI build is approved", want: errReviewApprovalMissing,
			change: func(t *testing.T, f cordonedInstallation) {
				other := f.reviewConfiguration()
				other.Cordon.CodexCLISHA256 = strings.Repeat("3", 64)
				f.approve(t, other)
			},
		},
		{
			name: "a disabled project's profile approves the image reviewer", want: errReviewApprovalMissing,
			alsoApprove: "acme/gadgets",
			change: func(t *testing.T, f cordonedInstallation) {
				now := time.Now().UTC()
				f.write(t, func(tx *store.WriteTx) error {
					for section, value := range map[domain.ProjectSettingsSection]string{
						domain.ProjectSectionRepository: `{"repo":"acme/gadgets","repository_id":43,"base_ref":"main"}`,
						domain.ProjectSectionEnabled:    `{"enabled":false}`,
					} {
						if _, err := tx.AppendProjectSettingsRevision(t.Context(), domain.ProjectSettingsInput{
							ProjectID: "project-gadgets", Section: section, Value: json.RawMessage(value), SetBy: "cli:test",
						}, now); err != nil {
							return err
						}
					}
					return nil
				})
				warded := f.reviewConfiguration()
				warded.Cordon.CodexCLI, warded.Cordon.CodexCLISHA256 = "", ""
				f.approveRepository(t, warded, "acme/gadgets", 43)
			},
		},
		{
			name: "the agent tree does not read", want: errReviewApprovalUnchecked,
			change: func(t *testing.T, f cordonedInstallation) {
				f.settings(t, map[domain.InstanceSettingsSection]string{
					domain.InstanceSectionAgentTree: fmt.Sprintf(`{"checkout":%q,"commit":%q}`,
						filepath.Join(f.prod.root, "no-agent-tree"), strings.Repeat("d", 40)),
				}, nil)
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newCordonedInstallation(t)
			f.moveProject(t)
			f.approve(t, f.reviewConfiguration())
			if tc.change != nil {
				tc.change(t, f)
			}
			live, err := os.ReadFile(f.prod.dbPath)
			if err != nil {
				t.Fatal(err)
			}
			if out, _, err := f.checkDatabase(t); err != nil || strings.Contains(out, "reviewer") {
				t.Fatalf("the ordinary check = %q, %v; want a pass that checks no reviewer", out, err)
			}
			out, stderr, err := f.checkDatabase(t, requireApproval)
			if tc.want == nil {
				if err != nil || !strings.Contains(out, "reviewer configuration approved") {
					t.Fatalf("the reviewer check = %q, %v; want it to pass", out, err)
				}
				return
			}
			if !errors.Is(err, tc.want) || out != "" {
				t.Fatalf("the reviewer check = %q, %v; want %v", out, err, tc.want)
			}
			digest := approvableDigest(err)
			if (digest != "") != errors.Is(tc.want, errReviewApprovalMissing) {
				t.Fatalf("the refusal offers digest %q to approve: %v", digest, err)
			}
			for _, text := range []string{err.Error(), stderr} {
				if digest != "" {
					text = strings.ReplaceAll(text, string(digest), "")
				}
				for _, stored := range []string{"acme/", "sha256", f.prod.root, "codex-review", "no-agent-tree"} {
					if strings.Contains(text, stored) {
						t.Fatalf("the refusal quotes %q: %q", stored, text)
					}
				}
			}
			after, err := os.ReadFile(f.prod.dbPath)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(live, after) {
				t.Fatal("the reviewer check changed the live database")
			}
			if digest == "" {
				return
			}
			f.approveDigest(t, digest, "acme/widgets", 42)
			if tc.alsoApprove != "" {
				f.approveDigest(t, digest, tc.alsoApprove, 43)
			}
			if out, _, err := f.checkDatabase(t, requireApproval); err != nil || !strings.Contains(out, "reviewer configuration approved") {
				t.Fatalf("the reviewer check after approving the printed digest = %q, %v; want it to pass", out, err)
			}
		})
	}
}
