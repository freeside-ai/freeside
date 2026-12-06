package store

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func TestRecommendedClosureKeepsTheClientsIssueAndRefusesAnotherRepository(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openTemplateStoreAt(t, filepath.Join(t.TempDir(), "store.db"), Options{})
	policy, handle := closureScaffold(t, ctx, st, "project-recommended", nil)
	recommended, err := domain.NewEffectProposal(domain.EffectSourceIssueClosure, domain.SourceIssueClosureInput{
		SubjectHandle: handle,
		Source: domain.ClosableSource{
			Present: true, Provenance: domain.ClosureProvenanceRecommended, Repo: "owner/repo", RepositoryID: 123,
		},
		ProposedTarget: domain.IssueSubjectRef{Repo: "owner/repo", RepositoryID: 123, IssueNumber: 9},
		Origin:         domain.ClosureFlagOriginProposeSite, Resolves: true,
	}, policy)
	if err != nil {
		t.Fatal(err)
	}
	instance := allocateClosure(t, ctx, st, recommended, "event-recommended")
	read := func() (domain.ProposalInstance, error) {
		var got domain.ProposalInstance
		err := st.Read(ctx, func(tx *ReadTx) error {
			var err error
			got, err = tx.GetProposalInstance(ctx, instance.ID)
			return err
		})
		return got, err
	}
	got, err := read()
	if err != nil {
		t.Fatal(err)
	}
	if target := got.Proposal.ClosureProposal.Target; target.IssueNumber != 9 || target.RepositoryID != 123 {
		t.Fatalf("recommended target = %+v, want the client's issue 9 in repository 123", target)
	}

	elsewhere := recommended
	params := *recommended.ClosureProposal
	params.Target = domain.IssueSubjectRef{Repo: "owner/other", RepositoryID: 456, IssueNumber: 9}
	elsewhere.ClosureProposal = &params
	if elsewhere.Digest, err = elsewhere.ComputeDigest(); err != nil {
		t.Fatal(err)
	}
	tampered := instance
	tampered.Proposal = elsewhere
	body, err := marshalProposalInstance(tampered)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.db.ExecContext(ctx, `UPDATE effect_proposal_instances SET content_digest = ?, body = ?
		WHERE instance_id = ?`, elsewhere.Digest, string(body), instance.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := read(); !errors.Is(err, domain.ErrClosureTargetMismatch) {
		t.Fatalf("recommended target in another repository = %v, want ErrClosureTargetMismatch", err)
	}
}

func TestProposalSnoozeReleasesOnceAtExpiry(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := seedTaskCard(t)
	until := f.at.Add(time.Hour)
	if err := f.st.Write(ctx, func(tx *WriteTx) error {
		command, err := domain.NewCommand(domain.CommandInput{
			CommandID: "command-snooze", DeviceID: "device-1", ItemID: f.item.ID,
			ItemVersion: f.item.ItemVersion, ArtifactDigests: f.item.ArtifactDigests,
			Action: domain.ActionSnooze, Message: formatTime(until),
		})
		if err != nil {
			return err
		}
		if err := tx.PutCommand(ctx, command); err != nil {
			return err
		}
		if err := tx.RecordProposalSnooze(ctx, f.instance.ID, command.CommandID, until, f.at); err != nil {
			return err
		}
		next := f.item
		next.ItemVersion++
		return tx.PutAttentionItem(ctx, next)
	}); err != nil {
		t.Fatal(err)
	}
	pending := func(now time.Time) bool {
		t.Helper()
		var got bool
		if err := f.st.Read(ctx, func(tx *ReadTx) error {
			var err error
			got, err = tx.ProposalSnoozeReleasePending(ctx, now)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return got
	}
	release := func(now time.Time) bool {
		t.Helper()
		var released bool
		if err := f.st.Write(ctx, func(tx *WriteTx) error {
			var err error
			released, err = tx.ReleaseExpiredProposalSnoozes(ctx, now)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return released
	}
	version := func() int {
		t.Helper()
		var item domain.AttentionItem
		if err := f.st.Read(ctx, func(tx *ReadTx) error {
			var err error
			item, err = tx.GetAttentionItem(ctx, f.item.ID)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return item.ItemVersion
	}

	if pending(until.Add(-time.Minute)) {
		t.Fatal("release pending before the snooze expired")
	}
	if !pending(until) {
		t.Fatal("release not pending at the snooze's expiry")
	}
	snoozedVersion := version()
	if !release(until) {
		t.Fatal("expired snooze not released")
	}
	if got := version(); got != snoozedVersion+1 {
		t.Fatalf("item version after release = %d, want %d", got, snoozedVersion+1)
	}
	if pending(until.Add(time.Minute)) {
		t.Fatal("release still pending after the version transition")
	}
	if release(until.Add(time.Minute)) {
		t.Fatal("a released snooze released again")
	}
	if got := version(); got != snoozedVersion+1 {
		t.Fatalf("item version after a repeat pass = %d, want %d", got, snoozedVersion+1)
	}
}

func TestAdoptionCardIsListedUnderItsProjectHandle(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fx := newAdoptionFixture(t)
	instance, _, err := fx.admit(t, fx.params())
	if err != nil {
		t.Fatal(err)
	}
	fx.decide(t, instance, domain.ActionDecline)
	handle, err := ProposalSubjectHandle(instance.Proposal)
	if err != nil {
		t.Fatal(err)
	}
	if handle != domain.OpaqueSubjectHandle(adoptingProjectID) {
		t.Fatalf("adoption handle = %q, want the project %q", handle, adoptingProjectID)
	}
	var ids []domain.ItemID
	if err := fx.s.Read(ctx, func(tx *ReadTx) error {
		var err error
		ids, err = tx.ProposalItemIDsForSubject(
			ctx, domain.OpaqueSubjectHandle(adoptingProjectID), domain.EffectImagePolicyAdoption)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if want := []domain.ItemID{domain.ItemID(string(instance.ID) + "/effect")}; !slices.Equal(ids, want) {
		t.Fatalf("adoption cards under the project = %v, want %v", ids, want)
	}
}
