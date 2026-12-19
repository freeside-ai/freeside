package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/observe"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func TestInspectRunBreakdownRunningMatchesStoppedAndEnforcesLimits(t *testing.T) {
	t.Parallel()
	dbPath := filepath.Join(t.TempDir(), "freeside.db")
	h := startDaemon(t, config{
		DBPath: dbPath, ListenAddr: "127.0.0.1:0", Environment: environmentEphemeral,
	})
	closed := false
	t.Cleanup(func() {
		if !closed {
			if err := h.Close(); err != nil {
				t.Error(err)
			}
		}
	})

	ctx := t.Context()
	baseTime := time.Date(2026, 11, 16, 8, 0, 0, 0, time.UTC)
	task25 := seedFinishedBreakdownRuns(t, h.Store, baseTime, 25)

	socketOnlyCtx := context.WithValue(ctx, directStoreOpenerKey{}, directStoreOpener(
		func(context.Context, string, store.Options, storeOpenMode) (*store.Store, error) {
			return nil, errors.New("inspect opened the database a daemon holds")
		}))

	servedWindow := inspect[runBreakdownOutput](t, socketOnlyCtx, "run-breakdown", "-db", dbPath)
	if servedWindow.Version != runBreakdownVersion || len(servedWindow.Runs) != defaultRunBreakdownLimit ||
		servedWindow.Summary == nil || servedWindow.Summary.RunCount != defaultRunBreakdownLimit ||
		servedWindow.Runs[0].RunID != "run-25" || servedWindow.Runs[0].Segments != nil {
		t.Fatalf("served default window = %+v", servedWindow)
	}

	servedAll := inspect[runBreakdownOutput](t, socketOnlyCtx, "run-breakdown", "-db", dbPath, "-limit", "25")
	if len(servedAll.Runs) != 25 || servedAll.Summary == nil || servedAll.Summary.RunCount != 25 {
		t.Fatalf("served -limit 25 = %d runs, summary=%+v", len(servedAll.Runs), servedAll.Summary)
	}

	servedTask := inspect[runBreakdownOutput](t, socketOnlyCtx, "run-breakdown", "-db", dbPath, "-task", string(task25))
	if len(servedTask.Runs) != 1 || servedTask.Runs[0].RunID != "run-25" ||
		servedTask.Runs[0].Segments != nil || servedTask.Summary == nil {
		t.Fatalf("served task = %+v", servedTask)
	}

	servedSingle := inspect[runBreakdownOutput](t, socketOnlyCtx, "run-breakdown", "-db", dbPath, "-run", "run-25")
	if len(servedSingle.Runs) != 1 || servedSingle.Runs[0].Segments == nil ||
		len(servedSingle.Runs[0].Segments) == 0 || servedSingle.Summary != nil {
		t.Fatalf("served single = %+v", servedSingle)
	}

	access, err := openStoreOrControl(dbPath)
	if err != nil || access.client == nil {
		t.Fatalf("open control client: %v", err)
	}
	var unused json.RawMessage
	queryErr := access.client.get(ctx, "/run-breakdown", url.Values{"limit": {"201"}}, &unused)
	access.client.Close()
	if !errors.Is(queryErr, observe.ErrUsage) {
		t.Fatalf("control route limit=201 err = %v, want ErrUsage", queryErr)
	}

	if err := h.Close(); err != nil {
		t.Fatal(err)
	}
	closed = true

	directWindow := inspect[runBreakdownOutput](t, ctx, "run-breakdown", "-db", dbPath)
	directTask := inspect[runBreakdownOutput](t, ctx, "run-breakdown", "-db", dbPath, "-task", string(task25))
	directSingle := inspect[runBreakdownOutput](t, ctx, "run-breakdown", "-db", dbPath, "-run", "run-25")

	for name, pair := range map[string][2]runBreakdownOutput{
		"window": {servedWindow, directWindow},
		"task":   {servedTask, directTask},
		"single": {servedSingle, directSingle},
	} {
		servedBytes := comparableRunBreakdown(t, pair[0])
		directBytes := comparableRunBreakdown(t, pair[1])
		if !bytes.Equal(servedBytes, directBytes) {
			t.Errorf("%s mismatch between running daemon and stopped db:\nserved: %s\ndirect: %s",
				name, servedBytes, directBytes)
		}
	}
}

func comparableRunBreakdown(t *testing.T, out runBreakdownOutput) []byte {
	t.Helper()
	out.AsOf = time.Time{}
	data, err := json.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func seedFinishedBreakdownRuns(t *testing.T, st *store.Store, base time.Time, count int) domain.TaskID {
	t.Helper()
	ctx := t.Context()
	identityID := domain.AuthIdentityID("auth-breakdown")
	if err := st.Write(ctx, func(tx *store.WriteTx) error {
		return tx.RecordAuthIdentity(ctx, domain.AuthIdentity{
			ID: identityID, Provider: "claude", AuthStoreMutationLease: true,
			Interim: domain.InterimClientFacts{
				AuthStoreVolume: "provider-cred", RefreshStrategy: domain.RefreshOnDemand,
			},
		}, base)
	}); err != nil {
		t.Fatal(err)
	}

	var lastTaskID domain.TaskID
	for i := 1; i <= count; i++ {
		start := base.Add(time.Duration(i) * 10 * time.Minute)
		runID := domain.RunID(fmt.Sprintf("run-%02d", i))
		stageID := domain.StageID(fmt.Sprintf("stage-%02d", i))
		attemptID := domain.AttemptID(fmt.Sprintf("attempt-%02d", i))
		invID := domain.InvocationID(fmt.Sprintf("inv-%02d", i))
		var taskID domain.TaskID

		if err := st.Write(ctx, func(tx *store.WriteTx) error {
			task, err := tx.GetOrCreateTask(ctx, "proj-breakdown", domain.SpecificationSource{
				Kind:         domain.SpecificationSourceIssueSubject,
				IssueSubject: &domain.IssueSubjectRef{Repo: "owner/repo", RepositoryID: 99, IssueNumber: i},
			})
			if err != nil {
				return err
			}
			taskID = task.ID
			run := domain.Run{
				ID: runID, ProjectID: "proj-breakdown", TaskID: task.ID,
				SpecDigest: "sha256:spec", PolicyDigest: "sha256:policy",
				Stages: []domain.Stage{{
					ID: stageID, RunID: runID, Name: "implementation",
					Attempts: []domain.Attempt{{ID: attemptID, StageID: stageID, Number: 1, InvocationID: invID}},
				}},
			}
			if err := tx.PutRun(ctx, run); err != nil {
				return err
			}
			payload := fmt.Appendf(nil, `{"invocation_id":%q,"run_id":%q,"stage_id":%q}`, invID, runID, stageID)
			if _, _, err := tx.EnqueueOutbox(ctx, string(invID), string(domain.ProductionInvocationRequestedKind), payload); err != nil {
				return err
			}
			return tx.AppendRunMilestone(ctx, domain.RunMilestone{
				RunID: runID, Kind: domain.MilestoneRunSubmitted, InvocationID: &invID, RecordedAt: start,
			})
		}); err != nil {
			t.Fatal(err)
		}

		admission, err := domain.NewExecutionAdmission(domain.ExecutionAdmissionInput{
			InvocationID: invID, RunID: runID, StageID: stageID, AttemptID: attemptID,
			Backend: "fresh_vm_read_only_volume_handoff",
			Capabilities: domain.NewCapabilitySnapshot(
				domain.CapPostExitExport, domain.CapDetachableWorkspace, domain.CapReadOnlyRemount,
			),
			OperatingMode:  domain.ModeAttendedDev,
			CredentialMode: domain.CredentialSubscriptionContained,
			EgressProfile:  domain.EgressProviderOnly,
			ImageRef:       new(domain.ImageRef("ghcr.io/freeside-ai/agent@sha256:" + strings.Repeat("ab", 32))),
			SpecDigest:     "sha256:spec", PolicyDigest: "sha256:policy", InputDigest: "sha256:input",
			Base: domain.BaseRevision{
				Repo: "owner/repo", RepositoryID: 99, BaseRef: "refs/heads/main",
				BaseSHA: strings.Repeat("a", 40),
			},
			Workspace: "ws-1", AuthIdentityID: &identityID, AdmittedAt: start.Add(10 * time.Second),
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := st.Write(ctx, func(tx *store.WriteTx) error {
			return tx.RecordExecutionAdmission(ctx, admission)
		}); err != nil {
			t.Fatal(err)
		}
		if err := st.WriteInternal(ctx, func(tx *store.InternalTx) error {
			return tx.MarkOutboxDispatched(ctx, string(invID))
		}); err != nil {
			t.Fatal(err)
		}
		failed := domain.ExecutionOutcomeFailed
		terminalFailed := domain.ObservedStatusFailed
		if err := st.Write(ctx, func(tx *store.WriteTx) error {
			if i == count {
				if err := tx.RecordRunHold(ctx, domain.RunHoldObservation{
					RunID: runID, Reason: domain.HoldUpdateDrain,
					FirstObservedAt: start.Add(10 * time.Second),
					LastObservedAt:  start.Add(25 * time.Second),
				}); err != nil {
					return err
				}
			}
			if err := tx.AppendRunMilestone(ctx, domain.RunMilestone{
				RunID: runID, Kind: domain.MilestoneInvocationStarted, InvocationID: &invID,
				RecordedAt: start.Add(30 * time.Second),
			}); err != nil {
				return err
			}
			if err := tx.RecordExecutionOutcome(ctx, domain.ExecutionOutcome{
				InvocationID: invID, AdmissionID: admission.ID,
				Status: failed, Summary: "attempt failed",
				Cause:      domain.CanonicalFailureCause(failed, ""),
				RecordedAt: start.Add(90 * time.Second),
			}); err != nil {
				return err
			}
			if err := tx.AppendRunMilestone(ctx, domain.RunMilestone{
				RunID: runID, Kind: domain.MilestoneExecutionOutcomeRecorded, InvocationID: &invID,
				Outcome: &failed, RecordedAt: start.Add(90 * time.Second),
			}); err != nil {
				return err
			}
			if i == count {
				verifyInv := domain.InvocationID("verify-25")
				if err := tx.AppendRunMilestone(ctx, domain.RunMilestone{
					RunID: runID, Kind: domain.MilestoneVerificationStarted, InvocationID: &verifyInv,
					RecordedAt: start.Add(130 * time.Second),
				}); err != nil {
					return err
				}
				if err := tx.AppendRunMilestone(ctx, domain.RunMilestone{
					RunID: runID, Kind: domain.MilestoneVerificationPassed, InvocationID: &verifyInv,
					RecordedAt: start.Add(160 * time.Second),
				}); err != nil {
					return err
				}
				item, err := domain.NewAttentionItem(domain.AttentionItemInput{
					ID: "item-breakdown-25", ProjectID: "proj-breakdown",
					Subject: domain.Subject{Type: domain.SubjectRun, ID: domain.SubjectID(runID), RunID: &runID},
					Type:    domain.AttentionExecutionFailure, Priority: domain.PriorityHigh,
					Reason:            "failed",
					RequestedDecision: []domain.Action{domain.ActionStop},
					ItemVersion:       1, InterruptionClass: domain.InterruptionExceptional,
					Status: domain.StatusResolved,
				}, nil)
				if err != nil {
					return err
				}
				item.CreatedAt = new(start.Add(170 * time.Second))
				conclusion, err := domain.NewDecisionConclusion(start.Add(200*time.Second), domain.ConclusionDecision{
					CommandID: "cmd-25", Action: domain.ActionStop, DeviceID: "dev-1", DeviceDisplayName: "Mac",
				})
				if err != nil {
					return err
				}
				item.DecidedAt = new(conclusion.ConcludedAt)
				item.Conclusion = &conclusion
				if err := tx.PutAttentionItem(ctx, item); err != nil {
					return err
				}
			}
			return tx.AppendRunMilestone(ctx, domain.RunMilestone{
				RunID: runID, Kind: domain.MilestoneTerminalRecorded, InvocationID: &invID,
				Terminal: &terminalFailed, RecordedAt: start.Add(210 * time.Second),
			})
		}); err != nil {
			t.Fatal(err)
		}
		lastTaskID = taskID
	}
	return lastTaskID
}
