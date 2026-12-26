package engine

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

type undescendedHeadTransport struct {
	PublicationTransport
	fetchedHeads *[]string
}

func (undescendedHeadTransport) FetchBase(
	_ context.Context, repo, baseRef, baseSHA, dir string,
) (PublicationCheckout, error) {
	if err := os.Mkdir(dir, 0o700); err != nil {
		return nil, err
	}
	return stubPublicationCheckout{dir: dir, baseSHA: baseSHA, baseRef: baseRef, repo: repo}, nil
}

func (t undescendedHeadTransport) FetchHead(
	_ context.Context, _ PublicationCheckout, _, headSHA string,
) (publish.HeadFetch, error) {
	*t.fetchedHeads = append(*t.fetchedHeads, headSHA)
	return publish.HeadFetch{TipSHA: headSHA, DescendsFromBase: false}, nil
}

func TestReentryCycleStopsOnAHeadThatDoesNotDescendFromTheReviewedBase(t *testing.T) {
	t.Parallel()
	f := seedEarlyExternalDisposition(t)
	ctx := t.Context()
	var predecessor domain.ReadyItemPRBinding
	var run domain.Run
	if err := f.st.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		if predecessor, err = tx.ReentryPredecessorBinding(ctx, *f.task.Successor); err != nil {
			return err
		}
		run, err = tx.GetRun(ctx, f.task.RunID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	now := earlyDispositionAt.Add(3 * time.Hour)
	attention := signet.NewService(f.st, signet.WithClock(func() time.Time { return now }))
	var fetchedHeads []string
	lane := &productionPublicationWorkflow{
		store: f.st, attention: attention, signet: attention,
		now: func() time.Time { return now }, workDir: t.TempDir(),
		transport: undescendedHeadTransport{fetchedHeads: &fetchedHeads},
	}
	binding := productionBinding{
		run:     run,
		reentry: &reentryCycle{predecessor: predecessor, branch: "feature/early"},
	}
	binding.admission.Base = domain.BaseRevision{
		Repo: predecessor.Repo, RepositoryID: predecessor.RepositoryID,
		BaseRef: predecessor.BaseRef, BaseSHA: earlyDispositionBase,
	}

	outcome, err := lane.reconcileReentryTask(ctx, f.task, binding)
	if err != nil {
		t.Fatalf("reconcile re-entry over an undescended head: %v", err)
	}
	if !outcome.blocked {
		t.Fatalf("outcome = %+v, want the cycle stopped for a person", outcome)
	}
	if len(fetchedHeads) != 1 || fetchedHeads[0] != earlyDispositionHead {
		t.Fatalf("fetched heads = %v, want only the authority's head", fetchedHeads)
	}
	var stop domain.AttentionItem
	if err := f.st.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		stop, err = tx.GetAttentionItem(ctx, f.task.blockedItemID())
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if stop.Status != domain.StatusOpen || stop.PRHeadSHA != earlyDispositionHead ||
		!strings.Contains(stop.Reason, "does not descend from the reviewed base "+earlyDispositionBase) {
		t.Fatalf("stop item = status %s head %s reason %q, want an open stop naming the undescended head",
			stop.Status, stop.PRHeadSHA, stop.Reason)
	}
}

func TestReentryCycleReachesReviewCollectionUnderDrainInterrupt(t *testing.T) {
	t.Parallel()
	f := seedEarlyExternalDisposition(t)
	ctx := t.Context()
	var predecessor domain.ReadyItemPRBinding
	var run domain.Run
	if err := f.st.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		if predecessor, err = tx.ReentryPredecessorBinding(ctx, *f.task.Successor); err != nil {
			return err
		}
		run, err = tx.GetRun(ctx, f.task.RunID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	now := earlyDispositionAt.Add(3 * time.Hour)
	attention := signet.NewService(f.st, signet.WithClock(func() time.Time { return now }))
	running := NewRunningWork()
	running.Interrupt()
	var fetchedHeads []string
	lane := &productionPublicationWorkflow{
		store: f.st, attention: attention, signet: attention, running: running,
		now: func() time.Time { return now }, workDir: t.TempDir(),
		transport: undescendedHeadTransport{fetchedHeads: &fetchedHeads},
	}
	binding := productionBinding{
		run:     run,
		reentry: &reentryCycle{predecessor: predecessor, branch: "feature/early"},
	}
	binding.admission.Base = domain.BaseRevision{
		Repo: predecessor.Repo, RepositoryID: predecessor.RepositoryID,
		BaseRef: predecessor.BaseRef, BaseSHA: earlyDispositionBase,
	}

	if _, err := lane.reconcileReentryTask(ctx, f.task, binding); err != nil {
		t.Fatalf("reconcile re-entry under drain interrupt: %v", err)
	}
	if len(fetchedHeads) != 1 || fetchedHeads[0] != earlyDispositionHead {
		t.Fatalf("fetched heads under drain interrupt = %v, want re-entry to advance toward review collection", fetchedHeads)
	}
}
