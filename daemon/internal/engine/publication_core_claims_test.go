package engine

import (
	"errors"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/importer"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/verify"
)

func TestGitPublicationTransportRefusesACheckoutItDidNotIssue(t *testing.T) {
	t.Parallel()
	adapter, err := NewGitPublicationTransport(&publish.Transport{})
	if err != nil {
		t.Fatal(err)
	}
	other, err := NewGitPublicationTransport(&publish.Transport{})
	if err != nil {
		t.Fatal(err)
	}
	head := strings.Repeat("a", 40)
	foreign := map[string]PublicationCheckout{
		"a checkout no adapter issued":      stubPublicationCheckout{dir: t.TempDir(), baseSHA: head},
		"another adapter's sealed checkout": gitPublicationCheckout{owner: other},
	}
	for name, checkout := range foreign {
		ctx := t.Context()
		_, pushErr := adapter.PushHead(ctx, checkout, publish.GatedHead{})
		_, fetchErr := adapter.FetchHead(ctx, checkout, "feat/x", head)
		_, mergeErr := adapter.ProspectiveMerge(ctx, checkout, head)
		_, ontoErr := adapter.ProspectiveMergeOnto(ctx, checkout, head, head)
		_, proveErr := adapter.ProveRebase(ctx, checkout, head, head, head)
		_, updateErr := adapter.UpdateHead(ctx, checkout, publish.GatedUpdate{})
		calls := map[string]error{
			"RetainWorktree":       adapter.RetainWorktree(ctx, checkout, t.TempDir(), head),
			"PushHead":             pushErr,
			"FetchHead":            fetchErr,
			"ProspectiveMerge":     mergeErr,
			"ProspectiveMergeOnto": ontoErr,
			"FetchPullHead":        adapter.FetchPullHead(ctx, checkout, 1, head, head),
			"ProveRebase":          proveErr,
			"UpdateHead":           updateErr,
		}
		for method, err := range calls {
			if !errors.Is(err, ErrForeignPublicationCheckout) {
				t.Errorf("%s with %s = %v, want %v", method, name, err, ErrForeignPublicationCheckout)
			}
		}
	}
}

func TestPublishCandidateRefusesASuccessorUpdateOnACreateOnlyTransport(t *testing.T) {
	t.Parallel()
	w := &productionPublicationWorkflow{transport: fetchBaseTransport{}}
	task := productionPublicationTask{RunID: "run-1", Successor: &domain.PublicationSuccessor{}}
	_, err := w.publishCandidate(t.Context(), task, publish.Candidate{}, stubPublicationCheckout{})
	if err == nil || !strings.Contains(err.Error(), "does not support authenticated successor updates") {
		t.Fatalf("publishCandidate() error = %v, want the create-only refusal", err)
	}
}

func TestCompatibleTerminalItemAdoptsTheStoredTaskOnlyWhenTheRebuiltItemNamesNone(t *testing.T) {
	t.Parallel()
	st := watchTestStore(t)
	expected := watchTestItem(t, st, domain.StatusOpen)
	stored := domain.TaskID("task-stored")
	current := expected
	current.Subject.TaskID = &stored
	if !compatibleTerminalItem(expected, current) {
		t.Fatal("stored item carrying its authenticated task rejected against a rebuilt item without one")
	}
	other := domain.TaskID("task-other")
	expected.Subject.TaskID = &other
	if compatibleTerminalItem(expected, current) {
		t.Fatal("stored item naming a different task accepted")
	}
}

func TestCompatibleTerminalItemComparesAgainstTheStoredCreationStamp(t *testing.T) {
	t.Parallel()
	st := watchTestStore(t)
	expected := watchTestItem(t, st, domain.StatusOpen)
	stamped := time.Date(2026, 2, 3, 4, 0, 0, 0, time.UTC)
	rebuilt := stamped.Add(time.Hour)
	expected.CreatedAt = &rebuilt
	current := expected
	current.CreatedAt = &stamped
	if !compatibleTerminalItem(expected, current) {
		t.Fatal("stored item with its original creation stamp rejected during recovery compatibility")
	}
}

func TestCompatibleTerminalItemIgnoresARequiredCheckReading(t *testing.T) {
	t.Parallel()
	st := watchTestStore(t)
	expected := watchTestItem(t, st, domain.StatusOpen)
	expected.PRHeadSHA = strings.Repeat("b", 40)
	current := expected
	current.ItemVersion = expected.ItemVersion + 1
	current.RequiredCheck = &domain.RequiredCheck{
		State: domain.RequiredCheckPending, HeadSHA: expected.PRHeadSHA,
		ObservedAt: time.Date(2026, 11, 24, 17, 24, 1, 0, time.UTC),
	}
	if err := current.Validate(); err != nil {
		t.Fatal(err)
	}
	if !compatibleTerminalItem(expected, current) {
		t.Fatal("open ready item carrying a required-check reading rejected during recovery compatibility")
	}
	foreign := current
	foreign.Reason = "a different item"
	if compatibleTerminalItem(expected, foreign) {
		t.Fatal("genuinely different item accepted")
	}
}

func TestCandidateFindingsTakesTheStanceFromTheBoundProfileAndBlocksVerification(t *testing.T) {
	t.Parallel()
	got := candidateFindings(
		[]importer.Finding{{Kind: importer.FindingAutomationControlPath, Path: ".github/workflows/ci.yml", Detail: "added"}},
		[]verify.Finding{{Kind: verify.FindingVerificationControlPath, Path: "README.md"}},
		domain.AutomationChangesAdvisory,
	)
	if len(got) != 2 {
		t.Fatalf("candidateFindings() = %d findings, want 2", len(got))
	}
	if got[0].Disposition != domain.DispositionAdvisory {
		t.Fatalf("automation-control finding under the advisory stance = %q, want advisory", got[0].Disposition)
	}
	if got[1].Disposition != domain.DispositionBlocking || got[1].Origin != domain.FindingOriginVerification {
		t.Fatalf("verification finding under the advisory stance = %+v, want a blocking verification finding", got[1])
	}
}

type publicationCoreDroppingArtifactStore struct{}

func (publicationCoreDroppingArtifactStore) Put(domain.Digest, io.Reader) (bool, error) {
	return true, nil
}

func (publicationCoreDroppingArtifactStore) Open(domain.Digest) (io.ReadCloser, error) {
	return nil, os.ErrNotExist
}

func TestStoreVerificationEvidenceRefusesToNameBytesTheStoreDoesNotHold(t *testing.T) {
	t.Parallel()
	body := []byte("verifier report")
	evidence := []verify.Evidence{{
		Artifact: domain.Artifact{ID: "report", Digest: domain.Digest(contentaddr.Sum(body))},
		Content:  body,
	}}
	w := &productionPublicationWorkflow{artifacts: publicationCoreDroppingArtifactStore{}}
	if artifacts, err := w.storeVerificationEvidence(evidence); err == nil {
		t.Fatalf("storeVerificationEvidence() = %v, nil; want a refusal before the checkpoint names the report", artifacts)
	}
}
