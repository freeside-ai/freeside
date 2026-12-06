package daemoncompose

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"

	"github.com/freeside-ai/freeside/daemon/internal/seedfixture"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func SeedStartupFixture(
	parent context.Context, st *store.Store, fixture seedfixture.Name, dbPath string, logger *slog.Logger,
) error {
	inventory, err := seedfixture.Seed(parent, st, fixture)
	if errors.Is(err, seedfixture.ErrStoreNotEmpty) {
		return fmt.Errorf("-seed-fixture: store %q already holds runs or attention items", dbPath)
	}
	if err != nil {
		return fmt.Errorf("-seed-fixture %s: %w (store %q may be partially seeded; delete it before retrying)",
			fixture, err, dbPath)
	}
	if logger != nil {
		logger.Info("seeded fixture", "fixture", fixture,
			"projects", inventory.Projects, "tasks", inventory.Tasks, "runs", inventory.Runs,
			"attention_items", inventory.AttentionItems)
	}
	return nil
}

func MaintainLocalBackups(
	parent context.Context, st *store.Store, blobs *signet.BlobStore, localBackupFiles *store.LocalBackupFiles,
	logger *slog.Logger,
) (*store.LocalBackupProducer, error) {
	localBackups, err := localBackupFiles.NewProducer(st)
	if err != nil {
		return nil, err
	}
	if restored, err := signet.RestoreProposalEvidence(parent, st, blobs); err != nil {
		fmt.Fprintln(os.Stderr, "freesided:", err)
	} else if restored > 0 && logger != nil {
		logger.Info("restored effect-proposal evidence bodies", "count", restored)
	}
	if err := localBackups.Maintain(parent); err != nil {
		if !errors.Is(err, store.ErrBackupClosureIncomplete) {
			return nil, err
		}
		fmt.Fprintln(os.Stderr, "freesided:", err)
	}
	return localBackups, nil
}
