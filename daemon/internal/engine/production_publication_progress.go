package engine

import (
	"context"
	"fmt"
	"reflect"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/importer"
)

type productionPublicationProgress string

const (
	productionPublicationProgressUnverified      productionPublicationProgress = "unverified"
	productionPublicationProgressVerified        productionPublicationProgress = "verified"
	productionPublicationProgressIntentFinalized productionPublicationProgress = "intent_finalized"
	productionPublicationProgressReady           productionPublicationProgress = "ready"
)

var allProductionPublicationProgresses = []productionPublicationProgress{
	productionPublicationProgressUnverified,
	productionPublicationProgressVerified,
	productionPublicationProgressIntentFinalized,
	productionPublicationProgressReady,
}

func (p productionPublicationProgress) valid() bool {
	switch p {
	case productionPublicationProgressUnverified, productionPublicationProgressVerified,
		productionPublicationProgressIntentFinalized, productionPublicationProgressReady:
		return true
	default:
		return false
	}
}

func (p productionPublicationProgress) hasCheckpoint() bool {
	switch p {
	case productionPublicationProgressUnverified:
		return false
	case productionPublicationProgressVerified, productionPublicationProgressIntentFinalized,
		productionPublicationProgressReady:
		return true
	}
	return false
}

func productionPublicationProgressOf(
	checkpointFound, readyExists, finalizedIntent bool,
) (productionPublicationProgress, bool) {
	switch {
	case readyExists && !checkpointFound:
		return "", false
	case !checkpointFound:
		return productionPublicationProgressUnverified, true
	case readyExists:
		return productionPublicationProgressReady, true
	case finalizedIntent:
		return productionPublicationProgressIntentFinalized, true
	default:
		return productionPublicationProgressVerified, true
	}
}

func (w *productionPublicationWorkflow) readPublicationProgress(
	ctx context.Context,
	task productionPublicationTask,
	binding productionBinding,
	imported importer.Result,
) (productionPublicationProgress, productionVerificationCheckpoint, error) {
	checkpoint, found, err := w.loadCheckpoint(ctx, task, binding)
	if err != nil {
		return "", productionVerificationCheckpoint{}, err
	}
	readyExists, err := w.hasReadyItemRecord(ctx, task)
	if err != nil {
		return "", productionVerificationCheckpoint{}, err
	}
	finalizedIntent := false
	if found {
		if !reflect.DeepEqual(checkpoint.Imported, imported) {
			return "", productionVerificationCheckpoint{}, fmt.Errorf(
				"verification checkpoint import account disagrees with reconstruction: %w",
				domain.ErrParentKeyMismatch)
		}
		finalizedIntent, err = w.hasFinalizedPublicationIntent(ctx, task.PublicationID)
		if err != nil {
			return "", productionVerificationCheckpoint{}, err
		}
	}
	progress, ok := productionPublicationProgressOf(found, readyExists, finalizedIntent)
	if !ok {
		return "", productionVerificationCheckpoint{}, fmt.Errorf(
			"ready item %q has no verification checkpoint: %w",
			task.readyItemID(), domain.ErrParentKeyMismatch,
		)
	}
	return progress, checkpoint, nil
}
