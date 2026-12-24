package observe

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/observe/observedb"
	"github.com/freeside-ai/freeside/daemon/internal/seedfixture"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
	"github.com/freeside-ai/freeside/daemon/internal/topicstore"
)

const (
	followRun        domain.RunID        = "run-follow-cli"
	followInvocation domain.InvocationID = "inv-follow-cli"
)

var followBase = time.Date(2026, 7, 1, 9, 0, 0, 0, time.UTC)

func followAt(seconds int) time.Time {
	return followBase.Add(time.Duration(seconds) * time.Second)
}

func seedFollowStore(t *testing.T, path string) {
	t.Helper()
	if _, err := topicstore.LoadOrCreateKey(path, false); err != nil {
		t.Fatalf("create topic key: %v", err)
	}
	storetest.Copy(t, path)
}

func openFollowStore(t *testing.T) (*store.Store, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "freeside.db")
	seedFollowStore(t, path)
	st, _, err := topicstore.Open(context.Background(), path, store.Options{})
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() {
		if err := st.Close(); err != nil {
			t.Errorf("close store: %v", err)
		}
	})
	return st, path
}

func followMilestone(kind domain.RunMilestoneKind, seconds int) domain.RunMilestone {
	invocation := followInvocation
	return domain.RunMilestone{
		RunID: followRun, Kind: kind, InvocationID: &invocation, RecordedAt: followAt(seconds),
	}
}

func appendFollowMilestones(t *testing.T, st *store.Store, milestones ...domain.RunMilestone) {
	t.Helper()
	ctx := context.Background()
	if err := st.Write(ctx, func(tx *store.WriteTx) error {
		for _, m := range milestones {
			if err := tx.AppendRunMilestone(ctx, m); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("append milestones: %v", err)
	}
}

func recordFollowObservation(
	t *testing.T, st *store.Store,
	status domain.ObservedInvocationStatus, live bool, observedAt time.Time,
) {
	t.Helper()
	ctx := context.Background()
	if err := st.Write(ctx, func(tx *store.WriteTx) error {
		return tx.RecordInvocationObservation(ctx, domain.InvocationObservation{
			InvocationID: followInvocation, RunID: followRun,
			Status: status, Live: live, ObservedAt: observedAt,
		})
	}); err != nil {
		t.Fatalf("record observation: %v", err)
	}
}

func runFollowCLI(t *testing.T, args ...string) (string, error) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	err := Run(context.Background(), args, &stdout, &stderr, func(ctx context.Context, path string, recipes ...domain.Digest) (Source, error) {
		return observedb.Open(ctx, path, recipes...)
	})
	if stderr.Len() > 0 {
		t.Logf("stderr: %s", stderr.String())
	}
	return stdout.String(), err
}

func assertFollowContains(t *testing.T, output string, want ...string) {
	t.Helper()
	for _, line := range want {
		if !strings.Contains(output, line) {
			t.Errorf("output is missing %q:\n%s", line, output)
		}
	}
}

func TestFollowCommandFollowsANormalRunToItsOutcome(t *testing.T) {
	t.Parallel()
	st, path := openFollowStore(t)
	appendFollowMilestones(t, st,
		followMilestone(domain.MilestoneRunSubmitted, 0),
		followMilestone(domain.MilestoneInvocationAdmitted, 1),
		followMilestone(domain.MilestoneInvocationStarted, 1))
	recordFollowObservation(t, st, domain.ObservedStatusRunning, true, followAt(2))

	completed := make(chan struct{})
	go func() {
		defer close(completed)
		appendFollowMilestones(t, st,
			followMilestone(domain.MilestoneExecutionExportRecorded, 20),
			followMilestone(domain.MilestonePublicationReady, 30))
		recordFollowObservation(t, st, domain.ObservedStatusCompleted, false, followAt(30))
		terminal := followMilestone(domain.MilestoneTerminalRecorded, 36)
		status := domain.ObservedStatusCompleted
		terminal.Terminal = &status
		appendFollowMilestones(t, st, terminal)
	}()

	output, err := runFollowCLI(t, "-db", path, "-run", string(followRun), "-interval", "5ms")
	<-completed
	if err != nil {
		t.Fatalf("follow: %v", err)
	}
	assertFollowContains(t, output,
		"run run-follow-cli",
		"2026-07-01T09:00:00Z  run_submitted  invocation=inv-follow-cli",
		"2026-07-01T09:00:01Z  invocation_admitted  invocation=inv-follow-cli",
		"2026-07-01T09:00:01Z  invocation_started  invocation=inv-follow-cli",
		"2026-07-01T09:00:20Z  execution_export_recorded  invocation=inv-follow-cli",
		"2026-07-01T09:00:30Z  publication_ready  invocation=inv-follow-cli",
		"2026-07-01T09:00:36Z  terminal_recorded  invocation=inv-follow-cli  terminal=completed",
		"outcome  published",
	)
	if !strings.HasSuffix(output, "outcome  published\n") {
		t.Errorf("follow did not end on the run's outcome:\n%s", output)
	}
}

func TestFollowCommandPrintsBoundedSupervisionSnapshot(t *testing.T) {
	t.Parallel()
	st, path := openFollowStore(t)
	run := domain.Run{
		ID: followRun, ProjectID: "project-follow", SpecDigest: "sha256:spec",
		PolicyDigest: "sha256:policy",
		Stages: []domain.Stage{{
			ID: "stage-specification", RunID: followRun, Name: string(domain.StageNameSpecification),
			Attempts: []domain.Attempt{{
				ID: "attempt-specification", StageID: "stage-specification", Number: 1,
				InvocationID: followInvocation,
			}},
		}},
	}
	runID := followRun
	createdAt := followAt(5)
	item, err := domain.NewAttentionItem(domain.AttentionItemInput{
		ID: "spec-approval-run-follow-cli-1", ProjectID: run.ProjectID,
		Subject: domain.Subject{Type: domain.SubjectRun, ID: domain.SubjectID(runID), RunID: &runID},
		Type:    domain.AttentionSpecApproval, Priority: domain.PriorityNormal,
		Reason:            "free-form specification text must not reach the snapshot",
		RequestedDecision: []domain.Action{domain.ActionApprove, domain.ActionRequestChanges},
		ItemVersion:       1, InterruptionClass: domain.InterruptionPlannedGate,
		CreatedAt: &createdAt, Status: domain.StatusOpen,
	}, nil)
	if err != nil {
		t.Fatalf("NewAttentionItem: %v", err)
	}
	if err := st.Write(context.Background(), func(tx *store.WriteTx) error {
		if err := tx.PutRun(context.Background(), run); err != nil {
			return err
		}
		return tx.PutAttentionItem(context.Background(), item)
	}); err != nil {
		t.Fatalf("seed supervision snapshot: %v", err)
	}
	appendFollowMilestones(t, st, followMilestone(domain.MilestoneRunSubmitted, 0))

	output, err := runFollowCLI(t, "-db", path, "-run", string(followRun), "-snapshot")
	if err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	var got supervisionSnapshot
	if err := json.Unmarshal([]byte(output), &got); err != nil {
		t.Fatalf("decode snapshot %q: %v", output, err)
	}
	if got.RunID != followRun || got.State != "waiting_for_specification_approval" ||
		got.Outcome != domain.RunOutcomePending || got.LastStage != string(domain.StageNameSpecification) {
		t.Fatalf("snapshot identity/state = %+v", got)
	}
	if len(got.AttentionItems) != 1 || got.AttentionItems[0].ID != item.ID ||
		got.LastAttentionItem == nil || got.LastAttentionItem.ID != item.ID {
		t.Fatalf("snapshot attention = %+v / %+v", got.AttentionItems, got.LastAttentionItem)
	}
	if strings.Contains(output, item.Reason) {
		t.Fatalf("snapshot leaked free-form attention reason: %s", output)
	}
	if strings.Count(strings.TrimSpace(output), "\n") != 0 {
		t.Fatalf("snapshot is not one JSON document line: %q", output)
	}
}

func openSeededFollowStore(t *testing.T) (
	*store.Store, string, domain.ExecutionAdmission, domain.InvocationObservation,
) {
	t.Helper()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "freeside.db")
	seedFollowStore(t, path)
	st, _, err := topicstore.Open(ctx, path, store.Options{
		AdmissionFloors: map[domain.OperatingMode]domain.CapabilitySnapshot{
			domain.ModeAttendedDev: seedfixture.AdmissionCapabilities,
		},
	})
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() {
		if err := st.Close(); err != nil {
			t.Errorf("close store: %v", err)
		}
	})
	if _, err := seedfixture.Seed(ctx, st, seedfixture.Representative); err != nil {
		t.Fatal(err)
	}
	var admission domain.ExecutionAdmission
	var observation domain.RunObservation
	if err := st.Read(ctx, func(tx *store.ReadTx) error {
		parent, err := tx.GetRun(ctx, "run-freeside-656")
		if err != nil {
			return err
		}
		runID, err := engine.ProductionAttemptRunID(parent.CampaignID, 2)
		if err != nil {
			return err
		}
		if observation, err = tx.ObserveRun(ctx, runID); err != nil {
			return err
		}
		if len(observation.Invocations) != 1 {
			return fmt.Errorf("run %s invocations = %+v, want one", runID, observation.Invocations)
		}
		admission, err = tx.GetExecutionAdmissionRecord(ctx, observation.Invocations[0].InvocationID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if row := observation.Invocations[0]; row.Status != domain.ObservedStatusRunning || !row.Live {
		t.Fatalf("seeded invocation = %+v, want running and live", row)
	}
	return st, path, admission, observation.Invocations[0]
}

func TestFollowCommandRefusesAnUnbackedTerminal(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, path, admission, row := openSeededFollowStore(t)
	failed := domain.ObservedStatusFailed
	if err := st.Write(ctx, func(tx *store.WriteTx) error {
		return tx.AppendRunMilestone(ctx, domain.RunMilestone{
			RunID: admission.RunID, Kind: domain.MilestoneTerminalRecorded,
			InvocationID: &admission.InvocationID, Terminal: &failed,
			RecordedAt: row.ObservedAt.Add(time.Minute),
		})
	}); err != nil {
		t.Fatal(err)
	}
	output, err := runFollowCLI(t, "-db", path, "-run", string(admission.RunID), "-once")
	if !errors.Is(err, signet.ErrRunObservationIntegrity) {
		t.Fatalf("follow err = %v, want %v", err, signet.ErrRunObservationIntegrity)
	}
	if got := ExitCode(err); got != 1 {
		t.Errorf("ExitCode = %d, want 1", got)
	}
	if strings.Contains(output, "status=") {
		t.Errorf("refused follow printed an invocation status:\n%s", output)
	}
}

func TestFollowCommandRejectsFlagMisuse(t *testing.T) {
	t.Parallel()
	_, path := openFollowStore(t)
	for _, tc := range []struct {
		name    string
		args    []string
		message string
	}{
		{name: "no database", args: []string{"-run", string(followRun)}},
		{name: "no run", args: []string{"-db", path}},
		{
			name: "positional argument",
			args: []string{"-db", path, "-run", string(followRun), "extra"},
		},
		{
			name: "non-positive interval",
			args: []string{"-db", path, "-run", string(followRun), "-interval", "0s"},
		},
		{
			name: "non-positive freshness window",
			args: []string{"-db", path, "-run", string(followRun), "-freshness-window", "-1s"},
		},
		{
			name: "two snapshot modes",
			args: []string{"-db", path, "-run", string(followRun), "-once", "-snapshot"},
		},
		{
			name:    "recipe without snapshot",
			args:    []string{"-db", path, "-run", string(followRun), "-approved-recipe", "sha256:recipe"},
			message: "a plain follow and -once read only the run's conclusion and need no recipe",
		},
		{
			name: "until without timeout",
			args: []string{"-db", path, "-run", string(followRun), "-until", "park-ended"},
		},
		{
			name: "until with a non-positive timeout",
			args: []string{"-db", path, "-run", string(followRun), "-until", "park-ended", "-timeout", "0s"},
		},
		{
			name: "timeout without until",
			args: []string{"-db", path, "-run", string(followRun), "-timeout", "1m"},
		},
		{
			name: "until with once",
			args: []string{"-db", path, "-run", string(followRun), "-until", "park-ended", "-timeout", "1m", "-once"},
		},
		{
			name: "until with snapshot",
			args: []string{"-db", path, "-run", string(followRun), "-until", "park-ended", "-timeout", "1m", "-snapshot"},
		},
		{
			name: "unknown until condition",
			args: []string{"-db", path, "-run", string(followRun), "-until", "outcome=published", "-timeout", "1m"},
		},
		{
			name: "until a ready item",
			args: []string{"-db", path, "-run", string(followRun), "-until", "card=ready_for_final_review", "-timeout", "1m"},
		},
		{
			name: "until a review stage",
			args: []string{"-db", path, "-run", string(followRun), "-until", "stage-started=review", "-timeout", "1m"},
		},
		{name: "unknown flag", args: []string{"-db", path, "-run", string(followRun), "-tail"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			output, err := runFollowCLI(t, tc.args...)
			if err == nil {
				t.Fatalf("follow accepted %v, output:\n%s", tc.args, output)
			}
			if !errors.Is(err, ErrUsage) {
				t.Errorf("follow %v err = %v, want %v", tc.args, err, ErrUsage)
			}
			if code := ExitCode(err); code != 2 {
				t.Errorf("follow %v exit = %d, want 2", tc.args, code)
			}
			if !strings.Contains(err.Error(), tc.message) {
				t.Errorf("follow %v err = %v, want it to say %q", tc.args, err, tc.message)
			}
			if output != "" {
				t.Errorf("refused follow printed %q", output)
			}
		})
	}
}

func TestSnapshotSelectsTheImplementationAdmission(t *testing.T) {
	t.Parallel()
	const (
		impl  domain.InvocationID = "inv-impl"
		later domain.InvocationID = "inv-later"
	)
	var out bytes.Buffer
	if err := writeSnapshot(&out, observedb.Snapshot{
		Observation:             domain.RunObservation{RunID: followRun},
		AuthenticatedConclusion: domain.RunConclusion{Outcome: domain.RunOutcomePending},
		Admissions: []observedb.Admission{
			{InvocationID: impl, Stage: "implement"},
			{InvocationID: later, Stage: string(domain.StageNameReview)},
		},
	}); err != nil {
		t.Fatalf("write snapshot: %v", err)
	}
	var got supervisionSnapshot
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatalf("decode snapshot: %v", err)
	}
	if got.Admission == nil || got.Admission.InvocationID != impl {
		t.Fatalf("admission = %+v, want invocation %s", got.Admission, impl)
	}
}
