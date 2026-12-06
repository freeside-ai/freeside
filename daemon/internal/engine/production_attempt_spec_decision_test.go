package engine

import (
	"bytes"
	"encoding/json"
	"errors"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/specify"
	specifyfake "github.com/freeside-ai/freeside/daemon/internal/specify/fake"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func TestProductionAttemptApprovalRequiresTheSpecificationsApproveCommand(t *testing.T) {
	t.Parallel()
	f := newSpecificationFixture(t, true, 2)
	driver := f.newDriver(t)
	spec := f.specWithSource(domain.SpecificationSource{})
	specificationRunID, err := SpecificationRunIDForImplementation(spec.ImplementationRunID)
	if err != nil {
		t.Fatal(err)
	}
	campaignID, err := ProductionCampaignIDForImplementation(spec.ImplementationRunID)
	if err != nil {
		t.Fatal(err)
	}
	resolvedPolicy, err := domain.NewResolvedPolicy(specificationRunID, f.policy.Keys)
	if err != nil {
		t.Fatal(err)
	}
	policyArtifact := testSpecificationArtifact(t, "campaign-resolved-policy", domain.ArtifactKindPolicy,
		resolvedPolicy.Digest, domain.ProducerDaemon, "policy-resolver")
	policyBody, err := json.Marshal(resolvedPolicy.Keys)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.blobs.Put(policyArtifact.Digest, bytes.NewReader(policyBody)); err != nil {
		t.Fatal(err)
	}
	if err := f.store.Write(t.Context(), func(tx *store.WriteTx) error {
		return tx.PutArtifact(t.Context(), policyArtifact)
	}); err != nil {
		t.Fatal(err)
	}
	publicationBytes, err := json.Marshal(spec.Publication)
	if err != nil {
		t.Fatal(err)
	}
	spec.SpecificationRunID = specificationRunID
	spec.PolicyArtifactID = policyArtifact.ID
	spec.ResolvedPolicy = resolvedPolicy
	spec.CampaignID = campaignID
	spec.AttemptNumber = 1
	spec.PublicationBytes = publicationBytes
	spec.PublicationDigest = domain.Digest(contentaddr.Sum(publicationBytes))
	if err := specifyfake.Script(driver, specificationInvocationID(spec.SpecificationRunID, 1), 0, 0, specify.Output{
		Specification: &specify.Specification{
			Summary: "Ready for approval.", Body: "# Stopped specification\n\nImplement the change.",
			Addressals: []specify.Addressal{},
		},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := SubmitSpecificationRun(t.Context(), f.store, spec); err != nil {
		t.Fatal(err)
	}
	engine := f.newEngine(t, driver)
	if _, err := engine.Reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	item, snapshot := f.item(t, "spec-approval-implementation-run-1")
	if _, err := f.signet.Submit(t.Context(), signet.ClientCommand{
		CommandID: "stop-campaign-spec", DeviceID: "device-1",
		ExpectedEntityVersion: snapshot.EntityVersion,
		Payload: signet.DecisionPayload{
			ItemID: item.ID, Action: domain.ActionStop,
			ItemVersion: item.ItemVersion, ArtifactDigests: item.ArtifactDigests,
		},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.Reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}

	if err := f.store.Write(t.Context(), func(tx *store.WriteTx) error {
		specification, err := tx.GetArtifact(t.Context(), "spec-implementation-run-1")
		if err != nil {
			return err
		}
		_, err = tx.ApproveProductionAttempt(t.Context(), campaignID, 1, specification.Digest)
		return err
	}); err != nil {
		t.Fatalf("approve the stopped specification's attempt: %v", err)
	}
	err = f.store.Read(t.Context(), func(tx *store.ReadTx) error {
		_, err := tx.GetProductionAttempt(t.Context(), campaignID, 1)
		return err
	})
	if !errors.Is(err, domain.ErrParentKeyMismatch) {
		t.Fatalf("attempt approved over a stopped specification = %v, want %v", err, domain.ErrParentKeyMismatch)
	}
}
