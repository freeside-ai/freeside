package ward

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func (b *Backend) readHolder(claim AuthStoreLeaseClaim) (AuthStoreReadHolder, error) {
	if b.cfg.AuthStoreLeaser == nil {
		return nil, failf(CheckAuthStoreMutationLease,
			"spec claims an auth-store read hold for identity %q but no leaser is configured", claim.AuthIdentityID)
	}
	holder, ok := b.cfg.AuthStoreLeaser.(AuthStoreReadHolder)
	if !ok {
		return nil, failf(CheckAuthStoreMutationLease,
			"leaser does not support auth-store read holds for identity %q", claim.AuthIdentityID)
	}
	return holder, nil
}

func (b *Backend) beginReadHeldHandoff(
	ctx context.Context,
	opener ReadHeldHandoffOpener,
	rec HandoffJournalRecord,
	claim AuthStoreLeaseClaim,
	st *runState,
) error {
	if _, err := b.readHolder(claim); err != nil {
		return err
	}
	if err := b.reserveAuthStoreLeaseSlot(claim, st); err != nil {
		return err
	}
	now, wantExpiry := b.authStoreLeaseWindow()
	rec.OpenedAt = now
	hold, err := opener.BeginReadHeld(ctx, rec, claim, now, wantExpiry)
	if err != nil {
		return fmt.Errorf("begin read-held handoff journal for identity %q: %w", claim.AuthIdentityID, err)
	}
	st.journalOpen = true
	st.journalRecoverOnly = true
	if err := b.acceptAuthStoreReadHold(ctx, claim, now, wantExpiry, hold, st); err != nil {
		return err
	}
	st.journalRecoverOnly = false
	return nil
}

func (b *Backend) acquireAuthStoreReadHold(ctx context.Context, claim AuthStoreLeaseClaim, st *runState) error {
	holder, err := b.readHolder(claim)
	if err != nil {
		return err
	}
	if err := b.reserveAuthStoreLeaseSlot(claim, st); err != nil {
		return err
	}
	now, wantExpiry := b.authStoreLeaseWindow()
	hold, err := holder.AcquireRead(ctx, claim.AuthIdentityID, claim.Holder, now, wantExpiry)
	if err != nil {
		return fmt.Errorf("acquire auth store read hold for identity %q: %w", claim.AuthIdentityID, err)
	}
	return b.acceptAuthStoreReadHold(ctx, claim, now, wantExpiry, hold, st)
}

func (b *Backend) acceptAuthStoreReadHold(
	ctx context.Context,
	claim AuthStoreLeaseClaim,
	now, wantExpiry time.Time,
	hold domain.AuthStoreReadHold,
	st *runState,
) error {
	if err := hold.Validate(); err != nil {
		return failw(CheckAuthStoreMutationLease, err, "acquired read hold for identity %q is malformed: %v", claim.AuthIdentityID, err)
	}
	if hold.AuthIdentityID != claim.AuthIdentityID || hold.Holder != claim.Holder {
		return failf(CheckAuthStoreMutationLease,
			"acquired read hold does not name the claimed identity %q and holder", claim.AuthIdentityID)
	}
	if !hold.HeldAt(now) {
		return failf(CheckAuthStoreMutationLease, "acquired read hold for identity %q is not live at acquisition", claim.AuthIdentityID)
	}
	if !hold.AcquiredAt.Equal(now) {
		return failf(CheckAuthStoreMutationLease,
			"identity %q returned a read window from an earlier acquisition", claim.AuthIdentityID)
	}
	if hold.ExpiresAt.Before(wantExpiry) {
		st.readHold, st.leaseHeld = hold, true
		reason := fmt.Sprintf("acquired read hold for identity %q ends at %s, before the run's budget needs it",
			claim.AuthIdentityID, hold.ExpiresAt)
		if problems := b.releaseAuthStoreReadHold(ctx, st); len(problems) > 0 {
			reason += "; " + strings.Join(problems, "; ")
		}
		if !st.leaseHeld {
			st.journalRecoverOnly = false
		}
		return failf(CheckAuthStoreMutationLease, "%s", reason)
	}
	st.readHold = hold
	st.leaseHeld = true
	return nil
}

func (b *Backend) verifyAuthStoreReadHoldLive(ctx context.Context, st *runState) error {
	claim := AuthStoreLeaseClaim{AuthIdentityID: st.readHold.AuthIdentityID, Holder: st.readHold.Holder}
	holder, err := b.readHolder(claim)
	if err != nil {
		return err
	}
	current, err := holder.GetRead(ctx, st.readHold.AuthIdentityID, st.readHold.Holder)
	if err != nil {
		return fmt.Errorf("re-verify auth store read hold for identity %q: %w", st.readHold.AuthIdentityID, err)
	}
	if verr := current.Validate(); verr != nil {
		return failw(CheckAuthStoreMutationLease, verr,
			"re-read read hold for identity %q is malformed: %v", st.readHold.AuthIdentityID, verr)
	}
	if !sameReadWindow(current, st.readHold) {
		return failf(CheckAuthStoreMutationLease,
			"read hold for identity %q changed before the writer started", st.readHold.AuthIdentityID)
	}
	if !current.HeldAt(b.cfg.Now()) {
		return failf(CheckAuthStoreMutationLease,
			"read hold for identity %q is no longer live before the writer started", st.readHold.AuthIdentityID)
	}
	return nil
}

func (b *Backend) releaseAuthStoreReadHold(ctx context.Context, st *runState) []string {
	if !st.leaseHeld {
		return nil
	}
	claim := AuthStoreLeaseClaim{AuthIdentityID: st.readHold.AuthIdentityID, Holder: st.readHold.Holder}
	holder, err := b.readHolder(claim)
	if err != nil {
		return []string{fmt.Sprintf("release auth store read hold for identity %q: %v", claim.AuthIdentityID, err)}
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), b.cfg.TeardownTimeout)
	defer cancel()
	if err := holder.ReleaseRead(ctx, st.readHold.AuthIdentityID, st.readHold.Holder,
		st.readHold.AcquiredAt, b.cfg.Now()); err != nil {
		if errors.Is(err, ErrLeaseWindowEnded) {
			st.leaseHeld = false
			return nil
		}
		return []string{fmt.Sprintf("release auth store read hold for identity %q: %v", st.readHold.AuthIdentityID, err)}
	}
	st.leaseHeld = false
	return nil
}

func sameReadWindow(a, b domain.AuthStoreReadHold) bool {
	return a.AuthIdentityID == b.AuthIdentityID && a.Holder == b.Holder &&
		a.AcquiredAt.Equal(b.AcquiredAt) && a.ExpiresAt.Equal(b.ExpiresAt)
}

func (st *runState) windowKind() string {
	if st.sharedWindow {
		return "read hold"
	}
	return "mutation lease"
}

func (st *runState) windowIdentity() domain.AuthIdentityID {
	if st.sharedWindow {
		return st.readHold.AuthIdentityID
	}
	return st.lease.AuthIdentityID
}

func (st *runState) windowExpiresAt() time.Time {
	if st.sharedWindow {
		return st.readHold.ExpiresAt
	}
	return st.lease.ExpiresAt
}
