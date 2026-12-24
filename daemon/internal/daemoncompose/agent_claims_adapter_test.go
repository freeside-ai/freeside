package daemoncompose

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec/contract"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

type artifactStoreHarness struct {
	store   *store.Store
	adapter artifactStore
}

func newArtifactStoreHarness(t *testing.T) contract.ArtifactsHarness {
	t.Helper()
	return newArtifactStoreFixture(t)
}

func newArtifactStoreFixture(t *testing.T) *artifactStoreHarness {
	t.Helper()
	root := t.TempDir()
	st := storetest.Open(t, root+"/state.db", store.Options{})
	blobs, err := signet.NewBlobStore(root + "/blobs")
	if err != nil {
		t.Fatalf("open blob store: %v", err)
	}
	return &artifactStoreHarness{store: st, adapter: artifactStore{blobs: blobs, store: st}}
}

func (h *artifactStoreHarness) PrepareInvocation(t *testing.T, id domain.InvocationID) {
	t.Helper()
	err := h.store.Write(t.Context(), func(tx *store.WriteTx) error {
		return tx.PutAgentInvocation(t.Context(),
			domain.AgentInvocation{ID: id, InputIDs: []domain.ArtifactID{"art-input"}})
	})
	if err != nil {
		t.Fatalf("seed invocation %q: %v", id, err)
	}
}

func (h *artifactStoreHarness) RecordClaims(
	t *testing.T, id domain.InvocationID, claims []domain.AgentClaim,
) error {
	return h.adapter.RecordClaims(t.Context(), id, claims)
}

func (h *artifactStoreHarness) ReadClaims(
	t *testing.T, id domain.InvocationID,
) ([]domain.AgentClaim, bool, error) {
	t.Helper()
	return h.adapter.LookupClaims(t.Context(), id)
}

func (h *artifactStoreHarness) IsConflict(err error) bool {
	return errors.Is(err, store.ErrImmutableConflict)
}

func readAgentClaims(
	ctx context.Context, st *store.Store, id domain.InvocationID,
) ([]domain.AgentClaim, error) {
	var claims []domain.AgentClaim
	err := st.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		claims, err = tx.GetAgentClaims(ctx, id)
		return err
	})
	return claims, err
}

func TestArtifactStoreRecordClaimsContract(t *testing.T) {
	t.Parallel()
	contract.RunArtifactsContract(t, contract.ArtifactsFactory{New: newArtifactStoreHarness})
}

func adapterClaimSet(id domain.InvocationID) []domain.AgentClaim {
	text := domain.ClaimText{
		MediaType: domain.MediaTypeTextMarkdown,
		Content:   "All checks green; the diff touches only docs.",
	}
	provenance := domain.Provenance{
		ProducerClass:        domain.ProducerAgent,
		ProducerInvocationID: id,
		HeadBinding:          domain.HeadBound,
		SourceHeadSHA:        "cafebabe",
		SensitivityClass:     domain.SensitivityNormal,
	}
	return []domain.AgentClaim{
		{
			Label: "screenshot", Artifact: "art-image", Digest: "sha256:img", Provenance: provenance,
			Metadata: testClaimEvidenceMetadata(domain.EvidenceMediaImagePNG),
		},
		{
			Label: "change summary", Artifact: "art-text", Digest: text.ComputeDigest(),
			Text: &text, Provenance: provenance,
			Metadata: testClaimTextEvidenceMetadata(text),
		},
	}
}

func sameClaimBodies(t *testing.T, want, got []domain.AgentClaim) {
	t.Helper()
	wantBody, err := json.Marshal(want)
	if err != nil {
		t.Fatalf("marshal expected claims: %v", err)
	}
	gotBody, err := json.Marshal(got)
	if err != nil {
		t.Fatalf("marshal read-back claims: %v", err)
	}
	if string(wantBody) != string(gotBody) {
		t.Fatalf("claim set mismatch:\nwant: %s\ngot:  %s", wantBody, gotBody)
	}
}

func TestRecordClaimsPersistsClaimRecordAndArtifactRows(t *testing.T) {
	t.Parallel()
	h := newArtifactStoreFixture(t)
	id := domain.InvocationID("inv-adapter-complete")
	h.PrepareInvocation(t, id)
	claims := adapterClaimSet(id)

	if err := h.adapter.RecordClaims(t.Context(), id, claims); err != nil {
		t.Fatalf("RecordClaims: %v", err)
	}

	got, found, err := h.ReadClaims(t, id)
	if err != nil {
		t.Fatalf("read claim record: %v", err)
	}
	if !found {
		t.Fatal("claim record missing after RecordClaims")
	}
	sameClaimBodies(t, claims, got)

	for _, claim := range claims {
		var artifact domain.Artifact
		err := h.store.Read(t.Context(), func(tx *store.ReadTx) error {
			var err error
			artifact, err = tx.GetArtifact(t.Context(), claim.Artifact)
			return err
		})
		if err != nil {
			t.Fatalf("artifact row %q missing: %v", claim.Artifact, err)
		}
		if artifact.Digest != claim.Digest {
			t.Fatalf("artifact %q digest = %q, want %q", claim.Artifact, artifact.Digest, claim.Digest)
		}
	}
}

func TestRecordClaimsIsAtomicAndConverges(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root := t.TempDir()
	st := storetest.Open(t, root+"/state.db", store.Options{})
	blobs, err := signet.NewBlobStore(root + "/blobs")
	if err != nil {
		t.Fatalf("open blob store: %v", err)
	}
	adapter := artifactStore{blobs: blobs, store: st}
	id := domain.InvocationID("inv-adapter-atomic")
	claims := adapterClaimSet(id)

	evidence := []byte("evidence bytes the claim would name")
	evidenceDigest := domain.Digest(contentaddr.Sum(evidence))
	if err := adapter.PutBlob(ctx, evidenceDigest, evidence); err != nil {
		t.Fatalf("PutBlob: %v", err)
	}

	if err := adapter.RecordClaims(ctx, id, claims); err == nil {
		t.Fatal("RecordClaims without an invocation row succeeded, want a foreign-key failure")
	}
	for _, claim := range claims {
		err := st.Read(ctx, func(tx *store.ReadTx) error {
			_, err := tx.GetArtifact(ctx, claim.Artifact)
			return err
		})
		if !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("artifact %q survived a rolled-back RecordClaims: %v", claim.Artifact, err)
		}
	}
	if _, err := readAgentClaims(ctx, st, id); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("claim record survived a rolled-back RecordClaims: %v", err)
	}
	blob, err := blobs.OpenContext(ctx, evidenceDigest)
	if err != nil {
		t.Fatalf("evidence blob lost across the failed record write: %v", err)
	}
	_ = blob.Close()

	if err := st.Write(ctx, func(tx *store.WriteTx) error {
		return tx.PutAgentInvocation(ctx,
			domain.AgentInvocation{ID: id, InputIDs: []domain.ArtifactID{"art-input"}})
	}); err != nil {
		t.Fatalf("seed invocation for re-run: %v", err)
	}
	if err := adapter.RecordClaims(ctx, id, claims); err != nil {
		t.Fatalf("RecordClaims re-run: %v", err)
	}
	got, err := readAgentClaims(ctx, st, id)
	if err != nil {
		t.Fatalf("read claim record after re-run: %v", err)
	}
	sameClaimBodies(t, claims, got)
	for _, claim := range claims {
		if err := st.Read(ctx, func(tx *store.ReadTx) error {
			_, err := tx.GetArtifact(ctx, claim.Artifact)
			return err
		}); err != nil {
			t.Fatalf("artifact %q missing after re-run: %v", claim.Artifact, err)
		}
	}
}

func TestArtifactStorePutBlobBatchPersistsSkipsExistingAndRejectsMismatch(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	root := t.TempDir()
	blobDir := root + "/blobs"
	blobs, err := signet.NewBlobStore(blobDir)
	if err != nil {
		t.Fatalf("open blob store: %v", err)
	}
	adapter := artifactStore{blobs: blobs}

	first := []byte("first batch blob")
	second := []byte("second batch blob")
	firstDigest := domain.Digest(contentaddr.Sum(first))
	secondDigest := domain.Digest(contentaddr.Sum(second))

	if err := adapter.PutBlobBatch(ctx, func(put func(domain.Digest, io.Reader) error) error {
		if err := put(firstDigest, bytes.NewReader(first)); err != nil {
			return err
		}
		return put(secondDigest, bytes.NewReader(second))
	}); err != nil {
		t.Fatalf("PutBlobBatch new blobs: %v", err)
	}

	for digest, want := range map[domain.Digest][]byte{firstDigest: first, secondDigest: second} {
		rc, openErr := blobs.OpenContext(ctx, digest)
		if openErr != nil {
			t.Fatalf("OpenContext %s: %v", digest, openErr)
		}
		got, readErr := io.ReadAll(rc)
		_ = rc.Close()
		if readErr != nil || !bytes.Equal(got, want) {
			t.Fatalf("blob %s = %q, %v; want %q", digest, got, readErr, want)
		}
	}

	if err := os.Chmod(blobDir, 0o500); err != nil { //nolint:gosec // G302: the test must not be able to write temp files into the blob directory
		t.Fatalf("chmod read-only: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(blobDir, 0o700) }) //nolint:gosec // G302: restores the directory so test cleanup can remove it

	if err := adapter.PutBlobBatch(ctx, func(put func(domain.Digest, io.Reader) error) error {
		return put(firstDigest, bytes.NewReader(first))
	}); err != nil {
		t.Fatalf("PutBlobBatch already-present blob on read-only dir: %v", err)
	}

	if err := adapter.PutBlobBatch(ctx, func(put func(domain.Digest, io.Reader) error) error {
		return put(firstDigest, bytes.NewReader([]byte("mismatched body")))
	}); !errors.Is(err, signet.ErrDigestMismatch) {
		t.Fatalf("PutBlobBatch mismatch = %v, want ErrDigestMismatch", err)
	}

	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if err := adapter.PutBlobBatch(canceled, func(put func(domain.Digest, io.Reader) error) error {
		return put(firstDigest, bytes.NewReader(first))
	}); !errors.Is(err, context.Canceled) {
		t.Fatalf("PutBlobBatch canceled = %v, want context.Canceled", err)
	}
}
