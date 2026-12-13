package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
	"github.com/freeside-ai/freeside/daemon/internal/verify"
)

const (
	productionBaseComparisonKind    = "production_base_comparison"
	productionBaseComparisonVersion = "freeside.production-base-comparison/v1"
)

type productionBaseComparison struct {
	Version  string             `json:"version"`
	TaskKey  string             `json:"task_key"`
	HeadSHA  string             `json:"head_sha"`
	BaseSHA  string             `json:"base_sha"`
	Outcome  verify.BaseOutcome `json:"outcome"`
	Artifact domain.Artifact    `json:"artifact"`
}

func baseComparisonKey(checkpointKey string) string { return checkpointKey + "/base-comparison" }

func baseComparisonAccount(headSHA string, comparison verify.BaseComparison) string {
	run := fmt.Sprintf("%s on base commit %s, on host %s as %s",
		comparison.Command(), comparison.BaseSHA, comparison.Placement.ExecutionHostID, comparison.Placement.IsolationClass)
	blocks := fmt.Sprintf("The failure on candidate %s still blocks publication.\n", headSHA)
	switch comparison.Outcome {
	case verify.BaseOutcomePassed:
		return fmt.Sprintf("The failed command passes on the base.\n\nFreeside ran %s. It exited 0.\n\n%s", run, blocks)
	case verify.BaseOutcomeFailed:
		return fmt.Sprintf("The failed command also fails on the base.\n\n"+
			"Freeside ran %s. It exited %d. The cause may be the host or the default branch; Freeside can't tell which.\n\n%s",
			run, comparison.ExitCode, blocks)
	case verify.BaseOutcomeMissing:
		return fmt.Sprintf("Freeside couldn't compare the failed command with the base.\n\n"+
			"Freeside tried to run %s, and got no result: %s.\n\n%s",
			run, reentryQuoted(comparison.MissingReason), blocks)
	}
	return ""
}

type preparedBaseComparison struct {
	key      string
	artifact domain.Artifact
	payload  []byte
}

func (w *productionPublicationWorkflow) prepareBaseComparison(
	checkpointKey string, task productionPublicationTask, comparison *verify.BaseComparison,
	recipe domain.Digest, recipes map[domain.Digest]bool, createdAt time.Time,
) (*preparedBaseComparison, error) {
	if comparison == nil {
		return nil, nil
	}
	evidence, err := daemonVerificationEvidence(task.verificationInvocationID(), task.HeadSHA, recipe,
		baseComparisonAccount(task.HeadSHA, *comparison), createdAt, recipes)
	if err != nil {
		return nil, err
	}
	artifacts, err := w.storeVerificationEvidence([]verify.Evidence{evidence})
	if err != nil {
		return nil, err
	}
	payload, err := json.Marshal(productionBaseComparison{
		Version: productionBaseComparisonVersion, TaskKey: task.intentKey(),
		HeadSHA: task.HeadSHA, BaseSHA: comparison.BaseSHA, Outcome: comparison.Outcome,
		Artifact: artifacts[0],
	})
	if err != nil {
		return nil, err
	}
	return &preparedBaseComparison{
		key: baseComparisonKey(checkpointKey), artifact: artifacts[0], payload: payload,
	}, nil
}

func (p *preparedBaseComparison) persist(ctx context.Context, tx *store.WriteTx) error {
	if p == nil {
		return nil
	}
	if err := tx.PutArtifact(ctx, p.artifact); err != nil {
		return err
	}
	entry, _, err := tx.RecordInbox(ctx, p.key, productionBaseComparisonKind, p.payload)
	if err != nil {
		return err
	}
	if entry.Kind != productionBaseComparisonKind || !bytes.Equal(entry.Payload, p.payload) {
		return fmt.Errorf("base comparison %q disagrees with stored row: %w", p.key, domain.ErrImmutableTransition)
	}
	return nil
}

func (w *productionPublicationWorkflow) loadBaseComparison(
	ctx context.Context, checkpointKey string, task productionPublicationTask, baseSHA string,
) (comparison productionBaseComparison, found bool, err error) {
	key := baseComparisonKey(checkpointKey)
	var entry store.QueueEntry
	err = w.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		entry, err = tx.GetInbox(ctx, key)
		return err
	})
	if errors.Is(err, store.ErrNotFound) {
		return productionBaseComparison{}, false, nil
	}
	if err != nil {
		return productionBaseComparison{}, false, err
	}
	if entry.Kind != productionBaseComparisonKind {
		return productionBaseComparison{}, false, fmt.Errorf("base comparison %q has kind %q: %w",
			key, entry.Kind, domain.ErrParentKeyMismatch)
	}
	if err := strictjson.Decode(
		entry.Payload, &comparison, strictjson.TolerateInvalidUTF8, strictjson.NoLimit,
	); err != nil {
		return productionBaseComparison{}, false, fmt.Errorf("decode base comparison %q: %w",
			key, errors.Join(err, domain.ErrParentKeyMismatch))
	}
	if comparison.Version != productionBaseComparisonVersion || comparison.TaskKey != task.intentKey() ||
		comparison.HeadSHA != task.HeadSHA || comparison.BaseSHA != baseSHA || !comparison.Outcome.Valid() {
		return productionBaseComparison{}, false, fmt.Errorf("base comparison %q disagrees with task: %w",
			key, domain.ErrParentKeyMismatch)
	}
	if err := verifyArtifactBlob(w.artifacts, comparison.Artifact); err != nil {
		return productionBaseComparison{}, false, fmt.Errorf("verify base comparison artifact: %w",
			retryableOrTerminal(ctx, err, domain.ErrParentKeyMismatch))
	}
	return comparison, true, nil
}

func (w *productionPublicationWorkflow) withBaseComparison(
	ctx context.Context, checkpointKey string, task productionPublicationTask, baseSHA string,
	artifacts []domain.Artifact,
) ([]domain.Artifact, error) {
	comparison, found, err := w.loadBaseComparison(ctx, checkpointKey, task, baseSHA)
	if err != nil || !found {
		return artifacts, err
	}
	return append(slices.Clone(artifacts), comparison.Artifact), nil
}
