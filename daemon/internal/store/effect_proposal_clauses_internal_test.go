package store

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func TestProposalItemIDsForSubjectListsAConcludedCard(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openTemplateStoreAt(t, filepath.Join(t.TempDir(), "store.db"), Options{})
	source := domain.SpecificationSource{
		Kind:         domain.SpecificationSourceIssueSubject,
		IssueSubject: &domain.IssueSubjectRef{Repo: "owner/repo", RepositoryID: 123, IssueNumber: 42},
	}
	policy, handle := closureScaffold(t, ctx, st, "project-a", &source)
	proposal, err := domain.NewEffectProposal(domain.EffectSourceIssueClosure, domain.SourceIssueClosureInput{
		SubjectHandle: handle,
		Source: domain.ClosableSource{
			Present: true, Provenance: domain.ClosureProvenanceVerified, Repo: "owner/repo", RepositoryID: 123, IssueNumber: 42,
		},
		Origin: domain.ClosureFlagOriginProposeSite, Resolves: true,
	}, policy)
	if err != nil {
		t.Fatal(err)
	}
	merge := domain.ProspectiveMerge{
		PublicationIdentity: domain.Digest("sha256:" + strings.Repeat("9", 64)),
		CandidateHeadSHA:    strings.Repeat("1", 40), BaseRef: "main", BaseSHA: strings.Repeat("b", 40),
	}
	concluded := openClosureCard(t, ctx, st, "project-a", allocateClosure(t, ctx, st, proposal, "event-1"), merge)
	open := openClosureCard(t, ctx, st, "project-a", allocateClosure(t, ctx, st, proposal, "event-2"), merge)
	if err := st.Write(ctx, func(tx *WriteTx) error {
		_, err := tx.RetireOpenClosureProposals(ctx, policy.RunID, "Superseded by a later publication.",
			time.Date(2026, 8, 11, 14, 0, 0, 0, time.UTC))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	reopened := openClosureCard(t, ctx, st, "project-a", allocateClosure(t, ctx, st, proposal, "event-3"), merge)
	var ids []domain.ItemID
	var item domain.AttentionItem
	if err := st.Read(ctx, func(tx *ReadTx) error {
		var err error
		if ids, err = tx.ProposalItemIDsForSubject(ctx, handle, domain.EffectSourceIssueClosure); err != nil {
			return err
		}
		item, err = tx.GetAttentionItem(ctx, concluded.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if item.Status == domain.StatusOpen {
		t.Fatalf("fixture card %s is still open", concluded.ID)
	}
	want := []domain.ItemID{concluded.ID, open.ID, reopened.ID}
	slices.Sort(want)
	if !slices.Equal(ids, want) {
		t.Fatalf("ids = %v, want every card, concluded or open, %v", ids, want)
	}
}

func TestRebindingAClosureCardToAnotherMergeConflicts(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := seedClosurePolicyFixture(t, ctx, domain.ClosureFlagOriginProposeSite, true)
	f.seedDeclineCommand(t, ctx)
	itemID := domain.ItemID(string(f.instance.ID) + "/effect")
	moved := f.merge
	moved.BaseSHA = "base-001"
	if err := f.st.Write(ctx, func(tx *WriteTx) error {
		if err := tx.BindProposalItem(ctx, itemID, f.instance.ID, f.proposal.Digest, &f.merge); err != nil {
			t.Errorf("repeat bind with the same merge = %v, want a no-op", err)
		}
		if err := tx.BindProposalItem(ctx, itemID, f.instance.ID, f.proposal.Digest, &moved); !errors.Is(err, ErrImmutableConflict) {
			t.Errorf("rebind to another merge = %v, want ErrImmutableConflict", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestHumanClosureApprovalCarriesTheDecidedItemsMerge(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := seedClosurePolicyFixture(t, ctx, domain.ClosureFlagOriginProposeSite, true)
	f.seedDeclineCommand(t, ctx)
	itemID := domain.ItemID(string(f.instance.ID) + "/effect")
	if err := f.st.Write(ctx, func(tx *WriteTx) error {
		item, err := tx.GetAttentionItem(ctx, itemID)
		if err != nil {
			return err
		}
		command, err := domain.NewCommand(domain.CommandInput{
			CommandID: "command-approve", DeviceID: "device-1", ItemID: item.ID,
			ItemVersion: item.ItemVersion, PRHeadSHA: item.PRHeadSHA,
			ArtifactDigests: item.ArtifactDigests, Action: domain.ActionApprove,
		})
		if err != nil {
			return err
		}
		if err := tx.PutCommand(ctx, command); err != nil {
			return err
		}
		return tx.RecordProposalDecision(ctx, f.instance.ID, command.CommandID, domain.ActionApprove, &f.proposal.Digest, f.at)
	}); err != nil {
		t.Fatal(err)
	}
	want := domain.ClosureApproval{
		ProposalDigest:      f.proposal.Digest,
		PublicationIdentity: f.merge.PublicationIdentity,
		CandidateHeadSHA:    f.merge.CandidateHeadSHA,
		BaseRef:             f.merge.BaseRef,
		BaseSHA:             f.merge.BaseSHA,
		Actor:               domain.ClosureApprovalActorHuman,
	}
	if approval, err := f.reconstruct(t, ctx); err != nil || approval == nil || *approval != want {
		t.Fatalf("approval = %+v, %v, want %+v", approval, err, want)
	}
	if _, err := f.recordPolicyApproval(t, ctx, f.merge); !errors.Is(err, ErrClosureApprovalActorConflict) {
		t.Fatalf("policy write after a human approve = %v, want ErrClosureApprovalActorConflict", err)
	}
}

func TestProposalSnoozeReadsFollowTheLatestOfTwoSnoozes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := seedTaskCard(t)
	snooze := func(commandID string, until, at time.Time) {
		t.Helper()
		if err := f.st.Write(ctx, func(tx *WriteTx) error {
			item, err := tx.GetAttentionItem(ctx, f.item.ID)
			if err != nil {
				return err
			}
			command, err := domain.NewCommand(domain.CommandInput{
				CommandID: commandID, DeviceID: "device-1", ItemID: item.ID,
				ItemVersion: item.ItemVersion, ArtifactDigests: item.ArtifactDigests,
				Action: domain.ActionSnooze, Message: formatTime(until),
			})
			if err != nil {
				return err
			}
			if err := tx.PutCommand(ctx, command); err != nil {
				return err
			}
			if err := tx.RecordProposalSnooze(ctx, f.instance.ID, command.CommandID, until, at); err != nil {
				return err
			}
			item.ItemVersion++
			return tx.PutAttentionItem(ctx, item)
		}); err != nil {
			t.Fatal(err)
		}
	}
	firstUntil := f.at.Add(time.Hour)
	snooze("command-snooze-1", firstUntil, f.at)
	releaseAt := firstUntil.Add(time.Minute)
	if err := f.st.Write(ctx, func(tx *WriteTx) error {
		released, err := tx.ReleaseExpiredProposalSnoozes(ctx, releaseAt)
		if err == nil && !released {
			err = errors.New("first snooze not released")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	secondUntil := releaseAt.Add(time.Hour)
	snooze("command-snooze-2", secondUntil, releaseAt)

	between := releaseAt.Add(time.Minute)
	var until *time.Time
	var snoozed bool
	if err := f.st.Read(ctx, func(tx *ReadTx) error {
		var err error
		if until, err = tx.ProposalSnoozeUntil(ctx, f.item.ID); err != nil {
			return err
		}
		snoozed, err = tx.ProposalSnoozed(ctx, f.item.ID, between)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if until == nil || !until.Equal(secondUntil) {
		t.Fatalf("until = %v, want the second snooze's %v", until, secondUntil)
	}
	if !snoozed {
		t.Fatalf("snoozed at %v = false, want true under the second snooze", between)
	}
}

func TestEffectRegistryDispatchRefusesAnUnregisteredKind(t *testing.T) {
	t.Parallel()
	const unregistered = domain.EffectKind("unregistered")
	if _, err := ProposalSubjectHandle(domain.EffectProposal{Kind: unregistered}); !errors.Is(err, domain.ErrInvalidEffectKind) {
		t.Errorf("ProposalSubjectHandle = %v, want ErrInvalidEffectKind", err)
	}
	if err := gateEffectProposalItemMerge(unregistered, domain.AttentionItem{}, nil); !errors.Is(err, domain.ErrInvalidEffectKind) {
		t.Errorf("gateEffectProposalItemMerge = %v, want ErrInvalidEffectKind", err)
	}
	if _, err := revisionActionForKind(unregistered); !errors.Is(err, domain.ErrInvalidEffectKind) {
		t.Errorf("revisionActionForKind = %v, want ErrInvalidEffectKind", err)
	}
	if _, err := followUpSourceRoute("unregistered"); !errors.Is(err, domain.ErrEffectProposalInconsistent) {
		t.Errorf("followUpSourceRoute = %v, want ErrEffectProposalInconsistent", err)
	}
}
