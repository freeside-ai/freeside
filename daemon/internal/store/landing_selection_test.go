package store

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func TestLandingSelectionRaceAndRecovery(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "store.db")
	s := openTemplateStoreAt(t, path, Options{})
	req, _ := readinessFixture(t, s)
	alias := req.Scope
	alias.Project = "alias"
	progress := domain.AutomationProgress{Scope: req.Scope, Revision: 1, Through: 10}
	automationOK(t, s.WriteInternal(ctx, func(tx *InternalTx) error {
		if err := tx.RegisterProject(ctx, domain.Project{ID: alias.Project, RepositoryID: alias.RepositoryID, Repo: "owner/repo"}); err != nil {
			return err
		}
		return tx.AdvanceAutomationProgress(ctx, progress)
	}))
	var proofs []LandingProof
	for _, number := range []int{9, 10} {
		r := req
		r.PR = number
		grant := domain.AutomationEvent{Scope: r.Scope, ID: fmt.Sprintf("grant-%d", r.PR), PR: r.PR, At: time.Unix(5, 0).UTC(), Position: 5, Kind: domain.ApprovalObserved, Approval: &domain.AutomationLabelEvent{ActorID: 4}}
		automationOK(t, s.WriteInternal(ctx, func(tx *InternalTx) error { return tx.ObserveAutomation(ctx, grant, nil) }))
		result, err := s.evaluateReadiness(ctx, func(context.Context) (ReadinessRequest, error) { return r, nil }, forgedReady)
		automationOK(t, err)
		grant.Approval.Head = r.Facts.Head
		evidence := automationID(t, grant)
		o := domain.AutomationOccurrence{Event: grant, Snapshot: r.Admission.Snapshot, Landing: &domain.LandingArtifact{HeadRef: "refs/heads/topic", BaseRef: "refs/heads/main", Permission: "write", Proof: evidence, OwnerOrder: []int{9, 10}, DeclaredScope: []string{"src/**"}}}
		proofs = append(proofs, LandingProof{Occurrence: o, GrantEvidence: evidence, Request: r, Advice: result.Evidence})
	}
	save := func(p domain.AutomationProgress, proof LandingProof) error {
		return s.WriteInternal(ctx, func(tx *InternalTx) error {
			id, err := tx.ConfirmLanding(ctx, proof, time.Time{})
			if err != nil {
				return err
			}
			return tx.SaveLandingSelection(ctx, p, LandingSelection{Occurrence: id, PR: proof.Request.PR, OwnerOrder: proof.Occurrence.Landing.OwnerOrder})
		})
	}
	done := make(chan error, 3)
	for _, proof := range proofs {
		go func() { done <- save(progress, proof) }()
	}
	other := progress
	other.Scope = alias
	go func() { done <- save(other, proofs[0]) }()
	wins := 0
	for range 3 {
		err := <-done
		if err == nil {
			wins++
		} else if !errors.Is(err, domain.ErrAutomationDenied) && !errors.Is(err, ErrStaleWrite) {
			t.Fatal(err)
		}
	}
	if wins != 1 {
		t.Fatal("concurrent selections", wins)
	}
	automationOK(t, s.Close())
	s = openTemplateStoreAt(t, path, Options{})
	automationOK(t, s.WriteInternal(ctx, func(tx *InternalTx) error {
		slot, err := tx.LandingSelection(ctx, alias.RepositoryID)
		if err != nil {
			return err
		}
		all, err := tx.AutomationOccurrences(ctx, req.Scope)
		if err != nil {
			return err
		}
		if len(all) != 1 || slot.Occurrence != automationID(t, all[0]) || slot.PR != all[0].Event.PR || !slices.Equal(all[0].Landing.OwnerOrder, []int{9, 10}) || all[0].Event.Approval.Head != req.Facts.Head {
			t.Fatal("lost or split selection", slot, all)
		}
		var count int
		if err := tx.tx.QueryRowContext(ctx, "SELECT count(*) FROM automation_effects").Scan(&count); err != nil || count != 0 {
			t.Fatal("reserved effects", count, err)
		}
		current, err := tx.AutomationProgress(ctx, req.Scope)
		if err != nil {
			return err
		}
		return tx.SaveLandingSelection(ctx, current, LandingSelection{Serial: slot.Serial})
	}))
	if err := save(progress, proofs[1]); !errors.Is(err, ErrStaleWrite) {
		t.Fatal("old scan survived release", err)
	}
}
