package engine

import (
	"context"
	"errors"
	"fmt"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

type reentryRebaseSubject struct {
	unit         domain.WorkUnitPRBinding
	reviewedBase string
	reviewedHead string
}

func (w *productionPublicationWorkflow) proveReentryRebase(
	ctx context.Context, task productionPublicationTask, checkout PublicationCheckout,
	predecessor domain.ReadyItemPRBinding,
) (done bool, err error) {
	if task.Successor.Reentry.Reason != domain.ReadinessInvalidationHeadChanged {
		return false, nil
	}
	transport, ok := w.transport.(RebaseProofTransport)
	if !ok {
		return false, nil
	}
	subject, found, err := w.reentryRebaseSubject(ctx, task, predecessor)
	if err != nil || !found {
		return false, err
	}
	var recorded domain.WorkUnitRebaseProof
	readErr := w.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		recorded, err = tx.GetWorkUnitRebaseProof(ctx, subject.unit.UnitID, task.HeadSHA)
		return err
	})
	switch {
	case readErr == nil:
		if recorded.ReviewedHeadSHA != subject.reviewedHead || recorded.ReviewedBaseSHA != subject.reviewedBase {
			return false, nil
		}
		if !recorded.Proven {
			return false, nil
		}
		return true, w.endReentryCycleQuietly(ctx, task, reentryRebaseProvenReason(recorded), nil)
	case !errors.Is(readErr, store.ErrNotFound):
		return false, readErr
	}
	if err := transport.FetchPullHead(ctx, checkout, predecessor.PRNumber, task.HeadSHA, subject.reviewedHead); err != nil {
		if unprovable(err) {
			return false, nil
		}
		return false, err
	}
	verdict, err := transport.ProveRebase(ctx, checkout, subject.reviewedBase, subject.reviewedHead, task.HeadSHA)
	if err != nil {
		if unprovable(err) {
			return false, nil
		}
		return false, err
	}
	proof := domain.WorkUnitRebaseProof{
		UnitID: subject.unit.UnitID, RepositoryID: subject.unit.RepositoryID, PRNumber: subject.unit.PRNumber,
		ReviewedBaseSHA: subject.reviewedBase, ReviewedHeadSHA: subject.reviewedHead,
		ProvenHeadSHA: task.HeadSHA, ReviewedTreeSHA: verdict.TreeSHA,
		LandingBaseSHA: verdict.LandingBaseSHA, LandingTreeSHA: verdict.LandingTreeSHA,
		Proven: verdict.Proven, Detail: verdict.Detail, RecordedAt: w.now().UTC(),
	}
	record := func(tx *store.InternalTx) error { return tx.RecordWorkUnitRebaseProof(ctx, proof) }
	if !proof.Proven {
		return false, w.store.WriteInternal(ctx, record)
	}
	return true, w.endReentryCycleQuietly(ctx, task, reentryRebaseProvenReason(proof), record)
}

func (w *productionPublicationWorkflow) reentryRebaseSubject(
	ctx context.Context, task productionPublicationTask, predecessor domain.ReadyItemPRBinding,
) (subject reentryRebaseSubject, found bool, err error) {
	err = w.store.Read(ctx, func(tx *store.ReadTx) error {
		declaration, err := tx.GetWorkUnitDeclarationByRun(ctx, task.RunID)
		if err != nil {
			return err
		}
		unit, err := tx.GetWorkUnitPRBinding(ctx, declaration.ID)
		if err != nil {
			return err
		}
		review, err := tx.LatestReviewRecord(ctx, task.RunID)
		if err != nil {
			return err
		}
		found = review.Outcome == domain.ReviewClean &&
			predecessor.RunID == task.RunID &&
			unit.RepositoryID == predecessor.RepositoryID && unit.PRNumber == predecessor.PRNumber &&
			review.HeadSHA == predecessor.HeadSHA && review.BaseSHA == task.Successor.Reentry.BaseSHA &&
			task.HeadSHA != review.HeadSHA
		subject = reentryRebaseSubject{unit: unit, reviewedBase: review.BaseSHA, reviewedHead: review.HeadSHA}
		return nil
	})
	if errors.Is(err, store.ErrNotFound) {
		return reentryRebaseSubject{}, false, nil
	}
	return subject, found, err
}

func unprovable(err error) bool {
	return errors.Is(err, publish.ErrGitTransport) || errors.Is(err, publish.ErrReviewedHeadUnavailable) ||
		errors.Is(err, publish.ErrRemoteMissingHead) || errors.Is(err, publish.ErrRemoteMissingBase)
}

func reentryRebaseProvenReason(proof domain.WorkUnitRebaseProof) string {
	onto := "the reviewed base " + proof.ReviewedBaseSHA
	if proof.LandingBaseSHA != "" {
		onto = fmt.Sprintf("target branch commit %s, which is newer than the reviewed base %s",
			proof.LandingBaseSHA, proof.ReviewedBaseSHA)
	}
	return fmt.Sprintf(
		"Superseded because pull request head %s is the reviewed head %s rebased onto %s, so it needs no new review.",
		proof.ProvenHeadSHA, proof.ReviewedHeadSHA, onto)
}

func (w *productionPublicationWorkflow) reentryPullMerged(
	ctx context.Context, task productionPublicationTask,
) (bool, error) {
	var merged bool
	err := w.store.Read(ctx, func(tx *store.ReadTx) error {
		predecessor, err := tx.ReentryPredecessorBinding(ctx, *task.Successor)
		if err != nil {
			return err
		}
		fact, err := tx.LatestPullMergeFact(ctx, predecessor.RepositoryID, predecessor.PRNumber)
		if errors.Is(err, store.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		merged = fact.Merged
		return nil
	})
	return merged, err
}

const reentryPullMergedReason = "Superseded because the pull request merged while readiness was re-entering; the merge decides completion."

func (w *productionPublicationWorkflow) endReentryCycleQuietly(
	ctx context.Context, task productionPublicationTask, reason string, record func(*store.InternalTx) error,
) error {
	if err := w.supersedeBlockedHold(ctx, task, reason, nil); err != nil {
		return err
	}
	if err := w.store.Write(ctx, func(tx *store.WriteTx) error {
		if record != nil {
			if err := record(&tx.InternalTx); err != nil {
				return err
			}
		}
		ready, err := tx.GetAttentionItem(ctx, task.readyItemID())
		switch {
		case errors.Is(err, store.ErrNotFound):
		case err != nil:
			return err
		case ready.Status == domain.StatusOpen:
			ready.ItemVersion++
			ready, err = ready.ConcludeByDaemon(domain.ConcludedBySupersession, w.now().UTC(), reason, nil)
			if err != nil {
				return err
			}
			if err := tx.PutAttentionItem(ctx, ready); err != nil {
				return err
			}
		}
		return tx.ClearRunHold(ctx, task.RunID)
	}); err != nil {
		return err
	}
	return w.finishTask(ctx, task)
}
