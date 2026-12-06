package publish

import (
	"context"
	"errors"
	"fmt"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

type AuthorizationSource interface {
	Authorization(ctx context.Context, id domain.Digest) (domain.CandidateAuthorization, bool, error)
}

type StoreAuthorizationSource struct {
	store *store.Store
}

func NewStoreAuthorizationSource(s *store.Store) (*StoreAuthorizationSource, error) {
	if s == nil {
		return nil, errors.New("authorization source: nil store")
	}
	return &StoreAuthorizationSource{store: s}, nil
}

func (a *StoreAuthorizationSource) Authorization(ctx context.Context, id domain.Digest) (domain.CandidateAuthorization, bool, error) {
	var auth domain.CandidateAuthorization
	err := a.store.Read(ctx, func(tx *store.ReadTx) error {
		got, err := tx.GetCandidateAuthorization(ctx, id)
		if err != nil {
			return err
		}
		auth = got
		return nil
	})
	if errors.Is(err, store.ErrNotFound) {
		return domain.CandidateAuthorization{}, false, nil
	}
	if err != nil {
		return domain.CandidateAuthorization{}, false, fmt.Errorf("authorization %q: %w", id, err)
	}
	return auth, true, nil
}

var _ AuthorizationSource = (*StoreAuthorizationSource)(nil)
