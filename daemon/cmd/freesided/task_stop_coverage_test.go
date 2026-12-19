package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/daemoncompose"
	"github.com/freeside-ai/freeside/daemon/internal/daemonlock"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/ward"
)

func saveCoverageTestTask(t *testing.T, dbPath string, issue int, run domain.RunID) domain.TaskID {
	t.Helper()
	ctx := t.Context()
	var id domain.TaskID
	if err := withDeputyTestStore(ctx, dbPath, func(st *store.Store) error {
		return st.Write(ctx, func(tx *store.WriteTx) error {
			task, err := tx.GetOrCreateTask(ctx, "project", domain.SpecificationSource{
				Kind:         domain.SpecificationSourceIssueSubject,
				IssueSubject: &domain.IssueSubjectRef{Repo: "owner/repo", RepositoryID: 123, IssueNumber: issue},
			})
			if err != nil {
				return err
			}
			id = task.ID
			if run == "" {
				return nil
			}
			return tx.PutRun(ctx, domain.Run{
				ID: run, ProjectID: "project", TaskID: task.ID,
				SpecDigest: "sha256:spec", PolicyDigest: "sha256:policy", Stages: []domain.Stage{},
			})
		})
	}); err != nil {
		t.Fatal(err)
	}
	return id
}

func TestDeputyTaskCoverageCoversTasksSavedAfterIt(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	for _, savedBefore := range []bool{false, true} {
		base := t.TempDir()
		home := filepath.Join(base, "home")
		stateRoot := filepath.Join(base, "root", "daemon")
		if err := os.MkdirAll(stateRoot, 0o700); err != nil {
			t.Fatal(err)
		}
		dbPath := filepath.Join(stateRoot, "freeside.db")
		seedTemplateStore(t, dbPath)
		var before domain.TaskID
		if savedBefore {
			before = saveCoverageTestTask(t, dbPath, 1, "")
		}
		if err := prepareDeputyStore(ctx, dbPath, stateRoot, home, home, "127.0.0.1:0", deputyTestNow); err != nil {
			t.Fatal(err)
		}
		recordPath := filepath.Join(stateRoot, daemoncompose.TaskRuntimeCoverageFile)
		written, err := os.ReadFile(recordPath) //nolint:gosec // G304: test-owned path
		if err != nil {
			t.Fatal(err)
		}
		var record ward.CancellationCoverage
		if err := json.Unmarshal(written, &record); err != nil {
			t.Fatal(err)
		}
		var wantUncovered []domain.TaskID
		if savedBefore {
			wantUncovered = []domain.TaskID{before}
		}
		if !slices.Equal(record.UncoveredTasks, wantUncovered) {
			t.Fatalf("savedBefore=%v: uncovered tasks %v, want %v", savedBefore, record.UncoveredTasks, wantUncovered)
		}
		lock, err := daemonlock.Acquire(dbPath)
		if err != nil {
			t.Fatalf("savedBefore=%v: lock still held: %v", savedBefore, err)
		}
		if err := lock.Close(); err != nil {
			t.Fatal(err)
		}

		after := saveCoverageTestTask(t, dbPath, 2, "run-after-record")
		if err := prepareDeputyStore(ctx, dbPath, stateRoot, home, home, "127.0.0.1:0", deputyTestNow); err != nil {
			t.Fatalf("savedBefore=%v: second start: %v", savedBefore, err)
		}
		cfg := deputyDaemonConfig(dbPath, stateRoot, supervisedRoots(home)[environmentProd], "127.0.0.1:0", 8192, nil, nil)
		if err := withDeputyTestStore(ctx, dbPath, func(st *store.Store) error {
			coverage, err := daemoncompose.OpenTaskRuntimeCoverage(ctx, st, cfg.StateDir)
			if err != nil {
				return err
			}
			if reason, err := daemoncompose.UnprovableTaskStop(ctx, st, coverage, after); err != nil || reason != "" {
				t.Errorf("savedBefore=%v: task saved after the record: %q, %v", savedBefore, reason, err)
			}
			if savedBefore {
				if reason, err := daemoncompose.UnprovableTaskStop(ctx, st, coverage, before); err != nil ||
					!strings.HasPrefix(reason, "runtime coverage: ") {
					t.Errorf("task saved before the record: %q, %v", reason, err)
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		reread, err := os.ReadFile(recordPath) //nolint:gosec // G304: test-owned path
		if err != nil || !bytes.Equal(reread, written) {
			t.Fatalf("savedBefore=%v: later opens rewrote the record: %s, %v", savedBefore, reread, err)
		}
	}
}

func TestDeputyTaskCoverageRefusesAHeldLock(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	home := filepath.Join(base, "home")
	stateRoot := filepath.Join(base, "root", "daemon")
	if err := os.MkdirAll(stateRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(stateRoot, "freeside.db")
	lock, err := daemonlock.Acquire(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lock.Close() }()
	if err := prepareDeputyStore(t.Context(), dbPath, stateRoot, home, home, "127.0.0.1:0", deputyTestNow); !errors.Is(err, daemonlock.ErrAlreadyRunning) {
		t.Fatalf("held lock: %v", err)
	}
	if _, err := os.Stat(filepath.Join(stateRoot, daemoncompose.TaskRuntimeCoverageFile)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("held lock wrote a record: %v", err)
	}
}

func TestRunDeputyPreparesStoreBeforeStarting(t *testing.T) {
	t.Parallel()
	file, err := parser.ParseFile(token.NewFileSet(), "deputy.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var calls []string
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "runDeputy" {
			continue
		}
		ast.Inspect(fn.Body, func(node ast.Node) bool {
			if call, ok := node.(*ast.CallExpr); ok {
				if ident, ok := call.Fun.(*ast.Ident); ok {
					switch ident.Name {
					case "acquireAppAuthority", "checkDeputyProdAppAuthority", "prepareDeputyStore",
						"runWithDriverlessRetry", "startServingAttempt":
						calls = append(calls, ident.Name)
					}
				}
			}
			return true
		})
	}
	want := []string{
		"acquireAppAuthority", "checkDeputyProdAppAuthority", "prepareDeputyStore",
		"startServingAttempt", "startServingAttempt",
	}
	if !slices.Equal(calls, want) {
		t.Fatalf("runDeputy calls %v, want %v in that order", calls, want)
	}
}
