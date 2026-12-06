package publish

import (
	"context"
	"errors"
	"fmt"

	"github.com/freeside-ai/freeside/daemon/internal/store"
)

type StoreLedger struct {
	store *store.Store
}

func NewStoreLedger(s *store.Store) (*StoreLedger, error) {
	if s == nil {
		return nil, errors.New("ledger: nil store")
	}
	return &StoreLedger{store: s}, nil
}

func (l *StoreLedger) Record(ctx context.Context, key, kind string, payload []byte, claim *Reservation) (prior []byte, recorded bool, err error) {
	var (
		stored   []byte
		inserted bool
	)
	err = l.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		var err error
		stored, inserted, err = commitReservedIntent(ctx, tx, key, kind, payload, claim)
		return err
	})
	if err != nil {
		return nil, false, fmt.Errorf("ledger: record intent %q: %w", key, err)
	}
	return stored, inserted, nil
}

var _ IntentLedger = (*StoreLedger)(nil)
