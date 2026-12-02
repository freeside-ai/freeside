package domain_test

import (
	"errors"
	"math"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

// TestControlPlaneSeat is the seat gate's table: one row per refusal, each
// returning the zero Seat, and the standalone and portable grants. A
// portable record alone, with no observed head, grants nothing.
func TestControlPlaneSeat(t *testing.T) {
	t.Parallel()
	standalone := domain.ControlPlane{ID: "cp-1", Mode: domain.ControlPlaneStandalone}
	portable := domain.ControlPlane{ID: "cp-1", Mode: domain.ControlPlanePortable}
	host := func(id domain.EnrolledHostID) *domain.EnrolledHostID { return &id }
	head := func(mutate func(*domain.RemoteHead)) *domain.RemoteHead {
		h := validRemoteHead()
		mutate(&h)
		return &h
	}
	asIs := func(*domain.RemoteHead) {}
	cases := []struct {
		name      string
		plane     domain.ControlPlane
		localHost *domain.EnrolledHostID
		observed  *domain.RemoteHead
		wantErr   error
	}{
		{"standalone", standalone, nil, nil, nil},
		{"standalone with a local host", standalone, host("studio"), nil, nil},
		{"portable with its own portable head", portable, host("studio"), head(asIs), nil},
		{"standalone given a head", standalone, host("studio"), head(asIs), domain.ErrSeatHeadInStandalone},
		{"portable with no observed head", portable, host("studio"), nil, domain.ErrSeatNoObservedHead},
		{"portable with no local host", portable, nil, head(asIs), domain.ErrSeatNoLocalHost},
		{"portable with an empty local host", portable, host(""), head(asIs), domain.ErrSeatNoLocalHost},
		{
			"head for another control plane", portable, host("studio"),
			head(func(h *domain.RemoteHead) { h.ControlPlaneID = "cp-2" }), domain.ErrSeatOtherControlPlane,
		},
		{
			"activating head", portable, host("studio"),
			head(func(h *domain.RemoteHead) { h.Mode = domain.RemoteHeadActivating }), domain.ErrSeatHeadNotPortable,
		},
		{
			"abandoned head", portable, host("studio"),
			head(func(h *domain.RemoteHead) { h.Mode = domain.RemoteHeadAbandoned }), domain.ErrSeatHeadNotPortable,
		},
		{"head naming another host", portable, host("laptop"), head(asIs), domain.ErrSeatHeldByOtherHost},
		{
			"invalid head", portable, host("studio"),
			head(func(h *domain.RemoteHead) { h.ActiveEpoch = 0 }), domain.ErrInvalidRemoteHead,
		},
		{
			"record with no id",
			domain.ControlPlane{Mode: domain.ControlPlanePortable},
			host("studio"), head(asIs),
			domain.ErrEmptyID,
		},
		{
			"record with an unknown mode",
			domain.ControlPlane{ID: "cp-1", Mode: "replicated"},
			host("studio"), head(asIs),
			domain.ErrInvalidControlPlane,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			seat, err := tc.plane.Seat(tc.localHost, tc.observed)
			if !errors.Is(err, tc.wantErr) || (tc.wantErr == nil) != (err == nil) {
				t.Fatalf("Seat() error = %v, want %v", err, tc.wantErr)
			}
			if tc.wantErr != nil && seat != (domain.Seat{}) {
				t.Fatalf("refused Seat() = %+v, want the zero Seat", seat)
			}
		})
	}
}

// TestSeatReadsTheSameInEitherMode: a standalone seat has epoch 1, no host,
// and every position durable; a portable seat carries the observed head's
// epoch and host, and positions up to its frontier are durable.
func TestSeatReadsTheSameInEitherMode(t *testing.T) {
	t.Parallel()
	local := domain.EnrolledHostID("studio")
	observed := validRemoteHead()
	standalone, err := domain.ControlPlane{ID: "cp-1", Mode: domain.ControlPlaneStandalone}.Seat(&local, nil)
	if err != nil {
		t.Fatalf("standalone Seat(): %v", err)
	}
	portable, err := domain.ControlPlane{ID: "cp-1", Mode: domain.ControlPlanePortable}.Seat(&local, &observed)
	if err != nil {
		t.Fatalf("portable Seat(): %v", err)
	}
	cases := []struct {
		name       string
		seat       domain.Seat
		epoch      int64
		host       *domain.EnrolledHostID
		durable    []int64
		notDurable []int64
	}{
		{"standalone", standalone, domain.StandaloneEpoch, nil, []int64{0, 42, math.MaxInt64}, []int64{-1}},
		{
			"portable", portable, observed.ActiveEpoch, &local,
			[]int64{0, observed.JournalFrontier},
			[]int64{-1, observed.JournalFrontier + 1},
		},
		{"zero", domain.Seat{}, 0, nil, nil, []int64{-1, 0, 42, math.MaxInt64}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := tc.seat.ActiveEpoch(); got != tc.epoch {
				t.Errorf("ActiveEpoch() = %d, want %d", got, tc.epoch)
			}
			got := tc.seat.ActiveHostID()
			if (got == nil) != (tc.host == nil) || (got != nil && *got != *tc.host) {
				t.Errorf("ActiveHostID() = %v, want %v", got, tc.host)
			}
			for _, position := range tc.durable {
				if !tc.seat.Durable(position) {
					t.Errorf("Durable(%d) = false, want true", position)
				}
			}
			for _, position := range tc.notDurable {
				if tc.seat.Durable(position) {
					t.Errorf("Durable(%d) = true, want false", position)
				}
			}
		})
	}
}

// TestRemoteHeadValidate: one refusal per rule the head keeps. Validate
// accepts every mode; only the seat gate refuses a head that isn't portable.
func TestRemoteHeadValidate(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		mutate  func(*domain.RemoteHead)
		wantErr error
	}{
		{"portable", func(*domain.RemoteHead) {}, nil},
		{"activating", func(h *domain.RemoteHead) { h.Mode = domain.RemoteHeadActivating }, nil},
		{"abandoned", func(h *domain.RemoteHead) { h.Mode = domain.RemoteHeadAbandoned }, nil},
		{"empty journal", func(h *domain.RemoteHead) { h.JournalFrontier = 0 }, nil},
		{"missing control plane id", func(h *domain.RemoteHead) { h.ControlPlaneID = "" }, domain.ErrEmptyID},
		{"missing mode", func(h *domain.RemoteHead) { h.Mode = "" }, domain.ErrInvalidRemoteHead},
		{"unknown mode", func(h *domain.RemoteHead) { h.Mode = "standalone" }, domain.ErrInvalidRemoteHead},
		{"missing active host", func(h *domain.RemoteHead) { h.ActiveHostID = "" }, domain.ErrEmptyID},
		{"epoch 0", func(h *domain.RemoteHead) { h.ActiveEpoch = 0 }, domain.ErrInvalidRemoteHead},
		{"missing checkpoint", func(h *domain.RemoteHead) { h.CheckpointID = "" }, domain.ErrEmptyID},
		{"negative journal frontier", func(h *domain.RemoteHead) { h.JournalFrontier = -1 }, domain.ErrInvalidRemoteHead},
		{"malformed blob closure digest", func(h *domain.RemoteHead) { h.BlobClosureDigest = "sha256:short" }, domain.ErrInvalidDigest},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			head := validRemoteHead()
			tc.mutate(&head)
			if err := head.Validate(); !errors.Is(err, tc.wantErr) || (tc.wantErr == nil) != (err == nil) {
				t.Fatalf("Validate() = %v, want %v", err, tc.wantErr)
			}
		})
	}
}

func validRemoteHead() domain.RemoteHead {
	return domain.RemoteHead{
		ControlPlaneID: "cp-1", Mode: domain.RemoteHeadPortable, ActiveHostID: "studio", ActiveEpoch: 3,
		CheckpointID: "ckpt-1", JournalFrontier: 42,
		BlobClosureDigest: "sha256:2222222222222222222222222222222222222222222222222222222222222222",
	}
}
