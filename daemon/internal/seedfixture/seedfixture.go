package seedfixture

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

type Name string

const Representative Name = "representative"

var AllNames = []Name{Representative}

func (n Name) valid() bool {
	switch n {
	case Representative:
		return true
	default:
		return false
	}
}

func Parse(raw string) (Name, error) {
	name := Name(raw)
	if !name.valid() {
		known := make([]string, len(AllNames))
		for i, n := range AllNames {
			known[i] = string(n)
		}
		return "", fmt.Errorf("unknown fixture %q (known: %s)", raw, strings.Join(known, ", "))
	}
	return name, nil
}

var ErrStoreNotEmpty = errors.New("store already holds runs or attention items")

var AdmissionCapabilities = domain.NewCapabilitySnapshot(
	domain.CapDetachableWorkspace, domain.CapPostExitExport, domain.CapReadOnlyRemount,
)

type Inventory struct {
	Projects           int
	Tasks              int
	Runs               int
	AttentionItems     int
	WorkUnitPRBindings int
}

func Seed(ctx context.Context, st *store.Store, name Name) (Inventory, error) {
	if err := requireEmpty(ctx, st); err != nil {
		return Inventory{}, err
	}
	switch name {
	case Representative:
		return seedRepresentative(ctx, st)
	}
	return Inventory{}, fmt.Errorf("seed fixture %q: %w", name, errUnknownName)
}

var errUnknownName = errors.New("unknown fixture name")

func requireEmpty(ctx context.Context, st *store.Store) error {
	return st.Read(ctx, func(tx *store.ReadTx) error {
		runs, err := tx.ListRuns(ctx)
		if err != nil {
			return err
		}
		items, err := tx.ListAttentionItems(ctx)
		if err != nil {
			return err
		}
		if len(runs) > 0 || len(items) > 0 {
			return ErrStoreNotEmpty
		}
		return nil
	})
}
