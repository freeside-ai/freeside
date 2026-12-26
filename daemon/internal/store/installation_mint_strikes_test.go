package store_test

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

const mintStrikeLimit = 3

func installationMintStrikeFixture() store.InstallationMintStrike {
	requestedAt := time.Date(2026, 10, 14, 12, 0, 0, 123456789, time.UTC)
	return store.InstallationMintStrike{
		InstallationID: 424242,
		RegistrationID: 4365457,
		RequestedAt:    requestedAt,
		HeldUntil:      requestedAt.Add(69 * time.Minute),
	}
}

func mintStrikeAt(requestedAt time.Time) store.InstallationMintStrike {
	strike := installationMintStrikeFixture()
	strike.RequestedAt = requestedAt
	strike.HeldUntil = requestedAt.Add(69 * time.Minute)
	return strike
}

func recordMintStrike(t *testing.T, s *store.Store, strike store.InstallationMintStrike) error {
	t.Helper()
	return s.WriteInternal(context.Background(), func(tx *store.InternalTx) error {
		return tx.RecordInstallationMintStrike(context.Background(), strike, mintStrikeLimit)
	})
}

func releaseMintStrike(t *testing.T, s *store.Store, strike store.InstallationMintStrike) {
	t.Helper()
	if err := s.WriteInternal(context.Background(), func(tx *store.InternalTx) error {
		return tx.ReleaseInstallationMintStrike(context.Background(), strike.InstallationID, strike.RequestedAt)
	}); err != nil {
		t.Fatalf("release strike: %v", err)
	}
}

func readMintStrikes(t *testing.T, s *store.Store, installationID int64) []store.InstallationMintStrike {
	t.Helper()
	var strikes []store.InstallationMintStrike
	err := s.Read(context.Background(), func(tx *store.ReadTx) error {
		var err error
		strikes, err = tx.InstallationMintStrikes(context.Background(), installationID)
		return err
	})
	if err != nil {
		t.Fatalf("read strikes: %v", err)
	}
	return strikes
}

func mintStrikeEqual(a, b store.InstallationMintStrike) bool {
	return a.InstallationID == b.InstallationID && a.RegistrationID == b.RegistrationID &&
		a.RequestedAt.Equal(b.RequestedAt) && a.HeldUntil.Equal(b.HeldUntil)
}

func requireMintStrikes(t *testing.T, got []store.InstallationMintStrike, want ...store.InstallationMintStrike) {
	t.Helper()
	if !slices.EqualFunc(got, want, mintStrikeEqual) {
		t.Fatalf("strikes = %+v, want %+v", got, want)
	}
}

func TestInstallationMintStrikeLimitCountsOnlyUnexpiredStrikes(t *testing.T) {
	t.Parallel()
	s := openStore(t, store.Options{})
	first := installationMintStrikeFixture()
	first.RequestedAt = first.RequestedAt.In(time.FixedZone("PDT", -7*60*60))
	second := mintStrikeAt(first.RequestedAt.Add(time.Minute))
	third := mintStrikeAt(first.RequestedAt.Add(2 * time.Minute))
	for _, strike := range []store.InstallationMintStrike{first, second, third} {
		if err := recordMintStrike(t, s, strike); err != nil {
			t.Fatalf("record: %v", err)
		}
	}
	got := readMintStrikes(t, s, first.InstallationID)
	requireMintStrikes(t, got, first, second, third)
	if got[0].RequestedAt.Location() != time.UTC {
		t.Fatalf("requested_at location = %v, want UTC", got[0].RequestedAt.Location())
	}

	other := installationMintStrikeFixture()
	other.InstallationID = 525252
	if err := recordMintStrike(t, s, other); err != nil {
		t.Fatalf("another installation shares the limit: %v", err)
	}

	justBefore := mintStrikeAt(first.HeldUntil.Add(-time.Nanosecond))
	var limit *store.InstallationMintStrikeLimitError
	if err := recordMintStrike(t, s, justBefore); !errors.As(err, &limit) ||
		limit.InstallationID != first.InstallationID || !limit.HeldUntil.Equal(first.HeldUntil) {
		t.Fatalf("fourth strike = %v, want the limit until %s", err, first.HeldUntil)
	}
	requireMintStrikes(t, readMintStrikes(t, s, first.InstallationID), first, second, third)

	overLimit := s.WriteInternal(t.Context(), func(tx *store.InternalTx) error {
		return tx.RecordInstallationMintStrike(t.Context(), justBefore, 2)
	})
	if !errors.As(overLimit, &limit) || !limit.HeldUntil.Equal(second.HeldUntil) {
		t.Fatalf("three strikes over a limit of two = %v, want the limit until %s", overLimit, second.HeldUntil)
	}

	atDeadline := mintStrikeAt(first.HeldUntil)
	if err := recordMintStrike(t, s, atDeadline); err != nil {
		t.Fatalf("record at the oldest deadline: %v", err)
	}
	requireMintStrikes(t, readMintStrikes(t, s, first.InstallationID), second, third, atDeadline)

	releaseMintStrike(t, s, third)
	releaseMintStrike(t, s, third)
	requireMintStrikes(t, readMintStrikes(t, s, first.InstallationID), second, atDeadline)
	requireMintStrikes(t, readMintStrikes(t, s, other.InstallationID), other)
}

func TestInstallationMintStrikeNeverReplacesOneOfTheSameInstant(t *testing.T) {
	t.Parallel()
	s := openStore(t, store.Options{})
	strike := installationMintStrikeFixture()
	if err := recordMintStrike(t, s, strike); err != nil {
		t.Fatalf("record: %v", err)
	}
	same := strike
	same.HeldUntil = strike.HeldUntil.Add(time.Hour)
	if err := recordMintStrike(t, s, same); err == nil {
		t.Fatal("a second mint took over the first one's strike")
	}
	requireMintStrikes(t, readMintStrikes(t, s, strike.InstallationID), strike)
}

func TestInstallationMintStrikeLimitHoldsAcrossHandles(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "store.db")
	daemon := storetest.Open(t, path, store.Options{})
	onboard := storetest.Open(t, path, store.Options{})
	first := installationMintStrikeFixture()
	for i := range mintStrikeLimit - 1 {
		if err := recordMintStrike(t, daemon, mintStrikeAt(first.RequestedAt.Add(time.Duration(i)*time.Second))); err != nil {
			t.Fatalf("record: %v", err)
		}
	}
	start := make(chan struct{})
	results := make(chan error)
	for i, handle := range []*store.Store{daemon, onboard} {
		strike := mintStrikeAt(first.RequestedAt.Add(time.Minute + time.Duration(i)*time.Second))
		go func() {
			<-start
			results <- recordMintStrike(t, handle, strike)
		}()
	}
	close(start)
	recorded := 0
	for range 2 {
		err := <-results
		var limit *store.InstallationMintStrikeLimitError
		switch {
		case err == nil:
			recorded++
		case !errors.As(err, &limit):
			t.Fatalf("record = %v, want success or the limit", err)
		}
	}
	if recorded != 1 {
		t.Fatalf("%d of two concurrent mints took the last strike, want 1", recorded)
	}
	if got := readMintStrikes(t, onboard, first.InstallationID); len(got) != mintStrikeLimit {
		t.Fatalf("%d strikes stored, want %d", len(got), mintStrikeLimit)
	}
}

func TestInstallationMintStrikeRejections(t *testing.T) {
	t.Parallel()
	s := openStore(t, store.Options{})
	cases := map[string]struct {
		mutate func(*store.InstallationMintStrike)
		want   string
	}{
		"installation": {func(h *store.InstallationMintStrike) { h.InstallationID = 0 }, "installation id 0 is not positive"},
		"registration": {func(h *store.InstallationMintStrike) { h.RegistrationID = -1 }, "registration id -1 is not positive"},
		"requested":    {func(h *store.InstallationMintStrike) { h.RequestedAt = time.Time{} }, "zero time"},
		"deadline":     {func(h *store.InstallationMintStrike) { h.HeldUntil = time.Time{} }, "zero time"},
		"order":        {func(h *store.InstallationMintStrike) { h.HeldUntil = h.RequestedAt }, "deadline is not after the request"},
	}
	for name, tc := range cases {
		strike := installationMintStrikeFixture()
		tc.mutate(&strike)
		err := recordMintStrike(t, s, strike)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want %q", name, err, tc.want)
		}
	}
	requireMintStrikes(t, readMintStrikes(t, s, installationMintStrikeFixture().InstallationID))
}
