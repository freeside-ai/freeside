package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

type replaceFixture struct {
	root      string
	cfg       submitCommandConfig
	first     submitResult
	withStore func(t *testing.T, fn func(*store.Store))
}

func newReplaceFixture(t *testing.T, live bool) replaceFixture {
	t.Helper()
	ctx := t.Context()
	root := t.TempDir()
	taskPath, policyPath, publicationPath := writeSubmissionInputs(t, root)
	cfg := submitCommandConfig{
		SubmissionID: "replaced", DBPath: filepath.Join(root, "freeside.db"),
		TaskPath: taskPath, PolicyPath: policyPath, WorkUnitPath: declaredWorkUnit(t), PublicationPath: publicationPath,
		ProjectID: "proj-replace",
	}
	seedTemplateStore(t, cfg.DBPath)
	f := replaceFixture{root: root, cfg: cfg}
	f.withStore = func(t *testing.T, fn func(*store.Store)) {
		t.Helper()
		st, err := store.OpenExisting(ctx, cfg.DBPath, store.Options{})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = st.Close() }()
		fn(st)
	}
	if live {
		h, err := run(ctx, nil, config{Environment: environmentEphemeral, DBPath: cfg.DBPath, ListenAddr: "127.0.0.1:0"})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = h.Close() })
		f.withStore = func(t *testing.T, fn func(*store.Store)) { t.Helper(); fn(h.Store) }
	}
	first, err := runSubmitCommand(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	f.first = first
	return f
}

func (f replaceFixture) seedItem(t *testing.T, id domain.ItemID, kind domain.AttentionType) {
	t.Helper()
	runID := f.first.SpecificationRunID
	item, err := domain.NewAttentionItem(domain.AttentionItemInput{
		ID: id, ProjectID: f.cfg.ProjectID,
		Subject: domain.Subject{Type: domain.SubjectRun, ID: domain.SubjectID(runID), RunID: &runID},
		Type:    kind, Priority: domain.PriorityHigh, Reason: "Operator decision needed.",
		RequestedDecision: []domain.Action{domain.ActionStop}, ItemVersion: 1, Status: domain.StatusOpen,
		InterruptionClass: domain.InterruptionExceptional,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	f.withStore(t, func(st *store.Store) {
		if err := st.Write(t.Context(), func(tx *store.WriteTx) error { return tx.PutAttentionItem(t.Context(), item) }); err != nil {
			t.Fatal(err)
		}
	})
}

func (f replaceFixture) lifecycle(t *testing.T, id domain.TaskID) *domain.TaskLifecycle {
	t.Helper()
	var lifecycle *domain.TaskLifecycle
	f.withStore(t, func(st *store.Store) {
		if err := st.Read(t.Context(), func(tx *store.ReadTx) error {
			task, err := tx.GetTask(t.Context(), id)
			lifecycle = task.DisplayLifecycle(nil)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	})
	return lifecycle
}

func (f replaceFixture) replacement(id string) submitCommandConfig {
	cfg := f.cfg
	cfg.SubmissionID = id
	cfg.ReplaceTaskID = f.first.TaskID
	return cfg
}

func TestSubmitReplaceAbandonsTheFailedTaskInTheSameWrite(t *testing.T) {
	t.Parallel()
	for _, live := range []bool{false, true} {
		name := "offline"
		if live {
			name = "control"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			f := newReplaceFixture(t, live)
			f.seedItem(t, "replace-failure", domain.AttentionExecutionFailure)

			result, err := runSubmitCommand(ctx, f.replacement("replacement"))
			if err != nil {
				t.Fatal(err)
			}
			replaced := result.ReplacedTask
			if result.TaskID == "" || result.TaskID == f.first.TaskID || replaced == nil ||
				replaced.TaskID != f.first.TaskID || !replaced.Released || replaced.Episode != 1 ||
				!replaced.WorkflowClosed || !replaced.CleanupComplete || replaced.Error != "" ||
				!slices.Contains(replaced.RetiredItems, "replace-failure") {
				t.Fatalf("result %+v, replaced %+v; want a new task and the old one abandoned and cleaned up", result, replaced)
			}
			if got := f.lifecycle(t, f.first.TaskID); got == nil || *got != domain.TaskAbandoned {
				t.Fatalf("replaced task lifecycle = %v, want abandoned", got)
			}
			if got := f.lifecycle(t, result.TaskID); got != nil {
				t.Fatalf("new task lifecycle = %v, want unfinished", *got)
			}

			journal, err := os.ReadFile(submissionJournalPath(f.cfg.DBPath, "replacement"))
			if err != nil || !strings.Contains(string(journal), `"ReplaceTaskID":"`+string(f.first.TaskID)+`"`) {
				t.Fatalf("journal %s, %v; want the replaced task", journal, err)
			}
			retried, err := runSubmitCommand(ctx, submitCommandConfig{DBPath: f.cfg.DBPath, RetrySubmissionID: "replacement"})
			if err != nil {
				t.Fatal(err)
			}
			if retried.TaskID != result.TaskID || retried.ReplacedTask == nil || retried.ReplacedTask.Released ||
				retried.ReplacedTask.Episode != 1 || !retried.ReplacedTask.CleanupComplete {
				t.Fatalf("retry %+v, replaced %+v; want the same task and a converged cleanup", retried, retried.ReplacedTask)
			}
		})
	}
}

func TestSubmitReplaceRetryFinishesAFailedCleanup(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f := newReplaceFixture(t, false)
	f.seedItem(t, "replace-failure", domain.AttentionExecutionFailure)
	db, err := sql.Open("sqlite", f.cfg.DBPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.ExecContext(ctx, `CREATE TRIGGER fail_closure BEFORE INSERT ON task_workflow_closures
		BEGIN SELECT RAISE(ABORT, 'injected closure failure'); END`); err != nil {
		t.Fatal(err)
	}

	result, err := runSubmitCommand(ctx, f.replacement("replacement"))
	if err == nil || !strings.Contains(err.Error(), "repair with abandon -task "+string(f.first.TaskID)+" -episode 1") ||
		result.TaskID == "" || result.ReplacedTask == nil || result.ReplacedTask.WorkflowClosed ||
		result.ReplacedTask.CleanupComplete {
		t.Fatalf("result %+v, %v; want the new task and a cleanup failure naming the repair", result, err)
	}
	if _, err := db.ExecContext(ctx, `DROP TRIGGER fail_closure`); err != nil {
		t.Fatal(err)
	}
	retried, err := runSubmitCommand(ctx, submitCommandConfig{DBPath: f.cfg.DBPath, RetrySubmissionID: "replacement"})
	if err != nil {
		t.Fatal(err)
	}
	if retried.TaskID != result.TaskID || !retried.ReplacedTask.WorkflowClosed || !retried.ReplacedTask.CleanupComplete ||
		!slices.Contains(retried.ReplacedTask.RetiredItems, "replace-failure") {
		t.Fatalf("retry replaced %+v; want the closure and retirement finished", retried.ReplacedTask)
	}
}

func TestSubmitReplaceRefusesBeforeChangingAnything(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		open []domain.AttentionType
		seed func(t *testing.T, f replaceFixture)
		edit func(t *testing.T, f replaceFixture, cfg *submitCommandConfig)
		want string
	}{
		{
			name: "a proposal the episode owns",
			open: []domain.AttentionType{domain.AttentionExecutionFailure},
			seed: seedReplacedTaskProposal,
			want: "(task_proposal)",
		},
		{
			name: "already abandoned",
			open: []domain.AttentionType{domain.AttentionExecutionFailure},
			seed: func(t *testing.T, f replaceFixture) {
				if _, err := runAbandonCommand(t.Context(), abandonCommandConfig{DBPath: f.cfg.DBPath, TaskID: f.first.TaskID}); err != nil {
					t.Fatal(err)
				}
			},
			want: "is abandoned",
		},
		{
			name: "another item open",
			open: []domain.AttentionType{domain.AttentionExecutionFailure, domain.AttentionSpecApproval},
			want: "items open other than execution failures: replace-item-0 (execution_failure), replace-item-1 (spec_approval)",
		},
		{name: "no item open", want: "has no execution failure open"},
		{
			name: "another project",
			open: []domain.AttentionType{domain.AttentionExecutionFailure},
			edit: func(_ *testing.T, _ replaceFixture, cfg *submitCommandConfig) { cfg.ProjectID = "proj-other" },
			want: "is in project proj-replace, not proj-other",
		},
		{
			name: "another source",
			open: []domain.AttentionType{domain.AttentionExecutionFailure},
			edit: func(t *testing.T, f replaceFixture, cfg *submitCommandConfig) {
				cfg.TaskPath = filepath.Join(f.root, "other-spec.md")
				if err := os.WriteFile(cfg.TaskPath, []byte("# Other task\n\nDo something else.\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			},
			want: "does not hold this submission's source",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newReplaceFixture(t, false)
			for i, kind := range tc.open {
				f.seedItem(t, domain.ItemID("replace-item-"+string(rune('0'+i))), kind)
			}
			if tc.seed != nil {
				tc.seed(t, f)
			}
			before := f.lifecycle(t, f.first.TaskID)
			cfg := f.replacement("refused")
			if tc.edit != nil {
				tc.edit(t, f, &cfg)
			}
			result, err := runSubmitCommand(t.Context(), cfg)
			if !errors.Is(err, errReplaceRefused) || !strings.Contains(err.Error(), tc.want) || result.TaskID != "" {
				t.Fatalf("result %+v, %v; want a refusal containing %q", result, err, tc.want)
			}
			if got := f.lifecycle(t, f.first.TaskID); !reflect.DeepEqual(got, before) {
				t.Fatalf("named task lifecycle = %v, want it unchanged from %v", got, before)
			}
			f.withStore(t, func(st *store.Store) {
				if err := st.Read(t.Context(), func(tx *store.ReadTx) error {
					tasks, err := tx.ListTasks(t.Context())
					if err == nil && len(tasks) != 1 {
						t.Fatalf("tasks = %d, want only the named one", len(tasks))
					}
					return err
				}); err != nil {
					t.Fatal(err)
				}
			})
		})
	}
}

func seedReplacedTaskProposal(t *testing.T, f replaceFixture) {
	t.Helper()
	ctx := t.Context()
	f.withStore(t, func(st *store.Store) {
		if err := st.Write(ctx, func(tx *store.WriteTx) error {
			policy, err := tx.GetResolvedPolicy(ctx, f.first.SpecificationRunID)
			if err != nil {
				return err
			}
			declaration, err := domain.NewWorkUnitDeclaration(domain.WorkUnitDeclarationInput{
				CompletionCriterion: domain.CompletionBoundPRMerged, DeclaredPaths: domain.CanonicalDeclaredPaths(policy),
			}, policy.RunID, f.cfg.ProjectID, proposalSeedAt.Add(-time.Hour))
			if err != nil {
				return err
			}
			if err := tx.RecordWorkUnitDeclaration(ctx, declaration); err != nil {
				return err
			}
			proposal, err := domain.NewEffectProposal(domain.EffectTaskProposal, domain.TaskProposalParameters{
				SubjectHandle: domain.OpaqueSubjectHandle(domain.WorkUnitIDForRun(policy.RunID)),
				Intent:        domain.TaskProposalIntentImplement, ExpectedCostUnits: 10,
				Scope: domain.TaskProposalScope{ComponentCount: 1, DeclaredPathCount: 1},
			}, policy)
			if err != nil {
				return err
			}
			_, err = putTaskProposalCard(ctx, tx, f.cfg.ProjectID, proposal, "replace")
			return err
		}); err != nil {
			t.Fatalf("seed task proposal: %v", err)
		}
	})
}

func TestSubmitJournalWithoutReplaceKeepsItsBytes(t *testing.T) {
	t.Parallel()
	before := `{"SubmissionID":"s","RetrySubmissionID":"","SavedInputs":null,"DBPath":"/db","TaskPath":"t",` +
		`"PolicyPath":"p","PublicationPath":"pub","WorkUnitPath":"w","CompositionPath":"","RequireComposition":false,"ProjectID":"proj"}`
	var saved submitCommandConfig
	if err := json.Unmarshal([]byte(before), &saved); err != nil {
		t.Fatal(err)
	}
	after, err := json.Marshal(saved)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != before {
		t.Fatalf("journal re-encodes as\n%s\nwant\n%s", after, before)
	}
}

func TestSubmitReplaceIsPartOfTheSubmissionIdentity(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newReplaceFixture(t, false)
	f.seedItem(t, "replace-failure", domain.AttentionExecutionFailure)
	if _, err := runSubmitCommand(ctx, submitCommandConfig{
		DBPath: f.cfg.DBPath, RetrySubmissionID: "replaced", ReplaceTaskID: f.first.TaskID,
	}); err == nil || !strings.Contains(err.Error(), "manual retry takes only") {
		t.Fatalf("retry with --replace: %v, want a refusal", err)
	}
	cfg := f.cfg
	cfg.ReplaceTaskID = f.first.TaskID
	if _, err := runSubmitCommand(ctx, cfg); !errors.Is(err, store.ErrImmutableConflict) {
		t.Fatalf("same identity with --replace: %v, want an immutable conflict", err)
	}
}

func TestSubmitReplaceRefusesTaskWithoutStart(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	root := t.TempDir()
	taskPath, policyPath, publicationPath := writeSubmissionInputs(t, root)
	cfg := submitCommandConfig{
		SubmissionID: "replace-no-start", DBPath: filepath.Join(root, "freeside.db"),
		TaskPath: taskPath, PolicyPath: policyPath, WorkUnitPath: declaredWorkUnit(t), PublicationPath: publicationPath,
		ProjectID: "proj-replace",
	}
	seedTemplateStore(t, cfg.DBPath)
	spec, err := readSubmissionFile(taskPath)
	if err != nil {
		t.Fatal(err)
	}
	specArtifact, err := engine.SubmissionArtifact(
		domain.ArtifactKindSpecification, spec.digest, domain.EvidenceMediaTextMarkdown, int64(len(spec.body)),
	)
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.OpenExisting(ctx, cfg.DBPath, store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	var seeded domain.Task
	if err := st.Write(ctx, func(tx *store.WriteTx) error {
		if err := engine.RegisterSubmissionArtifact(ctx, tx, specArtifact); err != nil {
			return err
		}
		task, err := tx.GetOrCreateTask(ctx, cfg.ProjectID, domain.SpecificationSource{
			Kind: domain.SpecificationSourceWorkItemArtifact, WorkItemArtifactID: specArtifact.ID,
		})
		if err != nil {
			return err
		}
		seeded = task
		return nil
	}); err != nil {
		_ = st.Close()
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	if seeded.CurrentStart() != nil || seeded.DisplayLifecycle(nil) != nil {
		t.Fatalf("seeded task start = %v, lifecycle = %v; want unfinished task with no start",
			seeded.CurrentStart(), seeded.DisplayLifecycle(nil))
	}

	cfg.ReplaceTaskID = seeded.ID
	result, err := runSubmitCommand(ctx, cfg)
	if !errors.Is(err, errReplaceRefused) || errors.Is(err, errDuplicateSource) ||
		!strings.Contains(err.Error(), "has no execution failure open") || result.TaskID != "" {
		t.Fatalf("result %+v, %v; want errReplaceRefused containing %q and no new task",
			result, err, "has no execution failure open")
	}

	st, err = store.OpenExisting(ctx, cfg.DBPath, store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	if err := st.Read(ctx, func(tx *store.ReadTx) error {
		tasks, err := tx.ListTasks(ctx)
		if err != nil {
			return err
		}
		if len(tasks) != 1 || tasks[0].Value.ID != seeded.ID {
			t.Fatalf("tasks = %d, want only %s", len(tasks), seeded.ID)
		}
		got := tasks[0].Value
		if got.DisplayLifecycle(nil) != nil || got.CurrentStart() != nil {
			t.Fatalf("task lifecycle = %v, start = %v; want unchanged nil lifecycle and start",
				got.DisplayLifecycle(nil), got.CurrentStart())
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
