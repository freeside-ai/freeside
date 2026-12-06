package store

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/domain/domaintest"
)

type execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

func seedDecisionSurface(t *testing.T, ctx context.Context, db execer, item domain.AttentionItem) {
	t.Helper()
	bindRawItemTask(t, ctx, db, &item)
	surface := insertDecisionSurface(t, ctx, db, item)
	item.DecisionSurface = domain.DecisionSurfaceRef{Epoch: surface.Epoch, Digest: surface.Digest}
	item.Recommendation = nil
	itemBody, err := encode(item)
	if err != nil {
		t.Fatalf("encode attention item decision surface: %v", err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE attention_items SET body = ? WHERE id = ?`, itemBody, item.ID); err != nil {
		t.Fatalf("seed attention item decision surface: %v", err)
	}
	if item.Subject.TaskID != nil {
		if _, err := db.ExecContext(ctx, `UPDATE attention_items SET subject_task_id = ? WHERE id = ?`, *item.Subject.TaskID, item.ID); err != nil {
			t.Fatal(err)
		}
	}
}

func insertDecisionSurface(t *testing.T, ctx context.Context, db execer, item domain.AttentionItem) domain.DecisionSurface {
	t.Helper()
	surface, err := domain.NewDecisionSurface(item)
	if err != nil {
		t.Fatalf("NewDecisionSurface: %v", err)
	}
	body, err := encode(surface)
	if err != nil {
		t.Fatalf("encode decision surface: %v", err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO attention_decision_surfaces (item_id, epoch, digest, body)
		VALUES (?, ?, ?, ?)
		ON CONFLICT (item_id) DO UPDATE SET epoch = excluded.epoch, digest = excluded.digest, body = excluded.body`,
		surface.ItemID, surface.Epoch, surface.Digest, body); err != nil {
		t.Fatalf("seed decision surface: %v", err)
	}
	return surface
}

func decisionSurfaceItem(t *testing.T, id domain.ItemID) domain.AttentionItem {
	t.Helper()
	item := attentionItemForRun(t, id, "run-1")
	item.RequestedDecision = []domain.Action{domain.ActionStop, domain.ActionDiscuss}
	item.PRHeadSHA = "cafebabe"
	return item
}

var evidenceMetaTime = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

func runMeta() domain.EvidenceMetadata {
	return domain.EvidenceMetadata{
		MediaType: domain.EvidenceMediaApplicationJSON, SizeBytes: 1, CreatedAt: evidenceMetaTime,
		Source: domain.EvidenceSourceRun, Availability: domain.EvidenceAvailable,
	}
}

func claimMeta(mt domain.EvidenceMediaType) domain.EvidenceMetadata {
	return domain.EvidenceMetadata{
		MediaType: mt, SizeBytes: 1, CreatedAt: evidenceMetaTime,
		Source: domain.EvidenceSourceClaim, Availability: domain.EvidenceAvailable,
	}
}

func claimTextMeta(text domain.ClaimText) domain.EvidenceMetadata {
	m := claimMeta(domain.EvidenceMediaType(text.MediaType))
	m.SizeBytes = int64(len(text.Content))
	return m
}

func surfaceClaim() domain.AgentClaim {
	text := domain.ClaimText{MediaType: domain.MediaTypeTextMarkdown, Content: "the diff touches only docs"}
	return domain.AgentClaim{
		Label: "summary", Artifact: "art-1", Digest: text.ComputeDigest(), Text: &text,
		Provenance: domain.Provenance{
			ProducerClass: domain.ProducerAgent, ProducerInvocationID: "inv-1",
			HeadBinding: domain.HeadBound, SourceHeadSHA: "cafebabe",
			SensitivityClass: domain.SensitivityNormal,
		},
		Metadata: claimTextMeta(text),
	}
}

func readSurface(t *testing.T, ctx context.Context, st *Store, id domain.ItemID) domain.DecisionSurface {
	t.Helper()
	var surface domain.DecisionSurface
	if err := st.Read(ctx, func(tx *ReadTx) error {
		var err error
		surface, err = tx.DecisionSurface(ctx, id)
		return err
	}); err != nil {
		t.Fatalf("DecisionSurface: %v", err)
	}
	return surface
}

func rawSurfaceRow(t *testing.T, ctx context.Context, db *sql.DB, id domain.ItemID) (int, string, string) {
	t.Helper()
	var (
		epoch  int
		digest string
		body   string
	)
	if err := db.QueryRowContext(ctx,
		`SELECT epoch, digest, body FROM attention_decision_surfaces WHERE item_id = ?`, id,
	).Scan(&epoch, &digest, &body); err != nil {
		t.Fatalf("read surface row: %v", err)
	}
	return epoch, digest, body
}

func openTestStore(t *testing.T) *Store {
	t.Helper()
	return openTemplateStore(t, Options{})
}

func putItem(t *testing.T, ctx context.Context, st *Store, item *domain.AttentionItem) {
	t.Helper()
	if err := st.Write(ctx, func(tx *WriteTx) error {
		if err := bindTestSubject(ctx, tx, item); err != nil {
			return err
		}
		return tx.PutAttentionItem(ctx, *item)
	}); err != nil {
		t.Fatalf("PutAttentionItem: %v", err)
	}
}

func TestPutAttentionItemMaintainsDecisionSurface(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openTestStore(t)
	item := decisionSurfaceItem(t, "item-1")
	putItem(t, ctx, st, &item)

	want, err := domain.NewDecisionSurface(item)
	if err != nil {
		t.Fatal(err)
	}
	created := readSurface(t, ctx, st, item.ID)
	if created.Epoch != 1 || created.Digest != want.Digest {
		t.Fatalf("created surface = %d/%s, want 1/%s", created.Epoch, created.Digest, want.Digest)
	}
	_, _, createdBody := rawSurfaceRow(t, ctx, st.db, item.ID)

	decided, err := item.WithDecidedAt(time.Date(2026, 8, 28, 12, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	decided.Status = domain.StatusResolved
	decided.ItemVersion = 2
	decided = domaintest.MustConclude(decided)
	putItem(t, ctx, st, &decided)
	if epoch, digest, body := rawSurfaceRow(t, ctx, st.db, item.ID); epoch != 1 || digest != string(want.Digest) || body != createdBody {
		t.Fatalf("telemetry transition rewrote the surface row: epoch %d digest %s", epoch, digest)
	}

	prospective := decided
	prospective.ItemVersion = 3
	prospective.RequestedDecision = []domain.Action{domain.ActionStop}
	precommitted, advanced, err := domain.NextDecisionSurface(created, prospective)
	if err != nil || !advanced {
		t.Fatalf("NextDecisionSurface = %v, advanced %v", err, advanced)
	}
	putItem(t, ctx, st, &prospective)
	admitted := readSurface(t, ctx, st, item.ID)
	if admitted.Epoch != 2 || admitted.Digest != precommitted.Digest {
		t.Fatalf("admitted surface = %d/%s, want 2/%s", admitted.Epoch, admitted.Digest, precommitted.Digest)
	}
	if err := domain.VerifyDecisionSurfaceCommitment(admitted, precommitted.Digest); err != nil {
		t.Fatalf("pre-committed digest rejected after admission: %v", err)
	}
	if err := domain.VerifyDecisionSurfaceCommitment(admitted, created.Digest); !errors.Is(err, domain.ErrDecisionSurfaceMismatch) {
		t.Fatalf("epoch-1 commitment against epoch 2 = %v, want ErrDecisionSurfaceMismatch", err)
	}

	_, _, before := rawSurfaceRow(t, ctx, st.db, item.ID)
	putItem(t, ctx, st, &prospective)
	if _, _, after := rawSurfaceRow(t, ctx, st.db, item.ID); after != before {
		t.Fatal("idempotent replay rewrote the surface row")
	}

	claimed := prospective
	claimed.ItemVersion = 4
	claimed.AgentClaims = []domain.AgentClaim{surfaceClaim()}
	claimed.ArtifactDigests = domain.PresentedArtifactDigests(claimed)
	putItem(t, ctx, st, &claimed)
	third := readSurface(t, ctx, st, item.ID)
	if third.Epoch != 3 || third.Digest == admitted.Digest ||
		!slices.Contains(third.PresentedArtifactDigests, claimed.AgentClaims[0].Digest) {
		t.Fatalf("claim admission = %d/%s presented %v, want epoch 3 with the claim digest",
			third.Epoch, third.Digest, third.PresentedArtifactDigests)
	}
}

func TestDecisionSurfaceReconstructionFailsClosed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openTestStore(t)
	item := decisionSurfaceItem(t, "item-1")
	putItem(t, ctx, st, &item)
	_, _, honest := rawSurfaceRow(t, ctx, st.db, item.ID)

	readItem := func() error {
		if err := st.Read(ctx, func(tx *ReadTx) error {
			_, err := tx.GetAttentionItem(ctx, item.ID)
			return err
		}); err != nil {
			return err
		}
		return st.Read(ctx, func(tx *ReadTx) error {
			_, err := tx.ListAttentionItems(ctx)
			return err
		})
	}
	listItems := func() error {
		return st.Read(ctx, func(tx *ReadTx) error {
			_, err := tx.ListAttentionItems(ctx)
			return err
		})
	}
	readRecords := func() error {
		if err := st.Read(ctx, func(tx *ReadTx) error {
			_, err := tx.GetAttentionItemRecord(ctx, item.ID)
			return err
		}); err != nil {
			return err
		}
		return st.Read(ctx, func(tx *ReadTx) error {
			_, err := tx.ListOpenAttentionItemRecordsForRun(ctx, "run-1")
			return err
		})
	}
	restore := func() {
		t.Helper()
		if _, err := st.db.ExecContext(ctx, `INSERT INTO attention_decision_surfaces (item_id, epoch, digest, body)
			VALUES (?, 1, json_extract(?, '$.digest'), ?)
			ON CONFLICT (item_id) DO UPDATE SET epoch = 1, digest = excluded.digest, body = excluded.body`,
			item.ID, honest, honest); err != nil {
			t.Fatalf("restore: %v", err)
		}
		if err := readItem(); err != nil {
			t.Fatalf("control read after restore: %v", err)
		}
		if err := readRecords(); err != nil {
			t.Fatalf("control record read after restore: %v", err)
		}
	}

	foreignHead := item
	foreignHead.PRHeadSHA = "deadbeef"
	foreignSurface, err := domain.NewDecisionSurface(foreignHead)
	if err != nil {
		t.Fatal(err)
	}
	foreignBody, err := encode(foreignSurface)
	if err != nil {
		t.Fatal(err)
	}
	for name, tamper := range map[string]struct {
		sql  string
		want error
	}{
		"missing row": {`DELETE FROM attention_decision_surfaces WHERE item_id = ?`, errRowInconsistent},
		"forged digest": {
			`UPDATE attention_decision_surfaces
			SET digest = 'sha256:forged', body = json_set(body, '$.digest', 'sha256:forged') WHERE item_id = ?`,
			domain.ErrDecisionSurfaceMismatch,
		},
		"epoch column diverges": {`UPDATE attention_decision_surfaces SET epoch = 2 WHERE item_id = ?`, errRowInconsistent},
		"structural field diverges": {`UPDATE attention_decision_surfaces SET body = '` + foreignBody + `',
			digest = '` + string(foreignSurface.Digest) + `' WHERE item_id = ?`, errRowInconsistent},
	} {
		t.Run(name, func(t *testing.T) {
			restore()
			if _, err := st.db.ExecContext(ctx, tamper.sql, item.ID); err != nil {
				t.Fatalf("tamper: %v", err)
			}
			if err := readItem(); !errors.Is(err, tamper.want) {
				t.Fatalf("read after tamper = %v, want %v", err, tamper.want)
			}
			if err := listItems(); !errors.Is(err, tamper.want) {
				t.Fatalf("list after tamper = %v, want %v", err, tamper.want)
			}
			if err := readRecords(); !errors.Is(err, tamper.want) {
				t.Fatalf("record read after tamper = %v, want %v", err, tamper.want)
			}
		})
	}

	restore()
	if _, err := st.db.ExecContext(ctx, `UPDATE attention_decision_surfaces
		SET body = json_set(body, '$.presented_artifact_digests', json_array('sha256:phantom')) WHERE item_id = ?`,
		item.ID); err != nil {
		t.Fatal(err)
	}
	if err := readItem(); !errors.Is(err, errRowInconsistent) {
		t.Fatalf("read with a diverging presented set = %v, want %v", err, errRowInconsistent)
	}
	if err := readRecords(); !errors.Is(err, errRowInconsistent) {
		t.Fatalf("record read with a diverging presented set = %v, want %v", err, errRowInconsistent)
	}

	restore()
	if _, err := st.db.ExecContext(ctx, `DELETE FROM attention_decision_surfaces WHERE item_id = ?`, item.ID); err != nil {
		t.Fatal(err)
	}
	next := item
	next.ItemVersion = 2
	next.Status = domain.StatusDismissed
	next = domaintest.MustConclude(next)
	err = st.Write(ctx, func(tx *WriteTx) error { return tx.PutAttentionItem(ctx, next) })
	if !errors.Is(err, errRowInconsistent) {
		t.Fatalf("put over a missing surface = %v, want %v", err, errRowInconsistent)
	}

	restore()
	if _, err := st.db.ExecContext(ctx, `UPDATE attention_decision_surfaces
		SET body = ?, digest = ? WHERE item_id = ?`,
		foreignBody, string(foreignSurface.Digest), item.ID); err != nil {
		t.Fatal(err)
	}
	err = st.Write(ctx, func(tx *WriteTx) error { return tx.PutAttentionItem(ctx, next) })
	if !errors.Is(err, errRowInconsistent) {
		t.Fatalf("put over a planted surface = %v, want %v", err, errRowInconsistent)
	}
	if _, _, planted := rawSurfaceRow(t, ctx, st.db, item.ID); planted != foreignBody {
		t.Fatalf("refused put rewrote the surface row: %s", planted)
	}

	if err := st.Read(ctx, func(tx *ReadTx) error {
		_, err := tx.DecisionSurface(ctx, "no-such-item")
		return err
	}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("DecisionSurface(unknown) = %v, want ErrNotFound", err)
	}
}

func TestSurfaceWhoseSubjectNoLongerDerivesFromItsItemIsRefusedOnReadAndWrite(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openTestStore(t)
	item := decisionSurfaceItem(t, "item-derived")
	putItem(t, ctx, st, &item)
	_, digestBefore, _ := rawSurfaceRow(t, ctx, st.db, item.ID)
	if _, err := st.db.ExecContext(ctx, `UPDATE attention_decision_surfaces
		SET body = json_set(body, '$.subject.task_id', 'task-other') WHERE item_id = ?`, item.ID); err != nil {
		t.Fatal(err)
	}
	if _, digestAfter, _ := rawSurfaceRow(t, ctx, st.db, item.ID); digestAfter != digestBefore {
		t.Fatalf("surface digest moved from %s to %s", digestBefore, digestAfter)
	}
	err := st.Read(ctx, func(tx *ReadTx) error {
		_, err := tx.GetAttentionItem(ctx, item.ID)
		return err
	})
	if !errors.Is(err, errRowInconsistent) {
		t.Fatalf("read of an item whose stored surface subject differs = %v, want errRowInconsistent", err)
	}
	next := item
	next.ItemVersion++
	next.Status = domain.StatusDismissed
	next = domaintest.MustConclude(next)
	err = st.Write(ctx, func(tx *WriteTx) error { return tx.PutAttentionItem(ctx, next) })
	if !errors.Is(err, errRowInconsistent) {
		t.Fatalf("write over an item whose stored surface subject differs = %v, want errRowInconsistent", err)
	}
}

func TestDecisionSurfaceRefusesAnEpochOnlyTheSurfaceRowChose(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openTestStore(t)
	item := decisionSurfaceItem(t, "item-1")
	putItem(t, ctx, st, &item)
	chosen := readSurface(t, ctx, st, item.ID)
	chosen.Epoch = 2
	digest, err := chosen.ComputeDigest()
	if err != nil {
		t.Fatal(err)
	}
	chosen.Digest = digest
	body, err := encode(chosen)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.db.ExecContext(ctx, `UPDATE attention_decision_surfaces SET epoch = ?, digest = ?, body = ?
		WHERE item_id = ?`, chosen.Epoch, string(chosen.Digest), body, item.ID); err != nil {
		t.Fatal(err)
	}
	if got := readSurface(t, ctx, st, item.ID); got.Epoch != 2 {
		t.Fatalf("planted surface epoch = %d, want a self-consistent epoch 2", got.Epoch)
	}
	if err := st.Read(ctx, func(tx *ReadTx) error {
		_, err := tx.GetAttentionItem(ctx, item.ID)
		return err
	}); !errors.Is(err, errRowInconsistent) {
		t.Fatalf("read under a surface-chosen epoch = %v, want row inconsistency", err)
	}
	next := item
	next.ItemVersion = 2
	next.Status = domain.StatusDismissed
	next = domaintest.MustConclude(next)
	if err := st.Write(ctx, func(tx *WriteTx) error { return tx.PutAttentionItem(ctx, next) }); !errors.Is(err, errRowInconsistent) {
		t.Fatalf("put under a surface-chosen epoch = %v, want row inconsistency", err)
	}
}

func TestDecisionSurfaceAccessorAuthenticatesTheRowOnlyAgainstItself(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openTestStore(t)
	item := decisionSurfaceItem(t, "item-1")
	putItem(t, ctx, st, &item)
	honest := readSurface(t, ctx, st, item.ID)
	honestBody, err := encode(honest)
	if err != nil {
		t.Fatal(err)
	}
	read := func() (domain.DecisionSurface, error) {
		var surface domain.DecisionSurface
		err := st.Read(ctx, func(tx *ReadTx) error {
			var err error
			surface, err = tx.DecisionSurface(ctx, item.ID)
			return err
		})
		return surface, err
	}
	set := func(epoch int, digest domain.Digest, body string) {
		t.Helper()
		if _, err := st.db.ExecContext(ctx,
			`UPDATE attention_decision_surfaces SET epoch = ?, digest = ?, body = ? WHERE item_id = ?`,
			epoch, digest, body, item.ID); err != nil {
			t.Fatal(err)
		}
	}

	set(honest.Epoch+1, honest.Digest, honestBody)
	if _, err := read(); !errors.Is(err, errRowInconsistent) {
		t.Errorf("epoch column diverging from the body: %v, want errRowInconsistent", err)
	}
	set(honest.Epoch, "sha256:forged", honestBody)
	if _, err := read(); !errors.Is(err, errRowInconsistent) {
		t.Errorf("digest column diverging from the body: %v, want errRowInconsistent", err)
	}

	foreignHead := item
	foreignHead.PRHeadSHA = "deadbeef"
	foreign, err := domain.NewDecisionSurface(foreignHead)
	if err != nil {
		t.Fatal(err)
	}
	foreignBody, err := encode(foreign)
	if err != nil {
		t.Fatal(err)
	}
	set(foreign.Epoch, foreign.Digest, foreignBody)
	got, err := read()
	if err != nil {
		t.Fatalf("self-consistent row describing another surface: %v, want it read", err)
	}
	if got.Digest != foreign.Digest || got.PRHeadSHA != "deadbeef" {
		t.Fatalf("accessor returned %+v, want the stored row %+v", got, foreign)
	}
}
