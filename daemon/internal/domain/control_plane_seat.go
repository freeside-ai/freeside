package domain

import (
	"fmt"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
)

type RemoteHeadMode string

const (
	RemoteHeadActivating RemoteHeadMode = "activating"
	RemoteHeadPortable   RemoteHeadMode = "portable"
	RemoteHeadAbandoned  RemoteHeadMode = "abandoned"
)

var AllRemoteHeadModes = []RemoteHeadMode{RemoteHeadActivating, RemoteHeadPortable, RemoteHeadAbandoned}

func (m RemoteHeadMode) valid() bool {
	switch m {
	case RemoteHeadActivating, RemoteHeadPortable, RemoteHeadAbandoned:
		return true
	default:
		return false
	}
}

type RemoteHead struct {
	ControlPlaneID    ControlPlaneID `json:"control_plane_id"`
	Mode              RemoteHeadMode `json:"mode"`
	ActiveHostID      EnrolledHostID `json:"active_host_id"`
	ActiveEpoch       int64          `json:"active_epoch"`
	CheckpointID      string         `json:"checkpoint_id"`
	JournalFrontier   int64          `json:"journal_frontier"`
	BlobClosureDigest Digest         `json:"blob_closure_digest"`
}

func (h RemoteHead) Validate() error {
	if h.ControlPlaneID == "" {
		return fmt.Errorf("remote head control_plane_id: %w", ErrEmptyID)
	}
	if !h.Mode.valid() {
		return fmt.Errorf("remote head mode %q: %w", h.Mode, ErrInvalidRemoteHead)
	}
	if h.ActiveHostID == "" {
		return fmt.Errorf("remote head active_host_id: %w", ErrEmptyID)
	}
	if h.ActiveEpoch < 1 {
		return fmt.Errorf("remote head active_epoch %d: %w", h.ActiveEpoch, ErrInvalidRemoteHead)
	}
	if h.CheckpointID == "" {
		return fmt.Errorf("remote head checkpoint_id: %w", ErrEmptyID)
	}
	if h.JournalFrontier < 0 {
		return fmt.Errorf("remote head journal_frontier %d: %w", h.JournalFrontier, ErrInvalidRemoteHead)
	}
	if !contentaddr.Valid(string(h.BlobClosureDigest)) {
		return fmt.Errorf("remote head blob_closure_digest %q: %w", h.BlobClosureDigest, ErrInvalidDigest)
	}
	return nil
}

const StandaloneEpoch int64 = 1

type Seat struct {
	epoch    int64
	host     EnrolledHostID
	portable bool
	frontier int64
}

func (s Seat) ActiveEpoch() int64 { return s.epoch }

func (s Seat) ActiveHostID() *EnrolledHostID {
	if s.host == "" {
		return nil
	}
	host := s.host
	return &host
}

func (s Seat) Durable(journalPosition int64) bool {
	if s.epoch < StandaloneEpoch || journalPosition < 0 {
		return false
	}
	return !s.portable || journalPosition <= s.frontier
}

func (c ControlPlane) Seat(localHost *EnrolledHostID, observed *RemoteHead) (Seat, error) {
	if err := c.Validate(); err != nil {
		return Seat{}, fmt.Errorf("control plane seat: %w", err)
	}
	switch c.Mode {
	case ControlPlaneStandalone:
		if observed != nil {
			return Seat{}, fmt.Errorf("control plane %q seat: %w", c.ID, ErrSeatHeadInStandalone)
		}
		return Seat{epoch: StandaloneEpoch}, nil
	case ControlPlanePortable:
		return c.portableSeat(localHost, observed)
	}
	return Seat{}, fmt.Errorf("control plane %q mode %q: %w", c.ID, c.Mode, ErrInvalidControlPlane)
}

func (c ControlPlane) portableSeat(localHost *EnrolledHostID, observed *RemoteHead) (Seat, error) {
	if localHost == nil || *localHost == "" {
		return Seat{}, fmt.Errorf("control plane %q seat: %w", c.ID, ErrSeatNoLocalHost)
	}
	if observed == nil {
		return Seat{}, fmt.Errorf("control plane %q seat: %w", c.ID, ErrSeatNoObservedHead)
	}
	head := *observed
	if err := head.Validate(); err != nil {
		return Seat{}, fmt.Errorf("control plane %q seat: %w", c.ID, err)
	}
	if head.ControlPlaneID != c.ID {
		return Seat{}, fmt.Errorf("control plane %q seat: head names %q: %w",
			c.ID, head.ControlPlaneID, ErrSeatOtherControlPlane)
	}
	if head.Mode != RemoteHeadPortable {
		return Seat{}, fmt.Errorf("control plane %q seat: head mode %q: %w", c.ID, head.Mode, ErrSeatHeadNotPortable)
	}
	if head.ActiveHostID != *localHost {
		return Seat{}, fmt.Errorf("control plane %q seat: head names host %q, not %q: %w",
			c.ID, head.ActiveHostID, *localHost, ErrSeatHeldByOtherHost)
	}
	return Seat{epoch: head.ActiveEpoch, host: head.ActiveHostID, portable: true, frontier: head.JournalFrontier}, nil
}
