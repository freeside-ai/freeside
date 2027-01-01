package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec/fake"
)

func seedFindingDisposition(t *testing.T) (*Store, domain.ReviewDispositionRecord, domain.Finding) {
	t.Helper()
	ctx := context.Background()
	st := openTemplateStoreAt(t, t.TempDir()+"/store.db", Options{})
	run := domain.Run{ID: "run-tamper", ProjectID: "project-1", SpecDigest: "sha256:spec", PolicyDigest: "sha256:policy"}
	at := time.Date(2026, 8, 10, 12, 0, 0, 0, time.UTC)
	finding := domain.Finding{ID: "finding-tamper", RunID: run.ID, Source: "codex", CreatedAt: at}
	record, err := domain.NewReviewRecord(domain.ReviewRecord{
		InvocationID: "review-tamper-1", RunID: run.ID, Round: 1,
		Admission:           fake.RecordAdmission(domain.RoleReviewer, run.ID, "review-tamper-1"),
		ConfigurationDigest: domain.Digest("sha256:" + strings.Repeat("c", 64)),
		InstructionDigest:   domain.Digest("sha256:" + strings.Repeat("d", 64)),
		BaseSHA:             "base", HeadSHA: "head", CompletedAt: at,
		CompletionEvidence: domain.Digest("sha256:" + strings.Repeat("e", 64)),
		Outcome:            domain.ReviewFindings, FindingIDs: []domain.FindingID{finding.ID},
	})
	if err != nil {
		t.Fatal(err)
	}
	remediation, err := domain.NewReviewRecord(domain.ReviewRecord{
		InvocationID: "review-tamper-2", RunID: run.ID, Round: 2,
		Admission:           fake.RecordAdmission(domain.RoleReviewer, run.ID, "review-tamper-2"),
		ConfigurationDigest: domain.Digest("sha256:" + strings.Repeat("c", 64)),
		InstructionDigest:   domain.Digest("sha256:" + strings.Repeat("d", 64)),
		BaseSHA:             "base", HeadSHA: "remediated-head", CompletedAt: at.Add(time.Minute),
		CompletionEvidence: domain.Digest("sha256:" + strings.Repeat("e", 64)),
		Outcome:            domain.ReviewClean,
	})
	if err != nil {
		t.Fatal(err)
	}
	disposition := domain.ReviewDispositionRecord{
		FindingID: finding.ID, RunID: run.ID, Round: 1,
		Disposition: domain.ReviewDispositionFixed, Reason: "fixed",
		RemediationInvocationID: remediation.InvocationID, CreatedAt: at,
	}
	if err := st.Write(ctx, func(tx *WriteTx) error {
		if err := tx.PutRun(ctx, run); err != nil {
			return err
		}
		if err := tx.PutReviewRecord(ctx, record, []domain.Finding{finding}); err != nil {
			return err
		}
		if err := tx.PutReviewRecord(ctx, remediation, nil); err != nil {
			return err
		}
		return tx.PutFindingDisposition(ctx, disposition)
	}); err != nil {
		t.Fatal(err)
	}
	return st, disposition, finding
}

func TestFindingDispositionReadFailsClosedOnTamper(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for name, tamper := range map[string]func(*Store, domain.Finding) error{
		"copied column": func(st *Store, _ domain.Finding) error {
			_, err := st.db.ExecContext(ctx, `UPDATE finding_dispositions SET reason = 'forged'`)
			return err
		},
		"review membership": func(st *Store, finding domain.Finding) error {
			foreign := finding
			foreign.ID = "finding-other"
			if err := st.Write(ctx, func(tx *WriteTx) error { return tx.PutFinding(ctx, foreign) }); err != nil {
				return err
			}
			_, err := st.db.ExecContext(ctx,
				`UPDATE review_record_findings SET finding_id = ? WHERE finding_id = ?`, foreign.ID, finding.ID)
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			st, disposition, finding := seedFindingDisposition(t)
			if err := tamper(st, finding); err != nil {
				t.Fatal(err)
			}
			err := st.Read(ctx, func(tx *ReadTx) error {
				_, err := tx.GetFindingDisposition(ctx, disposition.FindingID, disposition.Round)
				return err
			})
			if err == nil || (!errors.Is(err, errRowInconsistent) && !errors.Is(err, domain.ErrParentKeyMismatch)) {
				t.Fatalf("tampered disposition read = %v", err)
			}
		})
	}
}

func TestFindingDispositionReadRejectsLegacyReasonOnlyRecord(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, disposition, _ := seedFindingDisposition(t)
	if _, err := st.db.ExecContext(ctx, `DELETE FROM finding_dispositions`); err != nil {
		t.Fatal(err)
	}
	disposition.Disposition = domain.ReviewDispositionDeclined
	disposition.RemediationInvocationID = ""
	disposition.Reason = "legacy prose cites sha256:deadbeef"
	body, err := json.Marshal(disposition)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.db.ExecContext(ctx, putFindingDispositionSQL,
		disposition.FindingID, disposition.RunID, disposition.Round,
		disposition.Disposition, disposition.Reason, disposition.RemediationInvocationID,
		formatTime(disposition.CreatedAt), reviewBodyDigest(string(body)), string(body)); err != nil {
		t.Fatalf("insert legacy row: %v", err)
	}
	err = st.Read(ctx, func(tx *ReadTx) error {
		_, err := tx.ListFindingDispositions(ctx, disposition.RunID)
		return err
	})
	if !errors.Is(err, domain.ErrEmptyField) {
		t.Fatalf("legacy reason-only disposition read = %v, want ErrEmptyField", err)
	}
}

func TestFindingDispositionTriggerRejectsUnlistedFinding(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, disposition, finding := seedFindingDisposition(t)
	foreign := finding
	foreign.ID = "finding-unlisted"
	if err := st.Write(ctx, func(tx *WriteTx) error { return tx.PutFinding(ctx, foreign) }); err != nil {
		t.Fatal(err)
	}
	disposition.FindingID = foreign.ID
	body, err := encode(disposition)
	if err != nil {
		t.Fatal(err)
	}
	_, err = st.db.ExecContext(ctx, putFindingDispositionSQL,
		disposition.FindingID, disposition.RunID, disposition.Round,
		disposition.Disposition, disposition.Reason, disposition.RemediationInvocationID,
		formatTime(disposition.CreatedAt),
		reviewBodyDigest(body), body)
	if err == nil {
		t.Fatal("direct SQL inserted a disposition for a finding absent from the review round")
	}
	if _, err := st.db.ExecContext(ctx,
		`UPDATE review_record_findings SET finding_id = ? WHERE finding_id = ?`,
		foreign.ID, finding.ID); err != nil {
		t.Fatal(err)
	}
	_, err = st.db.ExecContext(ctx, putFindingDispositionSQL,
		disposition.FindingID, disposition.RunID, disposition.Round,
		disposition.Disposition, disposition.Reason, disposition.RemediationInvocationID,
		formatTime(disposition.CreatedAt),
		reviewBodyDigest(body), body)
	if err == nil {
		t.Fatal("direct SQL trusted a bridge row that disagreed with the review body")
	}

	otherRun := domain.Run{
		ID: "run-cross", ProjectID: "project-1",
		SpecDigest: "sha256:spec", PolicyDigest: "sha256:policy",
	}
	crossRunFinding := finding
	crossRunFinding.ID = "finding-cross-run"
	crossRunFinding.RunID = otherRun.ID
	if err := st.Write(ctx, func(tx *WriteTx) error {
		if err := tx.PutRun(ctx, otherRun); err != nil {
			return err
		}
		return tx.PutFinding(ctx, crossRunFinding)
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.db.ExecContext(ctx,
		`UPDATE review_record_findings SET finding_id = ? WHERE finding_id = ?`,
		crossRunFinding.ID, foreign.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := st.db.ExecContext(ctx,
		`UPDATE review_records SET body = json_set(body, '$.finding_ids', json_array(?))`,
		crossRunFinding.ID); err != nil {
		t.Fatal(err)
	}
	disposition.FindingID = crossRunFinding.ID
	body, err = encode(disposition)
	if err != nil {
		t.Fatal(err)
	}
	_, err = st.db.ExecContext(ctx, putFindingDispositionSQL,
		disposition.FindingID, disposition.RunID, disposition.Round,
		disposition.Disposition, disposition.Reason, disposition.RemediationInvocationID,
		formatTime(disposition.CreatedAt),
		reviewBodyDigest(body), body)
	if err == nil {
		t.Fatal("direct SQL rebound a cross-run finding into a review round")
	}
}

func TestFindingDispositionTriggerRejectsUnboundRemediationBase(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, _, finding := seedFindingDisposition(t)
	at := time.Date(2026, 8, 10, 12, 1, 0, 0, time.UTC)
	record, err := domain.NewReviewRecord(domain.ReviewRecord{
		InvocationID: "review-base-tamper-3", RunID: finding.RunID, Round: 3,
		Admission:           fake.RecordAdmission(domain.RoleReviewer, finding.RunID, "review-base-tamper-3"),
		ConfigurationDigest: domain.Digest("sha256:" + strings.Repeat("c", 64)),
		InstructionDigest:   domain.Digest("sha256:" + strings.Repeat("d", 64)),
		BaseSHA:             "base", HeadSHA: "head-2", CompletedAt: at,
		CompletionEvidence: domain.Digest("sha256:" + strings.Repeat("e", 64)),
		Outcome:            domain.ReviewFindings, FindingIDs: []domain.FindingID{finding.ID},
	})
	if err != nil {
		t.Fatal(err)
	}
	remediation := record
	remediation.InvocationID = "review-base-tamper-4"
	remediation.Admission = fake.RecordAdmission(domain.RoleReviewer, remediation.RunID, remediation.InvocationID)
	remediation.Round = 4
	remediation.BaseSHA = "other-base"
	remediation.HeadSHA = "head-3"
	remediation.CompletedAt = at.Add(time.Minute)
	if err := remediation.Validate(); err != nil {
		t.Fatal(err)
	}
	if err := st.Write(ctx, func(tx *WriteTx) error {
		if err := tx.PutReviewRecord(ctx, record, []domain.Finding{finding}); err != nil {
			return err
		}
		return tx.PutReviewRecord(ctx, remediation, []domain.Finding{finding})
	}); err != nil {
		t.Fatal(err)
	}
	disposition := domain.ReviewDispositionRecord{
		FindingID: finding.ID, RunID: finding.RunID, Round: 3,
		Disposition: domain.ReviewDispositionFixed, Reason: "fixed",
		RemediationInvocationID: remediation.InvocationID, CreatedAt: at,
	}
	body, err := encode(disposition)
	if err != nil {
		t.Fatal(err)
	}
	_, err = st.db.ExecContext(ctx, putFindingDispositionSQL,
		disposition.FindingID, disposition.RunID, disposition.Round,
		disposition.Disposition, disposition.Reason, disposition.RemediationInvocationID,
		formatTime(disposition.CreatedAt),
		reviewBodyDigest(body), body)
	if err == nil {
		t.Fatal("direct SQL accepted a remediation review on a different base")
	}
}

func TestFindingDispositionReplayRejectsCopiedColumnTamper(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, disposition, _ := seedFindingDisposition(t)
	if _, err := st.db.ExecContext(ctx, `UPDATE finding_dispositions SET reason = 'forged'`); err != nil {
		t.Fatal(err)
	}
	err := st.Write(ctx, func(tx *WriteTx) error {
		return tx.PutFindingDisposition(ctx, disposition)
	})
	if !errors.Is(err, errRowInconsistent) {
		t.Fatalf("replay over copied-column tamper = %v, want row inconsistency", err)
	}
}

func TestListFindingDispositionsReadsOnlyItsRunsRows(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openScopedReadStore(t)
	seedRun := func(runID domain.RunID, roundFindings ...[]domain.FindingID) {
		t.Helper()
		reviewID := func(round int) domain.InvocationID {
			return domain.InvocationID(fmt.Sprintf("review-%s-%d", runID, round))
		}
		if err := st.Write(ctx, func(tx *WriteTx) error {
			for i, ids := range roundFindings {
				findings := make([]domain.Finding, len(ids))
				for j, id := range ids {
					findings[j] = domain.Finding{ID: id, RunID: runID, Source: "codex", CreatedAt: scopedReadAt}
				}
				if err := tx.PutReviewRecord(ctx,
					scopedReviewRecord(t, runID, reviewID(i+1), i+1, ids...), findings); err != nil {
					return err
				}
			}
			last := len(roundFindings) + 1
			return tx.PutReviewRecord(ctx, scopedReviewRecord(t, runID, reviewID(last), last), nil)
		}); err != nil {
			t.Fatal(err)
		}
	}
	fixed := func(runID domain.RunID, findingID domain.FindingID, round int) domain.ReviewDispositionRecord {
		return domain.ReviewDispositionRecord{
			FindingID: findingID, RunID: runID, Round: round,
			Disposition: domain.ReviewDispositionFixed, Reason: "fixed",
			RemediationInvocationID: domain.InvocationID(fmt.Sprintf("review-%s-%d", runID, round+1)),
			CreatedAt:               scopedReadAt,
		}
	}
	seedRun(scopedFirstRun, []domain.FindingID{"finding-b", "finding-c"}, []domain.FindingID{"finding-a"})
	seedRun(scopedSecondRun, []domain.FindingID{"finding-d", "finding-legacy"})
	first := []domain.ReviewDispositionRecord{
		fixed(scopedFirstRun, "finding-b", 1),
		fixed(scopedFirstRun, "finding-c", 1),
		fixed(scopedFirstRun, "finding-a", 2),
	}
	second := []domain.ReviewDispositionRecord{fixed(scopedSecondRun, "finding-d", 1)}
	if err := st.Write(ctx, func(tx *WriteTx) error {
		for _, disposition := range []domain.ReviewDispositionRecord{first[2], second[0], first[1], first[0]} {
			if err := tx.PutFindingDisposition(ctx, disposition); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	requireRunScopedList(t, st, (*ReadTx).ListFindingDispositions, first, second, func() {
		legacy := domain.ReviewDispositionRecord{
			FindingID: "finding-legacy", RunID: scopedSecondRun, Round: 1,
			Disposition: domain.ReviewDispositionDeclined, Reason: "legacy prose cites sha256:deadbeef",
			CreatedAt: scopedReadAt,
		}
		body, err := json.Marshal(legacy)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.db.ExecContext(ctx, putFindingDispositionSQL,
			legacy.FindingID, legacy.RunID, legacy.Round, legacy.Disposition, legacy.Reason,
			legacy.RemediationInvocationID, formatTime(legacy.CreatedAt),
			reviewBodyDigest(string(body)), string(body)); err != nil {
			t.Fatal(err)
		}
	})
}

func TestGetFindingDispositionRejectsKeyOmissionTamper(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for name, prepareAndTamper := range map[string]func(*Store, domain.ReviewDispositionRecord, domain.Finding) error{
		"finding_id": func(st *Store, disposition domain.ReviewDispositionRecord, finding domain.Finding) error {
			foreign := finding
			foreign.ID = "finding-moved-key"
			if err := st.Write(ctx, func(tx *WriteTx) error { return tx.PutFinding(ctx, foreign) }); err != nil {
				return err
			}
			_, err := st.db.ExecContext(ctx,
				`UPDATE finding_dispositions SET finding_id = ?`, foreign.ID)
			return err
		},
		"round": func(st *Store, disposition domain.ReviewDispositionRecord, finding domain.Finding) error {
			record, err := domain.NewReviewRecord(domain.ReviewRecord{
				InvocationID: "review-round-tamper-3", RunID: disposition.RunID, Round: 3,
				Admission:           fake.RecordAdmission(domain.RoleReviewer, disposition.RunID, "review-round-tamper-3"),
				ConfigurationDigest: domain.Digest("sha256:" + strings.Repeat("c", 64)),
				InstructionDigest:   domain.Digest("sha256:" + strings.Repeat("d", 64)),
				BaseSHA:             "base", HeadSHA: "head", CompletedAt: disposition.CreatedAt,
				CompletionEvidence: domain.Digest("sha256:" + strings.Repeat("e", 64)),
				Outcome:            domain.ReviewFindings, FindingIDs: []domain.FindingID{finding.ID},
			})
			if err != nil {
				return err
			}
			if err := st.Write(ctx, func(tx *WriteTx) error {
				return tx.PutReviewRecord(ctx, record, []domain.Finding{finding})
			}); err != nil {
				return err
			}
			_, err = st.db.ExecContext(ctx, `UPDATE finding_dispositions SET round = 3`)
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			st, disposition, finding := seedFindingDisposition(t)
			if err := prepareAndTamper(st, disposition, finding); err != nil {
				t.Fatal(err)
			}
			err := st.Read(ctx, func(tx *ReadTx) error {
				_, err := tx.GetFindingDisposition(ctx, disposition.FindingID, disposition.Round)
				return err
			})
			if !errors.Is(err, errRowInconsistent) {
				t.Fatalf("get after %s omission tamper = %v, want row inconsistency", name, err)
			}
		})
	}
}
