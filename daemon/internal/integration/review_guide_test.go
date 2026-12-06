package integration_test

import (
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/export"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

const reviewGuideContent = `{
  "stops": [
    {"title": "The change", "summary": "Read the new line first.", "attention": "product",
     "excerpts": [
       {"path": "README.md", "side": "head", "start_line": 1, "end_line": 1, "caption": "New text"},
       {"path": "README.md", "side": "base", "start_line": 1, "end_line": 1, "caption": "Old text"}
     ]},
    {"title": "Stale pointers", "summary": "These no longer resolve.", "attention": "risk",
     "excerpts": [
       {"path": "gone.txt", "side": "head", "start_line": 1, "end_line": 1, "caption": "Missing"},
       {"path": "README.md", "side": "head", "start_line": 2, "end_line": 3, "caption": "Past the end"}
     ]}
  ],
  "questions": ["Is the new wording right?"],
  "notes": null
}`

const remediationReviewGuideContent = `{"stops":[{"title":"The remediation","summary":"Read the fix.",` +
	`"attention":"risk","excerpts":[{"path":"README.md","side":"head","start_line":2,"end_line":2,` +
	`"caption":"The fix"}]}],"questions":[],"notes":"Second round."}`

func withReviewGuide(
	t *testing.T, p *productionPublicationHarness, replay engine.ProductionReplay, content string,
) engine.ProductionReplay {
	t.Helper()
	workspace := t.TempDir()
	writeFile(t, workspace, export.ReviewGuideEvidencePath, content)
	descriptor := export.EvidenceSourceManifest{Version: export.EvidenceSourceVersion, Sources: []export.EvidenceSource{{
		Label: export.ReviewGuideEvidenceLabel, Path: export.ReviewGuideEvidencePath, MediaType: "application/json",
		HeadBinding: export.EvidenceHeadIndependent, SensitivityClass: export.EvidenceSensitivitySensitive,
		ProducerInvocationID: string(replay.InvocationID),
	}}}
	body, err := json.Marshal(descriptor)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, workspace, export.EvidenceDescriptorPath, string(body))
	handoff := filepath.Join(t.TempDir(), "handoff")
	if _, err := export.Export(os.DirFS(workspace), handoff, export.Options{}); err != nil {
		t.Fatal(err)
	}
	body, err = os.ReadFile(filepath.Join(handoff, export.EvidenceFilename)) //nolint:gosec // test export
	if err != nil {
		t.Fatal(err)
	}
	replay.Evidence, err = export.DecodeEvidenceManifest(body)
	if err != nil {
		t.Fatal(err)
	}
	digest := productionDigest(body)
	putProductionBlob(t, p.publicationHarness, digest, body)
	replay.EvidenceManifestDigest = &digest
	for _, entry := range replay.Evidence.Entries {
		body, err := os.ReadFile(filepath.Join(handoff, export.EvidenceBlobsDirname, "sha256", strings.TrimPrefix(string(entry.Digest), "sha256:"))) //nolint:gosec // exporter-generated digest
		if err != nil {
			t.Fatal(err)
		}
		putProductionBlob(t, p.publicationHarness, domain.Digest(entry.Digest), body)
	}
	return replay
}

func reconcileToReady(t *testing.T, p *productionPublicationHarness) {
	t.Helper()
	result, err := p.reconcileLanes()
	if err != nil || result.PublicationTasksCompleted != 1 || result.ReadyItemsCreated != 1 {
		t.Fatalf("reconcile = %#v, %v; want one ready item", result, err)
	}
}

func TestProductionCheckpointReviewGuideTamperFailsClosed(t *testing.T) {
	t.Parallel()
	for name, tamper := range map[string]func(guide map[string]any){
		"other head":            func(guide map[string]any) { guide["head_sha"] = strings.Repeat("b", 40) },
		"digest names no claim": func(guide map[string]any) { guide["claim_digest"] = "sha256:" + strings.Repeat("e", 64) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := newProductionPublicationHarness(t, "")
			p.replay = withReviewGuide(t, p, p.replay, reviewGuideContent)
			p.workflow = p.newEngine(t, productionCrashSeams{
				afterVerification: func() error { return errors.New("stop after the checkpoint") },
			}, true)
			p.startAndRecordExport(t)
			if _, err := p.reconcileLanes(); err == nil {
				t.Fatal("verification seam did not interrupt reconciliation")
			}
			key := "production-verification/" + string(p.runID) + "/" + p.replay.HeadSHA
			raw, err := sql.Open("sqlite", p.dbPath)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = raw.Close() })
			var payload []byte
			if err := raw.QueryRowContext(p.ctx, `SELECT payload FROM inbox WHERE idempotency_key = ?`, key).Scan(&payload); err != nil {
				t.Fatal(err)
			}
			var checkpoint map[string]any
			if err := json.Unmarshal(payload, &checkpoint); err != nil {
				t.Fatal(err)
			}
			guide, ok := checkpoint["review_guide"].(map[string]any)
			if !ok {
				t.Fatalf("checkpoint review guide = %#v", checkpoint["review_guide"])
			}
			tamper(guide)
			forged, err := json.Marshal(checkpoint)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := raw.ExecContext(p.ctx, `UPDATE inbox SET payload = ? WHERE idempotency_key = ?`, forged, key); err != nil {
				t.Fatal(err)
			}
			p.workflow = p.newEngine(t, productionCrashSeams{}, true)
			if _, err := p.reconcileLanes(); !errors.Is(err, domain.ErrParentKeyMismatch) {
				t.Fatalf("tampered checkpoint reconcile error = %v, want parent-key mismatch", err)
			}
			if _, err := p.attention.GetAttentionItem(
				p.ctx, domain.ItemID("production-ready-"+string(p.runID)),
			); !errors.Is(err, store.ErrNotFound) {
				t.Fatalf("tampered checkpoint created a ready item: %v", err)
			}
		})
	}
}

const trimmedReviewGuideContent = `{
  "stops": [
    {"title": "The change", "summary": "Read the new line first.", "attention": "product",
     "excerpts": [
       {"path": "README.md", "side": "head", "start_line": 1, "end_line": 200, "caption": "New text"}
     ]}
  ],
  "questions": [],
  "notes": null
}`

func TestProductionCheckpointReviewGuideNoticeTamperFailsClosed(t *testing.T) {
	t.Parallel()
	p := newProductionPublicationHarness(t, "")
	p.replay = withReviewGuide(t, p, p.replay, trimmedReviewGuideContent)
	p.workflow = p.newEngine(t, productionCrashSeams{
		afterVerification: func() error { return errors.New("stop after the checkpoint") },
	}, true)
	p.startAndRecordExport(t)
	if _, err := p.reconcileLanes(); err == nil {
		t.Fatal("verification seam did not interrupt reconciliation")
	}
	key := "production-verification/" + string(p.runID) + "/" + p.replay.HeadSHA
	raw, err := sql.Open("sqlite", p.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = raw.Close() })
	var payload []byte
	if err := raw.QueryRowContext(p.ctx, `SELECT payload FROM inbox WHERE idempotency_key = ?`, key).Scan(&payload); err != nil {
		t.Fatal(err)
	}
	var checkpoint map[string]any
	if err := json.Unmarshal(payload, &checkpoint); err != nil {
		t.Fatal(err)
	}
	imported, ok := checkpoint["imported"].(map[string]any)
	if !ok || imported["review_guide_notice"] == nil || checkpoint["review_guide"] == nil {
		t.Fatalf("checkpoint = %#v, want a trimmed guide and its notice", checkpoint)
	}
	checkpoint["review_guide"] = nil
	forged, err := json.Marshal(checkpoint)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.ExecContext(p.ctx, `UPDATE inbox SET payload = ? WHERE idempotency_key = ?`, forged, key); err != nil {
		t.Fatal(err)
	}
	p.workflow = p.newEngine(t, productionCrashSeams{}, true)
	if _, err := p.reconcileLanes(); !errors.Is(err, domain.ErrParentKeyMismatch) {
		t.Fatalf("tampered checkpoint reconcile error = %v, want parent-key mismatch", err)
	}
	if _, err := p.attention.GetAttentionItem(
		p.ctx, domain.ItemID("production-ready-"+string(p.runID)),
	); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("tampered checkpoint created a ready item: %v", err)
	}
}
