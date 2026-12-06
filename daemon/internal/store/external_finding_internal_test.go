package store

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

const (
	externalReviewerID    = int64(41)
	externalReviewerLogin = "codex[bot]"
)

func externalFindingOn(t *testing.T, runID domain.RunID, head string) domain.Finding {
	t.Helper()
	finding, err := domain.NewExternalFinding(domain.ExternalFindingInput{
		RunID: runID, Forge: domain.ExternalReviewForgeGitHub,
		ReviewerAccountID: externalReviewerID, ReviewerLogin: externalReviewerLogin,
		ThreadID: "PRRT_kwDOexample", HeadSHA: head,
		Severity: domain.FindingSeverityP1,
		Location: &domain.FindingLocation{Path: "daemon/main.go", StartLine: 42, EndLine: 42},
		Message:  "unchecked error", RawText: "P1: the error return is dropped",
		CreatedAt: reentryAt,
	})
	if err != nil {
		t.Fatal(err)
	}
	return finding
}

func putExternalFinding(t *testing.T, st *Store, finding domain.Finding) {
	t.Helper()
	ctx := context.Background()
	if err := st.Write(ctx, func(tx *WriteTx) error { return tx.PutExternalFinding(ctx, finding) }); err != nil {
		t.Fatal(err)
	}
}

func reviewerEntry(accountID int64, login string) domain.ExternalReviewer {
	return domain.ExternalReviewer{
		Forge: domain.ExternalReviewForgeGitHub, AccountID: accountID, Login: login,
		Authority: domain.ExternalReviewDriveRound,
	}
}

func activateProfile(
	t *testing.T, st *Store, repo string, repositoryID int64, at time.Time, reviewers ...domain.ExternalReviewer,
) domain.AutomationTrustProfile {
	t.Helper()
	profile, err := domain.NewAutomationTrustProfile(domain.AutomationTrustProfileInput{
		Repo: repo, RepositoryID: repositoryID,
		PRExecution:                domain.PRExecutionAuditedSameRepo,
		CandidateAutomationChanges: domain.AutomationChangesBlocked,
		PRGitHubTokenPermissions:   domain.TokenPermissionsReadOnly,
		CommitPlan:                 domain.CommitPlanSingleCommit,
		MessageRuleset:             domain.MessageRulesetGitHub1,
		WorkflowAuditDigest:        "sha256:workflow-audit",
		Review:                     domain.ReviewSettings{Mode: domain.ReviewFreesideInvoked, ConfigDigest: "sha256:review-config"},
		ExternalReviewers:          reviewers,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := st.WriteInternal(ctx, func(tx *InternalTx) error {
		if err := tx.RecordInactiveTrustProfile(ctx, profile, at); err != nil {
			return err
		}
		return tx.ActivateTrustProfile(ctx, repo, profile.ProfileDigest, at)
	}); err != nil {
		t.Fatal(err)
	}
	return profile
}

func admittedRead(st *Store, id domain.FindingID) (domain.Finding, error) {
	ctx := context.Background()
	var finding domain.Finding
	err := st.Read(ctx, func(tx *ReadTx) error {
		var err error
		finding, err = tx.GetAdmittedExternalFinding(ctx, id)
		return err
	})
	return finding, err
}

func TestExternalFindingWriteDoor(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := seedReadyItemBinding(t, "feat/meaningful-task", reentryBase1, reentryHead1)
	external := externalFindingOn(t, f.run.ID, reentryHead1)

	if err := f.st.Write(ctx, func(tx *WriteTx) error { return tx.PutFinding(ctx, external) }); !errors.Is(err, domain.ErrExternalFindingQuarantined) {
		t.Fatalf("PutFinding of an external finding: %v, want ErrExternalFindingQuarantined", err)
	}
	putExternalFinding(t, f.st, external)
	putExternalFinding(t, f.st, external)

	edited := externalFindingOn(t, f.run.ID, reentryHead1)
	edited, err := domain.NewExternalFinding(domain.ExternalFindingInput{
		RunID: f.run.ID, Forge: domain.ExternalReviewForgeGitHub,
		ReviewerAccountID: externalReviewerID, ReviewerLogin: externalReviewerLogin,
		ThreadID: edited.External.ThreadID, HeadSHA: reentryHead1,
		Message: "unchecked error", RawText: "P1: the error return is dropped (edited)", CreatedAt: reentryAt,
	})
	if err != nil {
		t.Fatal(err)
	}
	putExternalFinding(t, f.st, edited)

	if err := f.st.Read(ctx, func(tx *ReadTx) error {
		got, err := tx.GetFinding(ctx, external.ID)
		if err != nil {
			return err
		}
		if !reflect.DeepEqual(got, external) {
			t.Fatalf("stored external finding = %+v, want %+v", got, external)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	native := domain.Finding{
		ID: "find-native", RunID: f.run.ID, Source: "codex_github", Message: "m", RawText: "r", CreatedAt: reentryAt,
	}
	if err := f.st.Write(ctx, func(tx *WriteTx) error { return tx.PutExternalFinding(ctx, native) }); !errors.Is(err, domain.ErrExternalFindingInconsistent) {
		t.Fatalf("PutExternalFinding of a native finding: %v, want ErrExternalFindingInconsistent", err)
	}
}

func TestAdmittedExternalFindingRegatesActiveProfile(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := seedReadyItemBinding(t, "feat/meaningful-task", reentryBase1, reentryHead1)
	repo, repositoryID := f.binding.Repo, f.binding.RepositoryID
	external := externalFindingOn(t, f.run.ID, reentryHead1)
	putExternalFinding(t, f.st, external)

	requireRefused := func(t *testing.T, when string) {
		t.Helper()
		if _, err := admittedRead(f.st, external.ID); !errors.Is(err, domain.ErrExternalReviewNotAdmitted) {
			t.Fatalf("admitted read %s: %v, want ErrExternalReviewNotAdmitted", when, err)
		}
		if err := f.st.Read(ctx, func(tx *ReadTx) error {
			_, err := tx.GetFinding(ctx, external.ID)
			return err
		}); err != nil {
			t.Fatalf("history read %s: %v", when, err)
		}
	}

	requireRefused(t, "with no active profile")
	at := reentryAt
	next := func() time.Time { at = at.Add(time.Minute); return at }

	activateProfile(t, f.st, repo, repositoryID, next())
	requireRefused(t, "under a profile with no allowlist")

	activateProfile(t, f.st, repo, repositoryID, next(), reviewerEntry(900, "maintainer"))
	requireRefused(t, "under a profile listing someone else")

	activateProfile(t, f.st, repo, repositoryID, next(), reviewerEntry(externalReviewerID, "codex-renamed[bot]"))
	requireRefused(t, "after the listed account was renamed")

	activateProfile(t, f.st, repo, repositoryID, next(), reviewerEntry(externalReviewerID+1, externalReviewerLogin))
	requireRefused(t, "when another account holds the login")

	activateProfile(t, f.st, repo, repositoryID+1, next(), reviewerEntry(externalReviewerID, externalReviewerLogin))
	requireRefused(t, "under a profile for another repository ID")

	admitting := activateProfile(t, f.st, repo, repositoryID, next(), reviewerEntry(externalReviewerID, externalReviewerLogin))
	got, err := admittedRead(f.st, external.ID)
	if err != nil {
		t.Fatalf("admitted read under a listing profile: %v", err)
	}
	if !reflect.DeepEqual(got, external) {
		t.Fatalf("admitted finding = %+v, want %+v", got, external)
	}

	activateProfile(t, f.st, repo, repositoryID, next())
	requireRefused(t, "after the owner removed the reviewer")

	if err := f.st.WriteInternal(ctx, func(tx *InternalTx) error {
		return tx.ActivateTrustProfile(ctx, repo, admitting.ProfileDigest, next())
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := admittedRead(f.st, external.ID); err != nil {
		t.Fatalf("admitted read after re-activation: %v", err)
	}

	native := domain.Finding{
		ID: "find-native", RunID: f.run.ID, Source: "codex_github", Message: "m", RawText: "r", CreatedAt: reentryAt,
	}
	if err := f.st.Write(ctx, func(tx *WriteTx) error { return tx.PutFinding(ctx, native) }); err != nil {
		t.Fatal(err)
	}
	if _, err := admittedRead(f.st, native.ID); !errors.Is(err, domain.ErrExternalFindingInconsistent) {
		t.Fatalf("admitted read of a native finding: %v, want ErrExternalFindingInconsistent", err)
	}
	if _, err := admittedRead(f.st, "external-unknown"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("admitted read of an unknown finding: %v, want ErrNotFound", err)
	}
}

func TestAdmittedExternalFindingNeedsAPublishedBinding(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := seedReadyItemBinding(t, "feat/meaningful-task", reentryBase1, reentryHead1)
	activateProfile(t, f.st, f.binding.Repo, f.binding.RepositoryID, reentryAt,
		reviewerEntry(externalReviewerID, externalReviewerLogin))
	unpublished := domain.Run{ID: "run-unpublished", ProjectID: f.run.ProjectID, SpecDigest: "sha256:spec", PolicyDigest: "sha256:policy"}
	if err := f.st.Write(ctx, func(tx *WriteTx) error { return tx.PutRun(ctx, unpublished) }); err != nil {
		t.Fatal(err)
	}
	stray := externalFindingOn(t, unpublished.ID, reentryHead1)
	putExternalFinding(t, f.st, stray)
	if _, err := admittedRead(f.st, stray.ID); err == nil {
		t.Fatal("admitted an external finding on a run with no published binding")
	}
}

func TestExternalFindingQuarantine(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := seedReadyItemBinding(t, "feat/meaningful-task", reentryBase1, reentryHead1)
	activateProfile(t, f.st, f.binding.Repo, f.binding.RepositoryID, reentryAt,
		reviewerEntry(externalReviewerID, externalReviewerLogin))
	external := externalFindingOn(t, f.run.ID, reentryHead1)
	relabelled := external
	relabelled.External, relabelled.Source = nil, "codex_github"

	clean := internalRoutedCandidate(t, f.run.ID, "review-quarantine-1", 1, nil, reentryAt)
	if err := f.st.Write(ctx, func(tx *WriteTx) error { return tx.PutReviewRecord(ctx, clean, nil) }); err != nil {
		t.Fatal(err)
	}
	routed := internalRoutedCandidate(t, f.run.ID, "review-quarantine-2", 2,
		[]domain.FindingID{external.ID}, reentryAt.Add(time.Minute))
	shadow := internalShadowRecord(t, f.run.ID, external.ID)
	shadow.CompletedAt = reentryAt
	shadowRelabelled := relabelled
	shadowRelabelled.Source = string(shadow.Source)

	for _, stored := range []bool{false, true} {
		name := "before the external finding is stored"
		if stored {
			name = "after the external finding is stored"
			putExternalFinding(t, f.st, external)
		}
		t.Run(name, func(t *testing.T) {
			if err := f.st.Write(ctx, func(tx *WriteTx) error {
				return tx.PutReviewRecord(ctx, routed, []domain.Finding{external})
			}); !errors.Is(err, domain.ErrExternalFindingQuarantined) {
				t.Fatalf("review record with an external finding: %v, want ErrExternalFindingQuarantined", err)
			}
			if err := f.st.Write(ctx, func(tx *WriteTx) error {
				return tx.PutShadowReviewRecord(ctx, shadow, []domain.Finding{external})
			}); !errors.Is(err, domain.ErrExternalFindingQuarantined) {
				t.Fatalf("shadow review record with an external finding: %v, want ErrExternalFindingQuarantined", err)
			}
			if !stored {
				return
			}
			if err := f.st.Write(ctx, func(tx *WriteTx) error {
				return tx.PutReviewRecord(ctx, routed, []domain.Finding{relabelled})
			}); !errors.Is(err, ErrImmutableConflict) {
				t.Fatalf("review record relinking a stored external finding: %v, want ErrImmutableConflict", err)
			}
			if err := f.st.Write(ctx, func(tx *WriteTx) error {
				return tx.PutShadowReviewRecord(ctx, shadow, []domain.Finding{shadowRelabelled})
			}); !errors.Is(err, ErrImmutableConflict) {
				t.Fatalf("shadow review record relinking a stored external finding: %v, want ErrImmutableConflict", err)
			}
		})
	}
	var linked int
	if err := f.st.db.QueryRowContext(ctx, `SELECT
		(SELECT COUNT(*) FROM review_record_findings WHERE finding_id = ?1) +
		(SELECT COUNT(*) FROM shadow_review_record_findings WHERE finding_id = ?1)`, external.ID).Scan(&linked); err != nil {
		t.Fatal(err)
	}
	if linked != 0 {
		t.Fatalf("external finding is linked to %d review records", linked)
	}

	observation := domain.NativeReviewObservation{
		Repo: f.binding.Repo, RepositoryID: f.binding.RepositoryID, PRNumber: f.binding.PRNumber,
		Provider: domain.NativeReviewCodexGitHub, Kind: domain.NativeReviewFindings,
		NativeID: 900100, AuthorLogin: externalReviewerLogin,
		ReviewCommitSHA: reentryHead1, ReviewState: "COMMENTED", BindingHeadSHA: reentryHead1,
		SubmittedAt: reentryAt, ObservedAt: reentryAt,
		Findings: []domain.Finding{external},
	}
	if err := f.st.WriteInternal(ctx, func(tx *InternalTx) error {
		_, err := tx.AppendNativeReviewObservation(ctx, observation)
		return err
	}); !errors.Is(err, domain.ErrExternalFindingQuarantined) {
		t.Fatalf("native review observation with an external finding: %v, want ErrExternalFindingQuarantined", err)
	}
}

const preExternalFindingBody = `{"id":"find-1","run_id":"run-1","source":"codex_github","severity":"P2","location":{"path":"daemon/main.go","start_line":42,"end_line":42},"message":"unchecked error","raw_text":"err not handled","created_at":"2026-01-02T03:04:05Z"}`

func TestPreExternalFindingRowConverges(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := seedReadyItemBinding(t, "feat/meaningful-task", reentryBase1, reentryHead1)
	run := domain.Run{ID: "run-1", ProjectID: f.run.ProjectID, SpecDigest: "sha256:spec", PolicyDigest: "sha256:policy"}
	if err := f.st.Write(ctx, func(tx *WriteTx) error { return tx.PutRun(ctx, run) }); err != nil {
		t.Fatal(err)
	}
	if _, err := f.st.db.ExecContext(ctx,
		`INSERT INTO findings (id, run_id, entity_version, as_of_revision, body) VALUES (?, ?, 1, 1, ?)`,
		"find-1", "run-1", preExternalFindingBody); err != nil {
		t.Fatalf("insert pre-change finding row: %v", err)
	}
	var stored domain.Finding
	if err := f.st.Read(ctx, func(tx *ReadTx) error {
		var err error
		stored, err = tx.GetFinding(ctx, "find-1")
		return err
	}); err != nil {
		t.Fatalf("pre-change finding read: %v", err)
	}
	if stored.External != nil {
		t.Fatalf("pre-change finding carries external provenance %+v", stored.External)
	}
	if err := f.st.Write(ctx, func(tx *WriteTx) error { return tx.PutFinding(ctx, stored) }); err != nil {
		t.Fatalf("replayed write of a pre-change finding: %v", err)
	}
}

func externalFindingBy(
	t *testing.T, runID domain.RunID, head string, accountID int64, login, thread string, at time.Time,
) domain.Finding {
	t.Helper()
	finding, err := domain.NewExternalFinding(domain.ExternalFindingInput{
		RunID: runID, Forge: domain.ExternalReviewForgeGitHub,
		ReviewerAccountID: accountID, ReviewerLogin: login,
		ThreadID: thread, HeadSHA: head,
		Message: "unchecked error", RawText: "P2: " + thread, CreatedAt: at,
	})
	if err != nil {
		t.Fatal(err)
	}
	return finding
}

func findingIDs(findings []domain.Finding) []domain.FindingID {
	ids := make([]domain.FindingID, len(findings))
	for i, finding := range findings {
		ids[i] = finding.ID
	}
	return ids
}

func TestListExternalFindings(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := seedExternalReview(t, externalReviewOptions{leaveOpen: true})
	list := func() ([]domain.Finding, error) {
		var out []domain.Finding
		err := f.st.Read(ctx, func(tx *ReadTx) (err error) {
			out, err = tx.ListExternalFindings(ctx, f.run.ID)
			return err
		})
		return out, err
	}
	later := externalFindingBy(t, f.run.ID, reentryHead1,
		externalReviewerID, externalReviewerLogin, "review_comment/2", reentryAt.Add(time.Minute))
	unlisted := externalFindingBy(t, f.run.ID, reentryHead2,
		900, "passer-by", "review_comment/3", reentryAt.Add(-time.Minute))
	otherRun := f.run
	otherRun.ID, otherRun.Stages = "run-other", nil
	native := domain.Finding{
		ID: "find-native", RunID: f.run.ID, Source: "codex_github", Message: "m", RawText: "r", CreatedAt: reentryAt,
	}
	if err := f.st.Write(ctx, func(tx *WriteTx) error {
		if err := tx.PutRun(ctx, otherRun); err != nil {
			return err
		}
		if err := tx.PutFinding(ctx, native); err != nil {
			return err
		}
		for _, finding := range []domain.Finding{
			later, unlisted,
			externalFindingBy(t, otherRun.ID, reentryHead1,
				externalReviewerID, externalReviewerLogin, "review_comment/4", reentryAt),
		} {
			if err := tx.PutExternalFinding(ctx, finding); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	got, err := list()
	want := []domain.FindingID{unlisted.ID, f.finding.ID, later.ID}
	if err != nil || !reflect.DeepEqual(findingIDs(got), want) {
		t.Fatalf("ListExternalFindings = %v, %v; want %v", findingIDs(got), err, want)
	}

	if _, err := f.st.db.ExecContext(ctx, `UPDATE findings SET body = '{' WHERE id = ?`, native.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := list(); err == nil {
		t.Fatal("a damaged finding row of the run was skipped")
	}
}

func TestExternalReviewCycleFindings(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := seedExternalReview(t, externalReviewOptions{})
	second := externalFindingBy(t, f.run.ID, reentryHead1,
		externalReviewerID, externalReviewerLogin, "review_comment/2", reentryAt.Add(time.Minute))
	for _, finding := range []domain.Finding{
		second,
		externalFindingBy(t, f.run.ID, reentryHead1, 900, "passer-by", "review_comment/3", reentryAt),
		externalFindingBy(t, f.run.ID, reentryHead1, externalReviewerID, "codex-renamed[bot]", "review_comment/4", reentryAt),
		externalFindingBy(t, f.run.ID, reentryHead2, externalReviewerID, externalReviewerLogin, "review_comment/5", reentryAt),
	} {
		putExternalFinding(t, f.st, finding)
	}
	if err := f.record(t, f.authority); err != nil {
		t.Fatal(err)
	}
	cycle := func(publication domain.InvocationID) ([]domain.Finding, error) {
		var out []domain.Finding
		err := f.st.Read(ctx, func(tx *ReadTx) (err error) {
			out, err = tx.ExternalReviewCycleFindings(ctx, f.run.ID, publication)
			return err
		})
		return out, err
	}
	want := []domain.FindingID{f.finding.ID, second.ID}
	got, err := cycle(f.authority.PublicationID())
	if err != nil || !reflect.DeepEqual(findingIDs(got), want) {
		t.Fatalf("cycle findings = %v, %v; want %v", findingIDs(got), err, want)
	}

	activateProfile(t, f.st, f.binding.Repo, f.binding.RepositoryID, reentryAt.Add(time.Hour),
		reviewerEntry(900, "passer-by"))
	got, err = cycle(f.authority.PublicationID())
	if err != nil || !reflect.DeepEqual(findingIDs(got), want) {
		t.Fatalf("cycle findings after an allowlist edit = %v, %v; want %v", findingIDs(got), err, want)
	}

	if _, err := cycle("publish-reentry-unknown"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("an unsealed cycle: %v, want ErrNotFound", err)
	}
}

func TestExternalReviewCycleFindingsRefusesOtherOrigins(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := seedReentry(t, domain.ReadinessInvalidationBaseAdvanced, reentryOptions{})
	if err := r.record(t, r.authority); err != nil {
		t.Fatal(err)
	}
	err := r.st.Read(ctx, func(tx *ReadTx) error {
		_, err := tx.ExternalReviewCycleFindings(ctx, r.run.ID, r.authority.PublicationID())
		return err
	})
	if !errors.Is(err, domain.ErrParentKeyMismatch) {
		t.Fatalf("a readiness re-entry: %v, want ErrParentKeyMismatch", err)
	}
}
