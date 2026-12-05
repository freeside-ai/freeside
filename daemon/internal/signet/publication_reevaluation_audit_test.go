package signet_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/fakepublication"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func TestAuthenticatePublicationReevaluationCompletionRefusesAForgedRerunOrTerminal(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	seed := func(t *testing.T, terminalStatus, terminalHeadSHA string) (corpusFixture, domain.RunID, string) {
		t.Helper()
		f := newCorpusFixture(t)
		f.seedPublicationReevaluationAuthority(t)
		runID := domain.RunID("run-completion-audit")
		attempt := domain.InvocationID("inv-completion-audit")
		f.mustWrite(t, func(tx *store.WriteTx) error {
			return tx.PutRun(ctx, corpusRun(runID, corpusAttempt(runID, attempt)))
		})
		blocked, err := blockedItem(runID, domain.PublicationBlockTrust, []domain.Action{
			domain.ActionRerunTrustEvaluation, domain.ActionInspectTrustFailure, domain.ActionStop,
		})
		if err != nil {
			t.Fatal(err)
		}
		blocked.PRHeadSHA = "cafebabe"
		commandID := "cmd-completion-audit"
		f.resolvePublicationBlockByRerun(t, blocked, commandID)
		f.mustWrite(t, func(tx *store.WriteTx) error {
			return tx.MarkOutboxDispatched(ctx, signet.PublicationReevaluationKey(runID, commandID))
		})
		f.seedPublicationReevaluationCompletionWithTerminal(t, runID, commandID,
			signet.PublicationReevaluationPublished, blocked.ID, terminalStatus, terminalHeadSHA)
		return f, runID, commandID
	}
	authenticate := func(
		t *testing.T, f corpusFixture, runID domain.RunID, commandID string,
		forge func(*signet.PublicationReevaluationRequest),
	) (bool, error) {
		t.Helper()
		var found bool
		err := f.store.Read(ctx, func(tx *store.ReadTx) error {
			run, err := tx.GetRun(ctx, runID)
			if err != nil {
				return err
			}
			entry, err := tx.GetOutbox(ctx, signet.PublicationReevaluationKey(runID, commandID))
			if err != nil {
				return err
			}
			request, err := signet.DecodePublicationReevaluationRequest(entry.Payload)
			if err != nil {
				t.Fatal(err)
			}
			forge(&request)
			_, found, err = signet.AuthenticatePublicationReevaluationCompletion(ctx, tx, run, request)
			return err
		})
		return found, err
	}
	keep := func(*signet.PublicationReevaluationRequest) {}

	t.Run("accepted rerun with its completed terminal", func(t *testing.T) {
		f, runID, commandID := seed(t, "completed", "")
		if found, err := authenticate(t, f, runID, commandID, keep); err != nil || !found {
			t.Fatalf("authenticate = %t, %v; want the completion", found, err)
		}
	})
	for _, test := range []struct {
		name  string
		forge func(*signet.PublicationReevaluationRequest)
	}{
		{"another review round", func(r *signet.PublicationReevaluationRequest) { r.ReviewRound++ }},
		{"another trust profile", func(r *signet.PublicationReevaluationRequest) {
			r.TrustProfileDigest = domain.Digest("sha256:" + strings.Repeat("f", 64))
		}},
	} {
		t.Run("rerun request naming "+test.name, func(t *testing.T) {
			f, runID, commandID := seed(t, "completed", "")
			if found, err := authenticate(t, f, runID, commandID, test.forge); !errors.Is(err, domain.ErrParentKeyMismatch) || found {
				t.Fatalf("authenticate = %t, %v; want ErrParentKeyMismatch", found, err)
			}
		})
	}
	for _, test := range []struct{ name, status, head string }{
		{"a failed terminal", "failed", ""},
		{"a terminal at another head", "completed", "deadbeef"},
	} {
		t.Run(test.name, func(t *testing.T) {
			f, runID, commandID := seed(t, test.status, test.head)
			if found, err := authenticate(t, f, runID, commandID, keep); !errors.Is(err, domain.ErrParentKeyMismatch) || found {
				t.Fatalf("authenticate = %t, %v; want ErrParentKeyMismatch", found, err)
			}
		})
	}
}

func TestPublicationCycleObservationFiltersACopyAndLeavesTheHistory(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newCorpusFixture(t)
	f.seedPublicationReevaluationAuthority(t)
	runID := domain.RunID("run-cycle-observation")
	attempt := domain.InvocationID("inv-cycle-observation")
	f.mustWrite(t, func(tx *store.WriteTx) error {
		return tx.PutRun(ctx, corpusRun(runID, corpusAttempt(runID, attempt)))
	})
	carrier, err := blockedItem(runID, domain.PublicationBlockTrust, []domain.Action{
		domain.ActionRerunTrustEvaluation, domain.ActionInspectTrustFailure, domain.ActionStop,
	})
	if err != nil {
		t.Fatal(err)
	}
	carrier.ID = fakepublication.BlockedItemID(runID)
	carrier.PRHeadSHA = "cafebabe"
	commandID := "cmd-other-cycle"
	f.resolvePublicationBlockByRerun(t, carrier, commandID)
	otherCycle := signet.PublicationReevaluationBlockedMilestoneInvocationID(runID, commandID)
	f.appendMilestone(t, domain.RunMilestone{
		RunID: runID, Kind: domain.MilestonePublicationBlocked,
		InvocationID: ptr(otherCycle), Reason: ptr(domain.HoldTrustBlocked),
		RecordedAt: f.at.Add(2 * time.Hour),
	})
	f.appendMilestone(t, domain.RunMilestone{
		RunID: runID, Kind: domain.MilestonePublicationBlocked,
		InvocationID: ptr(publicationInvocation(runID)), Reason: ptr(domain.HoldTrustBlocked),
		RecordedAt: f.at.Add(3 * time.Hour),
	})
	invocations := func(milestones []domain.RunMilestone) []domain.InvocationID {
		var ids []domain.InvocationID
		for _, milestone := range milestones {
			if milestone.InvocationID != nil {
				ids = append(ids, *milestone.InvocationID)
			}
		}
		return ids
	}
	if err := f.store.Read(ctx, func(tx *store.ReadTx) error {
		observation, err := tx.ObserveRun(ctx, runID)
		if err != nil {
			return err
		}
		history := slices.Clone(observation.Milestones)
		if !slices.Contains(invocations(history), otherCycle) {
			t.Fatalf("history %v lacks the other cycle's block", invocations(history))
		}
		cycle, err := signet.PublicationCycleObservation(ctx, tx, observation, publicationInvocation(runID))
		if err != nil {
			return err
		}
		if got := invocations(cycle.Milestones); slices.Contains(got, otherCycle) ||
			!slices.Contains(got, publicationInvocation(runID)) {
			t.Fatalf("cycle invocations = %v; want this cycle's block without the other cycle's", got)
		}
		if !slices.EqualFunc(observation.Milestones, history, sameMilestone) {
			t.Fatalf("caller's milestones = %v, want %v unchanged", invocations(observation.Milestones), invocations(history))
		}
		stored, err := tx.ObserveRun(ctx, runID)
		if err != nil {
			return err
		}
		if !slices.EqualFunc(stored.Milestones, history, sameMilestone) {
			t.Fatalf("stored milestones = %v, want %v unchanged", invocations(stored.Milestones), invocations(history))
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func sameMilestone(a, b domain.RunMilestone) bool {
	return a.Kind == b.Kind && *a.InvocationID == *b.InvocationID && a.RecordedAt.Equal(b.RecordedAt)
}
