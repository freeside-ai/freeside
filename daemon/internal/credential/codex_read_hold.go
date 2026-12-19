package credential

import (
	"context"
	"errors"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func holdCodexGeneration(
	ctx context.Context, st *store.Store, id domain.ClientEnrollmentID, ordinal int,
	admit func(domain.ClientEnrollment) bool,
	use func(ctx context.Context, gen domain.EnrollmentGeneration, held func() bool) error,
) error {
	holder, err := NewCredentialReadHolder()
	if err != nil {
		return errUsageCredential
	}
	now := func() time.Time { return time.Now().UTC() }
	start := now()
	expires := start.Add(DefaultCredentialReadHold)
	ctx, cancel := context.WithDeadline(ctx, expires)
	defer cancel()
	var hold domain.AuthStoreReadHold
	var gen domain.EnrollmentGeneration
	err = st.WriteInternal(ctx, func(tx *store.InternalTx) error {
		e, err := tx.GetClientEnrollment(ctx, id)
		if err != nil || !admit(e) || e.CredentialMode != domain.CredentialSubscriptionContained || !e.SupportsReadOnlyAuthSnapshot {
			return errUsageCredential
		}
		identity, err := tx.GetAuthIdentity(ctx, e.AuthIdentityID)
		if err != nil || !identity.Enabled || identity.Provider != domain.AuthProviderOpenAI || identity.AccountBinding != e.AccountBinding || e.AccountBinding == "" {
			return errUsageCredential
		}
		hold, err = tx.AcquireAuthStoreReadHold(ctx, e.AuthIdentityID, holder, start, expires)
		if err != nil {
			return err
		}
		gen, err = tx.CurrentEnrollmentGeneration(ctx, e.ID)
		if err != nil || gen.Ordinal != ordinal || gen.AccountBinding != e.AccountBinding {
			return errUsageCredential
		}
		return tx.RequireGenerationUnmarked(ctx, e.ID, gen.Ordinal)
	})
	if errors.Is(err, store.ErrLeaseHeld) {
		return errors.New("the Codex credentials are being updated. Retry after renewal finishes")
	}
	if err != nil {
		return errUsageCredential
	}
	defer CredentialReader{Store: st, Now: now}.ReleaseHold(ctx, hold)
	held := func() bool { return hold.HeldAt(now()) }
	err = use(ctx, gen, held)
	if !held() {
		return errors.Join(errUsageCredential, err)
	}
	return err
}

type CodexModelCollector struct {
	Store     *store.Store
	InputRoot string
	List      func(ctx context.Context, snapshot runnerio.CodexAccessSnapshot, account string) (runnerio.ModelReport, error)
}

func (c CodexModelCollector) Discover(
	ctx context.Context, id domain.ClientEnrollmentID, ordinal int,
) (runnerio.ModelReport, error) {
	var report runnerio.ModelReport
	err := holdCodexGeneration(ctx, c.Store, id, ordinal, codexSubscriptionEnrollment,
		func(ctx context.Context, gen domain.EnrollmentGeneration, held func() bool) error {
			snapshot, err := codexStoredSnapshot(c.InputRoot, gen, nil)
			if err != nil || !held() {
				return errUsageCredential
			}
			report, err = c.List(ctx, snapshot, gen.AccountBinding)
			return err
		})
	if err != nil {
		return runnerio.ModelReport{}, err
	}
	return report, nil
}
