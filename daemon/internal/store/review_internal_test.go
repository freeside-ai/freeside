package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec/fake"
)

func TestReviewRecordReadRevalidatesCanonicalBody(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openTemplateStoreAt(t, t.TempDir()+"/review.db", Options{})
	run := domain.Run{
		ID: "run-review-tamper", ProjectID: "project-1",
		SpecDigest: "sha256:spec", PolicyDigest: "sha256:policy",
	}
	when := time.Date(2026, 8, 3, 12, 0, 0, 0, time.UTC)
	record, err := domain.NewReviewRecord(domain.ReviewRecord{
		InvocationID: "review-tamper-1", RunID: run.ID, Round: 1,
		Admission:           fake.RecordAdmission(domain.RoleReviewer, run.ID, "review-tamper-1"),
		ConfigurationDigest: domain.Digest("sha256:" + strings.Repeat("c", 64)),
		InstructionDigest:   domain.Digest("sha256:" + strings.Repeat("d", 64)),
		BaseSHA:             "base", HeadSHA: "head", CompletedAt: when,
		CompletionEvidence: domain.Digest("sha256:" + strings.Repeat("e", 64)),
		Outcome:            domain.ReviewClean,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Write(ctx, func(tx *WriteTx) error {
		if err := tx.PutRun(ctx, run); err != nil {
			return err
		}
		return tx.PutReviewRecord(ctx, record, nil)
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.db.ExecContext(ctx,
		`UPDATE review_records SET body = json_set(body, '$.configuration_digest', ?)
		 WHERE invocation_id = ?`, "sha256:"+strings.Repeat("f", 64), record.InvocationID); err != nil {
		t.Fatal(err)
	}
	err = st.Read(ctx, func(tx *ReadTx) error {
		_, err := tx.GetReviewRecord(ctx, record.InvocationID)
		return err
	})
	if !errors.Is(err, errRowInconsistent) {
		t.Fatalf("partially rewritten review record read = %v", err)
	}
}

const (
	scopedFirstRun  = domain.RunID("run-scoped-first")
	scopedSecondRun = domain.RunID("run-scoped-second")
	scopedEmptyRun  = domain.RunID("run-scoped-empty")
)

var scopedReadAt = time.Date(2026, 8, 11, 12, 0, 0, 0, time.UTC)

func openScopedReadStore(t *testing.T) *Store {
	t.Helper()
	ctx := context.Background()
	st := openTemplateStoreAt(t, t.TempDir()+"/scoped-read.db", Options{})
	if err := st.Write(ctx, func(tx *WriteTx) error {
		for _, id := range []domain.RunID{scopedFirstRun, scopedSecondRun, scopedEmptyRun} {
			if err := tx.PutRun(ctx, domain.Run{
				ID: id, ProjectID: "project-1", SpecDigest: "sha256:spec", PolicyDigest: "sha256:policy",
			}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return st
}

func scopedReviewRecord(
	t *testing.T, runID domain.RunID, id domain.InvocationID, round int, findingIDs ...domain.FindingID,
) domain.ReviewRecord {
	t.Helper()
	outcome := domain.ReviewClean
	if len(findingIDs) > 0 {
		outcome = domain.ReviewFindings
	}
	record, err := domain.NewReviewRecord(domain.ReviewRecord{
		InvocationID: id, RunID: runID, Round: round,
		Admission:           fake.RecordAdmission(domain.RoleReviewer, runID, id),
		ConfigurationDigest: domain.Digest("sha256:" + strings.Repeat("c", 64)),
		InstructionDigest:   domain.Digest("sha256:" + strings.Repeat("d", 64)),
		BaseSHA:             "base", HeadSHA: fmt.Sprintf("head-%d", round), CompletedAt: scopedReadAt,
		CompletionEvidence: domain.Digest("sha256:" + strings.Repeat("e", 64)),
		Outcome:            outcome, FindingIDs: findingIDs,
	})
	if err != nil {
		t.Fatal(err)
	}
	return record
}

func requireRunScopedList[T any](
	t *testing.T, st *Store,
	list func(*ReadTx, context.Context, domain.RunID) ([]T, error),
	first, second []T, addUnreadableRowToSecondRun func(),
) {
	t.Helper()
	ctx := context.Background()
	read := func(runID domain.RunID) ([]T, error) {
		var got []T
		err := st.Read(ctx, func(tx *ReadTx) error {
			var err error
			got, err = list(tx, ctx, runID)
			return err
		})
		return got, err
	}
	requireRows := func(runID domain.RunID, want []T) {
		t.Helper()
		got, err := read(runID)
		if err != nil {
			t.Fatalf("list %q: %v", runID, err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("list %q = %#v, want %#v", runID, got, want)
		}
	}
	requireRows(scopedFirstRun, first)
	requireRows(scopedSecondRun, second)
	requireRows(scopedEmptyRun, []T{})

	addUnreadableRowToSecondRun()
	requireRows(scopedFirstRun, first)
	requireRows(scopedEmptyRun, []T{})
	if got, err := read(scopedSecondRun); err == nil {
		t.Fatalf("list %q with its own unreadable row = %#v, want an error", scopedSecondRun, got)
	}
}

func TestListReviewRecordsReadsOnlyItsRunsRows(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openScopedReadStore(t)
	first := []domain.ReviewRecord{
		scopedReviewRecord(t, scopedFirstRun, "review-z", 1),
		scopedReviewRecord(t, scopedFirstRun, "review-a", 2),
	}
	second := []domain.ReviewRecord{scopedReviewRecord(t, scopedSecondRun, "review-m", 1)}
	if err := st.Write(ctx, func(tx *WriteTx) error {
		for _, record := range []domain.ReviewRecord{first[1], second[0], first[0]} {
			if err := tx.PutReviewRecord(ctx, record, nil); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	requireRunScopedList(t, st, (*ReadTx).ListReviewRecords, first, second, func() {
		if _, err := st.db.ExecContext(ctx, putReviewRecordSQL,
			"review-unreadable", scopedSecondRun, 2, "base", "head-2", domain.ReviewClean,
			formatTime(scopedReadAt), reviewBodyDigest("not json"), "not json"); err != nil {
			t.Fatal(err)
		}
	})
}

func TestListReviewFailuresReadsOnlyItsRunsRows(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openScopedReadStore(t)
	failure := func(runID domain.RunID, id domain.InvocationID, round int) domain.ReviewFailure {
		return domain.ReviewFailure{
			InvocationID: id, RunID: runID, Round: round, BaseSHA: "base", HeadSHA: "head",
			Class: domain.ReviewFailureConfiguration, Reason: "configuration refused", ObservedAt: scopedReadAt,
		}
	}
	first := []domain.ReviewFailure{
		failure(scopedFirstRun, "failure-z", 1), failure(scopedFirstRun, "failure-a", 2),
	}
	second := []domain.ReviewFailure{failure(scopedSecondRun, "failure-m", 1)}
	if err := st.Write(ctx, func(tx *WriteTx) error {
		for _, failure := range []domain.ReviewFailure{first[1], second[0], first[0]} {
			if err := tx.PutReviewFailure(ctx, failure); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	requireRunScopedList(t, st, (*ReadTx).ListReviewFailures, first, second, func() {
		if _, err := st.db.ExecContext(ctx, putReviewFailureSQL,
			"failure-unreadable", scopedSecondRun, 2, domain.ReviewFailureConfiguration,
			formatTime(scopedReadAt), reviewBodyDigest("not json"), "not json"); err != nil {
			t.Fatal(err)
		}
	})
}

func TestReviewFailureReadRevalidatesCanonicalBody(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openTemplateStoreAt(t, t.TempDir()+"/review-failure.db", Options{})
	run := domain.Run{
		ID: "run-review-failure", ProjectID: "project-1",
		SpecDigest: "sha256:spec", PolicyDigest: "sha256:policy",
	}
	failure := domain.ReviewFailure{
		InvocationID: "review-failure-tamper-1", RunID: run.ID, Round: 1,
		BaseSHA: "base", HeadSHA: "head", Class: domain.ReviewFailureConfiguration,
		Reason: "configuration refused", ObservedAt: time.Date(2026, 8, 3, 12, 0, 0, 0, time.UTC),
	}
	if err := st.Write(ctx, func(tx *WriteTx) error {
		if err := tx.PutRun(ctx, run); err != nil {
			return err
		}
		return tx.PutReviewFailure(ctx, failure)
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.db.ExecContext(ctx,
		`UPDATE review_failures SET body = json_set(body, '$.reason', 'rewritten')
		 WHERE invocation_id = ?`, failure.InvocationID); err != nil {
		t.Fatal(err)
	}
	err := st.Read(ctx, func(tx *ReadTx) error {
		_, err := tx.GetReviewFailure(ctx, failure.InvocationID)
		return err
	})
	if !errors.Is(err, errRowInconsistent) {
		t.Fatalf("partially rewritten review failure read = %v", err)
	}
}

func TestReviewRecordAttributionAtWriteAndRead(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openTemplateStoreAt(t, t.TempDir()+"/review-attribution.db", Options{})
	run := domain.Run{
		ID: "run-review-attribution", ProjectID: "project-1",
		SpecDigest: "sha256:spec", PolicyDigest: "sha256:policy",
	}
	when := time.Date(2026, 8, 3, 12, 0, 0, 0, time.UTC)
	digest := func(fill string) domain.Digest { return domain.Digest("sha256:" + strings.Repeat(fill, 64)) }
	routed := domain.ReviewRecord{
		InvocationID: "review-attribution-1", RunID: run.ID, Round: 1,
		Admission:           fake.RecordAdmission(domain.RoleReviewer, run.ID, "review-attribution-1"),
		ConfigurationDigest: digest("c"), InstructionDigest: digest("d"),
		BaseSHA: "base", HeadSHA: "head", CompletedAt: when,
		CompletionEvidence: digest("e"), Outcome: domain.ReviewClean,
	}
	shadow := domain.ShadowReviewRecord{
		InvocationID: "shadow-attribution-1", RunID: run.ID, ShadowedRound: 1,
		Source:              domain.ShadowReviewClaudeLocal,
		Admission:           fake.RecordAdmission(domain.RoleShadowReviewer, run.ID, "shadow-attribution-1"),
		ConfigurationDigest: digest("c"), InstructionDigest: digest("d"),
		BaseSHA: "base", HeadSHA: "head", CompletedAt: when,
		CompletionEvidence: digest("e"), Outcome: domain.ReviewClean,
	}
	write := func(routed domain.ReviewRecord, shadow domain.ShadowReviewRecord) (routedErr, shadowErr error) {
		routedErr = st.Write(ctx, func(tx *WriteTx) error { return tx.PutReviewRecord(ctx, routed, nil) })
		shadowErr = st.Write(ctx, func(tx *WriteTx) error { return tx.PutShadowReviewRecord(ctx, shadow, nil) })
		return routedErr, shadowErr
	}
	read := func() (gotRouted domain.ReviewRecord, gotShadow domain.ShadowReviewRecord, routedErr, shadowErr error) {
		_ = st.Read(ctx, func(tx *ReadTx) error {
			gotRouted, routedErr = tx.GetReviewRecord(ctx, routed.InvocationID)
			gotShadow, shadowErr = tx.GetShadowReviewRecord(ctx, shadow.InvocationID)
			return nil
		})
		return gotRouted, gotShadow, routedErr, shadowErr
	}
	if err := st.Write(ctx, func(tx *WriteTx) error { return tx.PutRun(ctx, run) }); err != nil {
		t.Fatal(err)
	}

	unattributed, unattributedShadow := routed, shadow
	unattributed.Admission, unattributedShadow.Admission = nil, nil
	if routedErr, shadowErr := write(unattributed, unattributedShadow); !errors.Is(routedErr, domain.ErrEmptyField) ||
		!errors.Is(shadowErr, domain.ErrEmptyField) {
		t.Fatalf("write with no admission = %v, %v", routedErr, shadowErr)
	}

	if routedErr, shadowErr := write(routed, shadow); routedErr != nil || shadowErr != nil {
		t.Fatalf("write records = %v, %v", routedErr, shadowErr)
	}
	gotRouted, gotShadow, routedErr, shadowErr := read()
	if routedErr != nil || shadowErr != nil {
		t.Fatalf("read records = %v, %v", routedErr, shadowErr)
	}
	if !reflect.DeepEqual(gotRouted, routed) || !reflect.DeepEqual(gotShadow, shadow) {
		t.Fatalf("records did not read back as stored:\n%#v\n%#v", gotRouted, gotShadow)
	}

	legacyBody := func(record any, provider string) string {
		t.Helper()
		body, err := json.Marshal(record)
		if err != nil {
			t.Fatal(err)
		}
		var fields map[string]any
		if err := json.Unmarshal(body, &fields); err != nil {
			t.Fatal(err)
		}
		delete(fields, "admission")
		delete(fields, "instruction_digest")
		fields["provider"], fields["model_configuration"], fields["cost_owner"] = provider, "gpt-codex/high", "owner"
		body, err = json.Marshal(fields)
		if err != nil {
			t.Fatal(err)
		}
		return string(body)
	}
	routedBody, shadowBody := legacyBody(routed, "openai"), legacyBody(shadow, "anthropic")
	if _, err := st.db.ExecContext(ctx,
		`UPDATE review_records SET body_digest = ?, body = ? WHERE invocation_id = ?`,
		reviewBodyDigest(routedBody), routedBody, routed.InvocationID); err != nil {
		t.Fatal(err)
	}
	if _, err := st.db.ExecContext(ctx,
		`UPDATE shadow_review_records SET provider = ?, body_digest = ?, body = ? WHERE invocation_id = ?`,
		"anthropic", reviewBodyDigest(shadowBody), shadowBody, shadow.InvocationID); err != nil {
		t.Fatal(err)
	}
	if _, _, routedErr, shadowErr := read(); !errors.Is(routedErr, domain.ErrEmptyField) ||
		!errors.Is(shadowErr, domain.ErrEmptyField) {
		t.Fatalf("read of a row stored before review admission = %v, %v", routedErr, shadowErr)
	}
}
