package signet_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func TestStopTaskHTTPAuthenticationAndPayloads(t *testing.T) {
	t.Parallel()
	svc, s := newSubmitTaskService(t, nil, domain.DeviceActive)
	id := seedStopTask(t, s)
	state, _ := s.ServerState(t.Context())
	handler := signet.NewHTTPHandler(svc, testAuthorizer)
	base := map[string]any{"command_id": "stop-http", "device_id": "device-1", "expected_entity_version": state.Revision, "payload": map[string]any{"kind": "stop_task", "task_id": id, "project_id": "project-1", "expected_sync_epoch": state.SyncEpoch}}
	for name, change := range map[string]func(map[string]any){
		"foreign device":      func(b map[string]any) { b["device_id"] = "device-2" },
		"missing version":     func(b map[string]any) { delete(b, "expected_entity_version") },
		"decision bindings":   func(b map[string]any) { b["expected_bindings"] = map[string]string{} },
		"client confirmation": func(b map[string]any) { b["payload"].(map[string]any)["state"] = "confirmed" },
		"client run":          func(b map[string]any) { b["payload"].(map[string]any)["run_id"] = "run-1" },
		"missing task":        func(b map[string]any) { b["payload"].(map[string]any)["task_id"] = "missing" },
		"foreign project":     func(b map[string]any) { b["payload"].(map[string]any)["project_id"] = "foreign" },
		"empty epoch":         func(b map[string]any) { b["payload"].(map[string]any)["expected_sync_epoch"] = "" },
	} {
		t.Run(name, func(t *testing.T) {
			raw, _ := json.Marshal(base)
			var b map[string]any
			if err := json.Unmarshal(raw, &b); err != nil {
				t.Fatal(err)
			}
			change(b)
			raw, _ = json.Marshal(b)
			response := authenticatedRequest(t, handler, http.MethodPost, "/commands", bytes.NewReader(raw))
			want := http.StatusBadRequest
			if name == "foreign device" {
				want = http.StatusForbidden
			}
			if name == "missing task" || name == "foreign project" {
				want = http.StatusNotFound
			}
			if response.Code != want {
				t.Fatalf("status %d want %d: %s", response.Code, want, response.Body.String())
			}
			after, _ := s.ServerState(t.Context())
			if after != state {
				t.Fatal("rejected request committed effects")
			}
		})
	}
	raw, _ := json.Marshal(base)
	response := authenticatedRequest(t, handler, http.MethodPost, "/commands", bytes.NewReader(raw))
	if response.Code != 200 {
		t.Fatal(response.Body.String())
	}
	replay := authenticatedRequest(t, handler, http.MethodPost, "/commands", bytes.NewReader(raw))
	if response.Body.String() != replay.Body.String() {
		t.Fatal("HTTP replay changed")
	}
	base["command_id"] = "too-new-http"
	base["expected_entity_version"] = state.Revision + 2
	raw, _ = json.Marshal(base)
	stale := authenticatedRequest(t, handler, http.MethodPost, "/commands", bytes.NewReader(raw))
	if stale.Code != 409 {
		t.Fatal(stale.Body.String())
	}
	var conflict signet.StaleTaskError
	if err := json.Unmarshal(stale.Body.Bytes(), &conflict); err != nil {
		t.Fatal(err)
	}
	if conflict.SyncEpoch != state.SyncEpoch || conflict.ReplacementTask.Task.ID != id || conflict.ReplacementTask.EntityVersion != state.Revision+1 {
		t.Fatalf("conflict: %+v", conflict)
	}
}

func TestStopCommandCrossKindCollisions(t *testing.T) {
	t.Parallel()
	for _, firstKind := range domain.AllCommandKinds {
		for _, secondKind := range domain.AllCommandKinds {
			if firstKind == secondKind {
				continue
			}
			t.Run(string(firstKind)+"/"+string(secondKind), func(t *testing.T) {
				t.Parallel()
				f := newFixture(t)
				id := seedStartedTask(t, f.store)
				seedUsageEnrollment(t, f.store, operatorAt.Add(-time.Hour))
				seedLineEnrollments(t, f.store)
				seedWriterPrerequisites(t, f.store)
				seedCordonedWriter(t, f.store, "run-writer", "writer-1")
				blobs, err := signet.NewBlobStore(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				svc := signet.NewService(f.store, signet.WithBlobStore(blobs), signet.WithTaskSubmitter(&fakeTaskSubmitter{}),
					signet.WithAutomationOperator(&automationOperator{}), signet.WithServedProjects([]domain.ProjectID{servedProject}),
					signet.WithUsageOperator(&recordingUsageOperator{}), signet.WithTaskLineChanger(engineTaskLineChanger),
					signet.WithRoutingPolicySetter(engineRoutingPolicySetter), withOperatorCatalog,
					signet.WithParkedTaskMover(fakeParkedTaskMover), signet.WithWorkflowPolicySetter(engineWorkflowPolicySetter),
					signet.WithWriterMessages(func() signet.WriterMessageSender { return &fakeWriterSender{} }))
				if firstKind == domain.CommandKindControlAutomation {
					seedAutomation(t, f.store, domain.MergeCleanup)
				}
				command := func(kind domain.CommandKind) signet.ClientCommand {
					switch kind {
					case domain.CommandKindControlAutomation:
						state, err := f.store.ServerState(t.Context())
						automationOK(t, err)
						return automationCommand("shared", state.SyncEpoch, domain.PauseAutomation)
					case domain.CommandKindDecision:
						return f.command("shared", domain.ActionOpenPR)
					case domain.CommandKindSubmitTask:
						return submitTaskCommand("shared", "source", "")
					case domain.CommandKindStopTask:
						return stopCommand(t, f.store, id, "shared")
					case domain.CommandKindCompleteTask:
						return completeCommand(t, f.store, id, "shared")
					case domain.CommandKindRefreshUsage:
						return refreshCommand("shared", "pool-a")
					case domain.CommandKindSetPoolLimit:
						return poolLimitCommand("shared", new(2), nil)
					case domain.CommandKindReassignCollector:
						return reassignCommand("shared", "pool-a", "enrollment-usage-1")
					case domain.CommandKindChangeTaskLine:
						return lineCommand("shared", id, new("codex-primary"))
					case domain.CommandKindSetRoutingPolicy:
						return policyCommand("shared", nil, codexPrimary)
					case domain.CommandKindMoveParkedTask:
						return moveCommand("shared", id, "move-claude/claude_code")
					case domain.CommandKindSetWorkflowPolicy:
						return workflowCommand("shared", domain.WorkflowPolicyScopeGeneral, nil,
							domain.WorkflowGateIssueComment, new("true"), nil)
					case domain.CommandKindSendWriterMessage:
						return writerMessageCommand("shared", "run-writer", "writer-1", "hello")
					case domain.CommandKindDeleteTask:
						return deleteCommand(t, f.store, id, "shared")
					}
					t.Fatal("unknown kind")
					return signet.ClientCommand{}
				}
				original, err := svc.Submit(t.Context(), command(firstKind))
				if err != nil {
					t.Fatal(err)
				}
				before, _ := f.store.ServerState(t.Context())
				if _, err := svc.Submit(t.Context(), command(secondKind)); !errors.Is(err, store.ErrImmutableConflict) {
					t.Fatalf("cross-kind collision: %v", err)
				}
				after, _ := f.store.ServerState(t.Context())
				if before != after {
					t.Fatal("collision committed effects")
				}
				if firstKind != domain.CommandKindStopTask && firstKind != domain.CommandKindCompleteTask &&
					firstKind != domain.CommandKindDeleteTask {
					again, err := svc.Submit(t.Context(), command(firstKind))
					if err != nil || !reflect.DeepEqual(again, original) {
						t.Fatalf("original receipt damaged: %v", err)
					}
				}
				if err := f.store.Read(t.Context(), func(tx *store.ReadTx) error { _, err := tx.GetTask(t.Context(), id); return err }); err != nil {
					t.Fatal(err)
				}
			})
		}
	}
}

func seedUsageEnrollment(t *testing.T, st *store.Store, at time.Time) int {
	t.Helper()
	ctx := context.Background()
	identity := domain.AuthIdentity{
		ID: "auth-usage-1", Provider: "openai", AccountBinding: "acct-usage-1",
		UsagePool: "pool-a", AuthStoreMutationLease: true, Enabled: true,
	}
	enrollment := domain.ClientEnrollment{
		ID: "enrollment-usage-1", AuthIdentityID: identity.ID,
		HarnessClient: domain.HarnessClientCodexCLI, Route: "openai_chatgpt_codex",
		AuthMethod: domain.AuthMethodOAuth, CredentialMode: domain.CredentialSubscriptionContained,
		RefreshStrategy: domain.RefreshOnDemand, SupportsReadOnlyAuthSnapshot: true,
		AccountBinding: identity.AccountBinding,
	}
	manifest := domain.Digest("sha256:" + strings.Repeat("e", 64))
	expiry := at.Add(24 * time.Hour)
	var generation domain.EnrollmentGeneration
	if err := st.Write(ctx, func(tx *store.WriteTx) error {
		if err := tx.RecordUsagePool(ctx, domain.UsagePool{
			ID: "pool-idle", Provider: domain.AuthProviderClaude, MaxParallelExecutions: 1, MaxCallsPerSite: 1,
		}, at); err != nil {
			return err
		}
		if err := tx.RecordAuthIdentity(ctx, identity, at); err != nil {
			return err
		}
		if err := tx.RecordClientEnrollment(ctx, enrollment, at.Add(time.Minute)); err != nil {
			return err
		}
		lease, err := tx.AcquireAuthStoreMutationLeaseBound(ctx, identity.ID, "inv-store-usage-1",
			&domain.LeaseGenerationBinding{
				EnrollmentID: enrollment.ID, Generation: 0,
				AuthStoreVolume: "codex-usage-store", StoreManifestDigest: new(manifest),
			}, at.Add(2*time.Minute), at.Add(10*time.Minute))
		if err != nil {
			return err
		}
		generation, err = tx.AppendEnrollmentGeneration(ctx, domain.EnrollmentGeneration{
			EnrollmentID: enrollment.ID, AuthStoreVolume: "codex-usage-store",
			StoreManifestDigest: new(manifest), LeaseFence: lease.Fence,
			AccountBinding: identity.AccountBinding, TokenExpiry: &expiry, RecordedAt: at.Add(3 * time.Minute),
		}, at.Add(3*time.Minute))
		if err != nil {
			return err
		}
		return tx.ReleaseAuthStoreMutationLease(ctx, identity.ID, "inv-store-usage-1", lease.Fence, at.Add(4*time.Minute))
	}); err != nil {
		t.Fatalf("seed enrollment: %v", err)
	}
	return generation.Ordinal
}
