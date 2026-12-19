package store

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func TestExecutionAuthorityTriggersRejectOverlap(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	t.Run("outcome after export", func(t *testing.T) {
		s, admission := seedAdmission(t, nil)
		export, err := domain.NewExecutionExport(domain.ExecutionExportInput{
			InvocationID: admission.InvocationID, AdmissionID: admission.ID,
			ObservedBaseSHA: admission.Base.BaseSHA, HeadSHA: "cafebabe",
			ManifestDigest: "sha256:manifest",
			RecordedAt:     admission.AdmittedAt.Add(time.Hour),
		})
		if err != nil {
			t.Fatalf("NewExecutionExport: %v", err)
		}
		if err := s.Write(ctx, func(tx *WriteTx) error {
			return tx.RecordExecutionExport(ctx, export)
		}); err != nil {
			t.Fatalf("record export: %v", err)
		}

		_, err = s.db.ExecContext(ctx,
			`INSERT INTO execution_outcomes
			   (invocation_id, admission_id, status, summary, recorded_at, body)
			 VALUES (?, ?, 'failed', 'forged', ?, '{}')`,
			admission.InvocationID, admission.ID, formatTime(admission.AdmittedAt.Add(time.Hour)))
		if err == nil {
			t.Fatal("raw outcome beside an export was accepted")
		}

		seedRawAdmission(t, ctx, s, admission)
		if _, err := s.db.ExecContext(ctx,
			`INSERT INTO execution_outcomes
			   (invocation_id, admission_id, status, summary, recorded_at, body)
			 VALUES ('inv-2', 'sha256:other', 'failed', 'forged', ?, '{}')`,
			formatTime(admission.AdmittedAt.Add(time.Hour))); err != nil {
			t.Fatalf("seed raw outcome: %v", err)
		}
		if _, err := s.db.ExecContext(ctx,
			`UPDATE execution_outcomes
			 SET invocation_id = ?, admission_id = ?
			 WHERE invocation_id = 'inv-2'`,
			admission.InvocationID, admission.ID); err == nil {
			t.Fatal("raw outcome moved beside an export was accepted")
		}
	})

	t.Run("export after outcome", func(t *testing.T) {
		s, admission := seedAdmission(t, nil)
		outcome := domain.ExecutionOutcome{
			InvocationID: admission.InvocationID, AdmissionID: admission.ID,
			Status: domain.ExecutionOutcomeFailed, Summary: "failed",
			Cause:      domain.FailureCauseUnknown,
			RecordedAt: admission.AdmittedAt.Add(time.Hour),
		}
		if err := s.Write(ctx, func(tx *WriteTx) error {
			return tx.RecordExecutionOutcome(ctx, outcome)
		}); err != nil {
			t.Fatalf("record outcome: %v", err)
		}

		_, err := s.db.ExecContext(ctx,
			`INSERT INTO execution_exports
			   (invocation_id, admission_id, observed_base_sha, head_sha, manifest_digest,
			    commit_plan_present, recorded_at, body)
			 VALUES (?, ?, ?, 'cafebabe', 'sha256:manifest', 0, ?, '{}')`,
			admission.InvocationID, admission.ID, admission.Base.BaseSHA,
			formatTime(admission.AdmittedAt.Add(time.Hour)))
		if err == nil {
			t.Fatal("raw export beside an outcome was accepted")
		}

		seedRawAdmission(t, ctx, s, admission)
		if _, err := s.db.ExecContext(ctx,
			`INSERT INTO execution_exports
			   (invocation_id, admission_id, observed_base_sha, head_sha, manifest_digest,
			    commit_plan_present, recorded_at, body)
			 VALUES ('inv-2', 'sha256:other', ?, 'cafebabe', 'sha256:manifest', 0, ?, '{}')`,
			admission.Base.BaseSHA, formatTime(admission.AdmittedAt.Add(time.Hour))); err != nil {
			t.Fatalf("seed raw export: %v", err)
		}
		if _, err := s.db.ExecContext(ctx,
			`UPDATE execution_exports
			 SET invocation_id = ?, admission_id = ?
			 WHERE invocation_id = 'inv-2'`,
			admission.InvocationID, admission.ID); err == nil {
			t.Fatal("raw export moved beside an outcome was accepted")
		}
	})
}

func seedRawAdmission(
	t *testing.T, ctx context.Context, s *Store, admission domain.ExecutionAdmission,
) {
	t.Helper()
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO execution_admissions
		   (invocation_id, id, run_id, stage_id, attempt_id, operating_mode,
		    auth_identity_id, admitted_at, body)
		 SELECT 'inv-2', 'sha256:other', run_id, 'stage-2', 'attempt-2', operating_mode,
		        auth_identity_id, admitted_at, '{}'
		 FROM execution_admissions
		 WHERE invocation_id = ?`,
		admission.InvocationID)
	if err != nil {
		t.Fatalf("seed raw admission: %v", err)
	}
}

func seedAdmission(t *testing.T, waiver *domain.BackupEncryptionWaiver) (*Store, domain.ExecutionAdmission) {
	t.Helper()
	ctx := context.Background()
	waiverID := int64(424242)
	s := openTemplateStoreAt(t, filepath.Join(t.TempDir(), "store.db"), Options{
		AdmissionFloors: map[domain.OperatingMode]domain.CapabilitySnapshot{
			domain.ModeAttendedDev: tamperFloor(),
			domain.ModeUnattended:  tamperFloor(),
		},
		ApprovedCredentialModes:            []domain.CredentialMode{domain.CredentialSubscriptionContained},
		BackupEncryptionWaiverRepositoryID: &waiverID,
		BackupHealthSource: BackupHealthSourceFunc(func(
			context.Context, BackupHealthContext,
		) (domain.BackupHealth, error) {
			return domain.BackupHealth{
				Encryption:         domain.BackupHealthHealthy,
				CheckpointCurrency: domain.BackupHealthHealthy,
				ArtifactClosure:    domain.BackupHealthHealthy,
				RestoreTestAge:     domain.BackupHealthHealthy,
			}, nil
		}),
	})

	run := domain.Run{
		ID: "run-1", ProjectID: "proj-1", SpecDigest: "sha256:spec", PolicyDigest: "sha256:policy",
		Stages: []domain.Stage{{
			ID: "stage-1", RunID: "run-1", Name: "implementation",
			Attempts: []domain.Attempt{{ID: "attempt-1", StageID: "stage-1", Number: 1, InvocationID: "inv-1"}},
		}},
	}
	identityID := domain.AuthIdentityID("auth-1")
	mode, caps := domain.ModeAttendedDev, domain.NewCapabilitySnapshot(domain.CapPostExitExport)
	var profileDigest *domain.Digest
	if waiver != nil {
		mode = domain.ModeUnattended
		ceiling, ok := domain.ProvableCapabilities(domain.BackendFreshVMReadOnlyVolumeHandoff)
		if !ok {
			t.Fatal("fresh-vm class has no registered ceiling")
		}
		caps = ceiling
		digest := tamperTrustProfile(t, "owner/repo", 424242).ProfileDigest
		profileDigest = &digest
	}
	backendConfigurationDigest := domain.Digest("")
	if mode == domain.ModeUnattended {
		backendConfigurationDigest = "sha256:1111111111111111111111111111111111111111111111111111111111111111"
	}
	admission, err := domain.NewExecutionAdmission(domain.ExecutionAdmissionInput{
		InvocationID: "inv-1", RunID: run.ID, StageID: "stage-1", AttemptID: "attempt-1",
		Backend:                    "fresh_vm_read_only_volume_handoff",
		BackendConfigurationDigest: backendConfigurationDigest,
		Capabilities:               caps,
		OperatingMode:              mode,
		CredentialMode:             domain.CredentialSubscriptionContained,
		EgressProfile:              domain.EgressProviderOnly,
		ImageRef:                   new(domain.ImageRef("ghcr.io/freeside-ai/agent@sha256:" + strings.Repeat("ab", 32))),
		SpecDigest:                 run.SpecDigest, PolicyDigest: run.PolicyDigest, InputDigest: "sha256:input",
		Base:      domain.BaseRevision{Repo: "owner/repo", RepositoryID: 424242, BaseRef: "refs/heads/main", BaseSHA: "deadbeef"},
		Workspace: "ws-1", AuthIdentityID: &identityID,
		TrustProfileDigest:     profileDigest,
		BackupEncryptionWaiver: waiver,
		AdmittedAt:             time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
	})
	if err != nil {
		t.Fatalf("NewExecutionAdmission: %v", err)
	}
	if err := s.Write(ctx, func(tx *WriteTx) error {
		if err := tx.PutRun(ctx, run); err != nil {
			return err
		}
		if waiver != nil {
			profile := tamperTrustProfile(t, admission.Base.Repo, admission.Base.RepositoryID)
			if err := tx.RecordTrustProfile(ctx, profile, admission.AdmittedAt); err != nil {
				return err
			}
		}
		if err := tx.RecordAuthIdentity(ctx, domain.AuthIdentity{
			ID: identityID, Provider: "claude", AuthStoreMutationLease: true,
			Interim: domain.InterimClientFacts{AuthStoreVolume: "provider-cred", RefreshStrategy: domain.RefreshOnDemand},
		}, admission.AdmittedAt); err != nil {
			return err
		}
		if admission.OperatingMode == domain.ModeUnattended {
			conformance, err := domain.NewBackendConformance(domain.BackendConformanceInput{
				Backend:             domain.BackendFreshVMReadOnlyVolumeHandoff,
				Outcome:             domain.ConformancePassed,
				ConfigurationDigest: "sha256:1111111111111111111111111111111111111111111111111111111111111111",
				Capabilities:        admission.Capabilities,
				ProvedAt:            admission.AdmittedAt,
			})
			if err != nil {
				return err
			}
			if _, err := tx.RecordBackendConformance(ctx, domain.DaemonHostID, conformance); err != nil {
				return err
			}
		}
		if waiver != nil {
			body, err := encode(admission)
			if err != nil {
				return err
			}
			var identity any
			if admission.AuthIdentityID != nil {
				identity = *admission.AuthIdentityID
			}
			return tx.putImmutable(ctx, recordExecutionAdmissionSQL,
				[]any{
					admission.InvocationID, admission.ID, admission.RunID, admission.StageID,
					admission.AttemptID, admission.OperatingMode, identity,
					nil, nil, nil, admission.Host(),
					formatTime(admission.AdmittedAt), body,
				},
				selectExecutionAdmissionBodySQL, []any{admission.InvocationID}, body)
		}
		return tx.RecordExecutionAdmission(ctx, admission)
	}); err != nil {
		t.Fatalf("seed: %v", err)
	}
	return s, admission
}

func TestWaivedAdmissionReadsWithoutAConfiguredWaiver(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, admission := seedAdmission(t, &domain.BackupEncryptionWaiver{
		RepositoryID: 424242,
		Reason:       "waived fixture",
	})
	s.admissionPolicy.BackupEncryptionWaiverRepositoryID = nil

	if err := s.Read(ctx, func(tx *ReadTx) error {
		got, err := tx.GetExecutionAdmission(ctx, admission.InvocationID)
		if err != nil {
			return err
		}
		if got.ID != admission.ID {
			t.Errorf("read back admission %s, want %s", got.ID, admission.ID)
		}
		return nil
	}); err != nil {
		t.Fatalf("read a waived admission with no waiver configured: %v", err)
	}
}

func tamperTrustProfile(t *testing.T, repo string, repositoryID int64) domain.AutomationTrustProfile {
	t.Helper()
	profile, err := domain.NewAutomationTrustProfile(domain.AutomationTrustProfileInput{
		Repo: repo, RepositoryID: repositoryID,
		PRExecution:                domain.PRExecutionAuditedSameRepo,
		CandidateAutomationChanges: domain.AutomationChangesBlocked,
		PRGitHubTokenPermissions:   domain.TokenPermissionsReadOnly,
		CommitPlan:                 domain.CommitPlanSingleCommit,
		MessageRuleset:             domain.MessageRulesetGitHub1,
		WorkflowAuditDigest:        "sha256:workflow-audit",
		Review: domain.ReviewSettings{
			Mode: domain.ReviewFreesideInvoked, ConfigDigest: "sha256:review-config",
		},
	})
	if err != nil {
		t.Fatalf("NewAutomationTrustProfile: %v", err)
	}
	return profile
}

func tamperFloor() domain.CapabilitySnapshot {
	return domain.NewCapabilitySnapshot(domain.CapPostExitExport)
}

func TestExecutionAdmissionTamperedRowFailsClosed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cases := []struct {
		name string
		body string
	}{
		{
			"widened capability class",
			`json_replace(body, '$.capabilities', json_array('supports_networkless_export', 'supports_post_exit_export'))`,
		},
		{"retargeted base", `json_set(body, '$.base.base_sha', 'f0rged')`},
		{"swapped image", `json_set(body, '$.image_ref', 'evil/agent@sha256:` + strings.Repeat("ef", 32) + `')`},
		{"widened egress", `json_set(body, '$.egress_profile', 'provider_web_read')`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, _ := seedAdmission(t, nil)
			stmt := `UPDATE execution_admissions SET body = ` + tc.body + ` WHERE invocation_id = 'inv-1'` //nolint:gosec // G202: fixed test literals
			if _, err := s.db.ExecContext(ctx, stmt); err != nil {
				t.Fatalf("tamper: %v", err)
			}
			err := s.Read(ctx, func(tx *ReadTx) error {
				_, err := tx.GetExecutionAdmission(ctx, "inv-1")
				return err
			})
			if !errors.Is(err, domain.ErrAdmissionInconsistent) {
				t.Fatalf("read of a tampered row = %v, want %v", err, domain.ErrAdmissionInconsistent)
			}
		})
	}
}

func TestExecutionAdmissionTamperedColumnFailsClosed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, _ := seedAdmission(t, nil)
	if _, err := s.db.ExecContext(ctx,
		`UPDATE execution_admissions SET operating_mode = 'unattended' WHERE invocation_id = 'inv-1'`); err != nil {
		t.Fatalf("tamper: %v", err)
	}
	err := s.Read(ctx, func(tx *ReadTx) error {
		_, err := tx.GetExecutionAdmission(ctx, "inv-1")
		return err
	})
	if !errors.Is(err, errRowInconsistent) {
		t.Fatalf("read of a row whose column disagrees with its body = %v, want %v", err, errRowInconsistent)
	}
}

func TestForgedWaiverRowFailsClosed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	forged := &domain.BackupEncryptionWaiver{RepositoryID: 7, Reason: "forged"}
	s, admission := seedAdmission(t, &domain.BackupEncryptionWaiver{
		RepositoryID: 424242, Reason: "phase 1a.2",
	})
	other, err := domain.NewExecutionAdmission(domain.ExecutionAdmissionInput{
		InvocationID: admission.InvocationID, RunID: admission.RunID, StageID: admission.StageID,
		AttemptID: admission.AttemptID, Backend: admission.Backend,
		BackendConfigurationDigest: admission.BackendConfigurationDigest,
		Capabilities:               admission.Capabilities, OperatingMode: admission.OperatingMode,
		CredentialMode: admission.CredentialMode, EgressProfile: admission.EgressProfile,
		ImageRef: admission.ImageRef, SpecDigest: admission.SpecDigest,
		PolicyDigest: admission.PolicyDigest, InputDigest: admission.InputDigest,
		Base: admission.Base, Workspace: admission.Workspace,
		AuthIdentityID:         admission.AuthIdentityID,
		TrustProfileDigest:     admission.TrustProfileDigest,
		BackupEncryptionWaiver: forged,
		AdmittedAt:             admission.AdmittedAt,
	})
	if err != nil {
		t.Fatalf("NewExecutionAdmission: %v", err)
	}
	body, err := encode(other)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	if _, err := s.db.ExecContext(ctx,
		`UPDATE execution_admissions SET id = ?, body = ? WHERE invocation_id = 'inv-1'`,
		other.ID, body); err != nil {
		t.Fatalf("write the forged row: %v", err)
	}

	err = s.Read(ctx, func(tx *ReadTx) error {
		_, err := tx.GetExecutionAdmission(ctx, "inv-1")
		return err
	})
	if !errors.Is(err, domain.ErrWaiverRepositoryMismatch) {
		t.Fatalf("read of a self-consistent forged waiver = %v, want %v",
			err, domain.ErrWaiverRepositoryMismatch)
	}
}

func TestExecutionAdmissionAuthIdentityColumnCrossChecked(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, tc := range []struct {
		name string
		stmt string
	}{
		{"column cleared", `UPDATE execution_admissions SET auth_identity_id = NULL WHERE invocation_id = 'inv-1'`},
		{"column retargeted", `UPDATE execution_admissions SET auth_identity_id = 'auth-2' WHERE invocation_id = 'inv-1'`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _ := seedAdmission(t, nil)
			if _, err := s.db.ExecContext(ctx,
				`INSERT INTO auth_identities
				   (id, provider, auth_store_mutation_lease,
				    refresh_strategy, supports_read_only_auth_snapshot, recorded_at, body)
				 VALUES ('auth-2', 'claude', 1, 'refresh_on_demand', 0, '2026-01-02T03:04:05Z', '{}')`); err != nil {
				t.Fatalf("seed second identity: %v", err)
			}
			if _, err := s.db.ExecContext(ctx, tc.stmt); err != nil {
				t.Fatalf("tamper: %v", err)
			}
			err := s.Read(ctx, func(tx *ReadTx) error {
				_, err := tx.GetExecutionAdmission(ctx, "inv-1")
				return err
			})
			if !errors.Is(err, errRowInconsistent) {
				t.Fatalf("read of a retargeted identity column = %v, want %v", err, errRowInconsistent)
			}
		})
	}
}

func TestLookupSeparatesAbsenceFromRefusal(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	waiver := &domain.BackupEncryptionWaiver{RepositoryID: 424242, Reason: "phase 1a.2"}
	s, _ := seedAdmission(t, waiver)

	if err := s.Read(ctx, func(tx *ReadTx) error {
		_, found, err := tx.LookupExecutionAdmission(ctx, "inv-1")
		if err != nil {
			return err
		}
		if !found {
			t.Error("a recorded admission reported itself absent")
		}
		return nil
	}); err != nil {
		t.Fatalf("lookup with the profile in place: %v", err)
	}

	if _, err := s.db.ExecContext(ctx, `DELETE FROM trust_profile_activations`); err != nil {
		t.Fatalf("drop activations: %v", err)
	}
	if _, err := s.db.ExecContext(ctx, `DELETE FROM trust_profiles`); err != nil {
		t.Fatalf("drop profiles: %v", err)
	}

	var (
		found     bool
		lookupErr error
	)
	_ = s.Read(ctx, func(tx *ReadTx) error {
		_, found, lookupErr = tx.LookupExecutionAdmission(ctx, "inv-1")
		return nil
	})
	if lookupErr == nil {
		t.Fatal("a waived admission with no trusted profile must not reconstruct")
	}
	if found {
		t.Error("a refused admission reported itself as present")
	}
	if errors.Is(lookupErr, ErrNotFound) {
		t.Errorf("refusal %v reads as absence; acceptance would treat it as a legacy attempt", lookupErr)
	}
	if !errors.Is(lookupErr, ErrRepositoryUntrusted) {
		t.Errorf("refusal = %v, want %v", lookupErr, ErrRepositoryUntrusted)
	}
}

func TestExecutionExportAuditFieldsCrossChecked(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, tc := range []struct {
		name string
		stmt string
	}{
		{
			"evidence claimed in the body alone",
			`UPDATE execution_exports
			 SET body = json_set(body, '$.evidence_manifest_digest', 'sha256:forged')
			 WHERE invocation_id = 'inv-1'`,
		},
		{
			"commit plan claimed in the body alone",
			`UPDATE execution_exports
			 SET body = json_set(body, '$.commit_plan_present', json('true'))
			 WHERE invocation_id = 'inv-1'`,
		},
		{
			"observed base rewritten in the body alone",
			`UPDATE execution_exports
			 SET body = json_set(body, '$.observed_base_sha', 'f0rged')
			 WHERE invocation_id = 'inv-1'`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, admission := seedAdmission(t, nil)
			export, err := domain.NewExecutionExport(domain.ExecutionExportInput{
				InvocationID: admission.InvocationID, AdmissionID: admission.ID,
				ObservedBaseSHA: admission.Base.BaseSHA, HeadSHA: "cafebabe",
				ManifestDigest: "sha256:manifest",
				RecordedAt:     admission.AdmittedAt.Add(time.Hour),
			})
			if err != nil {
				t.Fatalf("NewExecutionExport: %v", err)
			}
			if err := s.Write(ctx, func(tx *WriteTx) error {
				return tx.RecordExecutionExport(ctx, export)
			}); err != nil {
				t.Fatalf("record export: %v", err)
			}
			if _, err := s.db.ExecContext(ctx, tc.stmt); err != nil {
				t.Fatalf("tamper: %v", err)
			}
			err = s.Read(ctx, func(tx *ReadTx) error {
				_, err := tx.GetExecutionExport(ctx, "inv-1")
				return err
			})
			if !errors.Is(err, errRowInconsistent) {
				t.Fatalf("read of a partially edited export = %v, want %v", err, errRowInconsistent)
			}
		})
	}
}

func TestAdmissionFailsClosedOnAnUnreadableIdentity(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, _ := seedAdmission(t, nil)

	if _, err := s.db.ExecContext(ctx,
		`UPDATE auth_identities SET body = '{"identity":{},"recorded_at":"2026-01-02T03:04:05Z"}'
		 WHERE id = 'auth-1'`); err != nil {
		t.Fatalf("corrupt the identity: %v", err)
	}

	err := s.Read(ctx, func(tx *ReadTx) error {
		_, err := tx.GetExecutionAdmission(ctx, "inv-1")
		return err
	})
	if err == nil {
		t.Fatal("an admission naming an unreadable identity reconstructed")
	}
	if !errors.Is(err, domain.ErrEmptyID) {
		t.Fatalf("read = %v, want the identity's own validation failure", err)
	}
}

func TestRunAdmissionRecordsReadOnlyTheirRunsRows(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, admission := seedAdmission(t, nil)

	otherRun := domain.Run{
		ID:           "run-2",
		ProjectID:    "proj-1",
		SpecDigest:   "sha256:spec",
		PolicyDigest: "sha256:policy",
	}
	if err := s.Write(ctx, func(tx *WriteTx) error {
		return tx.PutRun(ctx, otherRun)
	}); err != nil {
		t.Fatalf("seed second run: %v", err)
	}
	if _, err := s.db.ExecContext(ctx,
		`INSERT INTO execution_admissions
		   (invocation_id, id, run_id, stage_id, attempt_id, operating_mode, auth_identity_id,
		    agent_digest, enrollment_id, enrollment_generation, execution_host_id, admitted_at, body)
		 SELECT 'inv-other', 'adm-other', ?, stage_id, attempt_id, operating_mode, auth_identity_id,
		        agent_digest, enrollment_id, enrollment_generation, execution_host_id, admitted_at, 'not json'
		 FROM execution_admissions
		 WHERE invocation_id = ?`,
		otherRun.ID, admission.InvocationID); err != nil {
		t.Fatalf("seed corrupt admission: %v", err)
	}

	var got []domain.ExecutionAdmission
	if err := s.Read(ctx, func(tx *ReadTx) error {
		var err error
		got, err = tx.ListRunExecutionAdmissionRecords(ctx, admission.RunID)
		return err
	}); err != nil {
		t.Fatalf("read %s admissions with corrupt row on another run: %v", admission.RunID, err)
	}
	if len(got) != 1 || got[0].ID != admission.ID || got[0].InvocationID != admission.InvocationID {
		t.Fatalf("read %s admissions = %+v, want only %s (%s)",
			admission.RunID, got, admission.ID, admission.InvocationID)
	}

	err := s.Read(ctx, func(tx *ReadTx) error {
		_, err := tx.ListRunExecutionAdmissionRecords(ctx, otherRun.ID)
		return err
	})
	if err == nil {
		t.Fatal("read of a run with a corrupt admission succeeded")
	}

	rows, err := s.db.QueryContext(ctx, "EXPLAIN QUERY PLAN "+listRunExecutionAdmissionsSQL, admission.RunID)
	if err != nil {
		t.Fatalf("explain query plan: %v", err)
	}
	defer func() { _ = rows.Close() }()
	var (
		details []string
		usedIdx bool
	)
	for rows.Next() {
		var (
			id, parent, notused int
			detail              string
		)
		if err := rows.Scan(&id, &parent, &notused, &detail); err != nil {
			t.Fatalf("scan query plan: %v", err)
		}
		details = append(details, detail)
		if strings.Contains(detail, "USING INDEX execution_admissions_run") {
			usedIdx = true
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate query plan: %v", err)
	}
	if !usedIdx {
		t.Fatalf("query plan %q does not use execution_admissions_run", details)
	}
}
