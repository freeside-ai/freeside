package domain

import (
	"fmt"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
)

// RemoteHeadMode is the state of a portable control plane's remote head
// (plan §5.10). Only RemoteHeadPortable grants authority; an activating or
// abandoned head is recovery evidence. The zero value is invalid.
type RemoteHeadMode string

const (
	// RemoteHeadActivating: the activation ceremony created the head and
	// hasn't yet passed every standby's takeover-readiness checks.
	RemoteHeadActivating RemoteHeadMode = "activating"
	// RemoteHeadPortable: the head grants its active host the seat at its
	// active epoch.
	RemoteHeadPortable RemoteHeadMode = "portable"
	// RemoteHeadAbandoned: an activation that was conditionally abandoned;
	// standalone resumed from its local frontier.
	RemoteHeadAbandoned RemoteHeadMode = "abandoned"
)

// AllRemoteHeadModes is the single registration point for remote-head modes.
var AllRemoteHeadModes = []RemoteHeadMode{RemoteHeadActivating, RemoteHeadPortable, RemoteHeadAbandoned}

func (m RemoteHeadMode) valid() bool {
	switch m {
	case RemoteHeadActivating, RemoteHeadPortable, RemoteHeadAbandoned:
		return true
	default:
		return false
	}
}

// RemoteHead is the portable control plane's one conditional-write head
// (plan §5.10): the checkpoint, the journal frontier after it, the blob
// closure, and the active host and epoch. Every mode names an active host:
// an activating head names the initial one. The daemon never stores a head;
// a caller passes one it just observed to ControlPlane.Seat.
type RemoteHead struct {
	ControlPlaneID ControlPlaneID `json:"control_plane_id"`
	Mode           RemoteHeadMode `json:"mode"`
	ActiveHostID   EnrolledHostID `json:"active_host_id"`
	// ActiveEpoch is at least 1; a takeover advances it.
	ActiveEpoch int64 `json:"active_epoch"`
	// CheckpointID names the complete checkpoint the journal follows, as
	// BackupCheckpoint.CheckpointID does.
	CheckpointID string `json:"checkpoint_id"`
	// JournalFrontier is the highest durable position in the journal that
	// follows the checkpoint. Position 0 is the checkpoint itself, so a head
	// whose journal holds nothing past it has frontier 0. The journal unit
	// may refine the type before anything stores a head.
	JournalFrontier   int64  `json:"journal_frontier"`
	BlobClosureDigest Digest `json:"blob_closure_digest"`
}

// Validate reports whether the head names a control plane, a known mode, an
// active host, an epoch of at least 1, a checkpoint, a non-negative journal
// frontier, and a well-formed blob closure digest.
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

// StandaloneEpoch is the implicit active epoch of a standalone control plane
// (plan §5.9): the value publish.InstallationAuthorityStore writes into its
// pending-intent stamps today.
const StandaloneEpoch int64 = 1

// Seat is the control plane's one seat of authority as this host holds it:
// the active epoch, the active enrolled host, and how far the journal is
// durable. Only ControlPlane.Seat builds one, so its fields are unexported.
// The zero Seat holds nothing: epoch 0, no host, and nothing durable.
type Seat struct {
	epoch int64
	// host is the head's active host in portable mode and empty in
	// standalone, which names none.
	host EnrolledHostID
	// portable is true when the seat came from an observed head, so only
	// positions up to frontier are durable.
	portable bool
	frontier int64
}

// ActiveEpoch is the epoch an effect taken under the seat binds to:
// StandaloneEpoch in standalone, the observed head's in portable, and 0 for
// the zero Seat.
func (s Seat) ActiveEpoch() int64 { return s.epoch }

// ActiveHostID is the enrolled host the observed head names, or nil in
// standalone and for the zero Seat.
func (s Seat) ActiveHostID() *EnrolledHostID {
	if s.host == "" {
		return nil
	}
	host := s.host
	return &host
}

// Durable reports whether journalPosition is durable under the seat: every
// non-negative position in standalone, where local storage is the frontier;
// a position at or below the head's journal frontier in portable; and
// nothing for the zero Seat or a negative position.
func (s Seat) Durable(journalPosition int64) bool {
	if s.epoch < StandaloneEpoch || journalPosition < 0 {
		return false
	}
	return !s.portable || journalPosition <= s.frontier
}

// Seat is the Tier A gate that answers whether this host holds the control
// plane's one seat (plan §5.9, §5.10), at which epoch, and what is durable.
// It has no caller until the fencing slice (tracker #266); callers then take
// the Seat it returns and never ask which mode they are in.
//
// It re-checks, on every call and from nothing stored: that c is a valid
// record. In standalone, that no head was passed: a standalone plane
// answers from its record alone, with StandaloneEpoch, no host, and
// everything durable. In portable, that localHost names this machine's
// enrolled host; that observed is present and valid; that it names c; that
// its mode is RemoteHeadPortable, since an activating or abandoned head is
// recovery evidence and grants nothing; and that its active host is
// localHost. The seat then carries the head's epoch, host, and journal
// frontier. observed must be a head the caller has just read from the
// remote store; no stored row alone yields a portable seat, because the
// store keeps no head. Every refusal returns the zero Seat.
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
