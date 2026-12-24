package domain

import (
	"fmt"
	"slices"
	"time"
)

type RestartBlockerKind string

const (
	RestartBlockerExecutionLaunch RestartBlockerKind = "execution_launch"
	RestartBlockerReviewLaunch    RestartBlockerKind = "review_launch"
	RestartBlockerVerificationJob RestartBlockerKind = "verification_job"
	RestartBlockerImageBuild      RestartBlockerKind = "image_build"
	RestartBlockerProbe           RestartBlockerKind = "probe"
	RestartBlockerProofPass       RestartBlockerKind = "proof_pass"
	RestartBlockerPublication     RestartBlockerKind = "publication"
	RestartBlockerCredentialLease RestartBlockerKind = "credential_lease" //nolint:gosec // G101 false positive: a blocker kind, not a credential.
)

var AllRestartBlockerKinds = []RestartBlockerKind{
	RestartBlockerExecutionLaunch,
	RestartBlockerReviewLaunch,
	RestartBlockerVerificationJob,
	RestartBlockerImageBuild,
	RestartBlockerProbe,
	RestartBlockerProofPass,
	RestartBlockerPublication,
	RestartBlockerCredentialLease,
}

func (k RestartBlockerKind) valid() bool {
	switch k {
	case RestartBlockerExecutionLaunch, RestartBlockerReviewLaunch, RestartBlockerVerificationJob,
		RestartBlockerImageBuild, RestartBlockerProbe, RestartBlockerProofPass, RestartBlockerPublication,
		RestartBlockerCredentialLease:
		return true
	default:
		return false
	}
}

type KeepCordonedLaunches string

const (
	KeepCordonedNone       KeepCordonedLaunches = "none"
	KeepCordonedDaemonHost KeepCordonedLaunches = "daemon_host"
	KeepCordonedAllHosts   KeepCordonedLaunches = "all_hosts"
)

var AllKeepCordonedLaunches = []KeepCordonedLaunches{
	KeepCordonedNone,
	KeepCordonedDaemonHost,
	KeepCordonedAllHosts,
}

func (k KeepCordonedLaunches) valid() bool {
	switch k {
	case KeepCordonedNone, KeepCordonedDaemonHost, KeepCordonedAllHosts:
		return true
	default:
		return false
	}
}

func (k KeepCordonedLaunches) Valid() bool { return k.valid() }

type RestartBlocker struct {
	Kind  RestartBlockerKind `json:"kind"`
	Count int                `json:"count"`
}

type RestartReadiness struct {
	Ready    bool                   `json:"ready"`
	Drain    *UpdateDrainTransition `json:"drain"`
	Blockers []RestartBlocker       `json:"blockers"`
	AsOf     time.Time              `json:"as_of"`
}

func NewRestartReadiness(
	drain *UpdateDrainTransition, counts map[RestartBlockerKind]int, asOf time.Time,
) (RestartReadiness, error) {
	blockers := []RestartBlocker{}
	for _, kind := range AllRestartBlockerKinds {
		if counts[kind] > 0 {
			blockers = append(blockers, RestartBlocker{Kind: kind, Count: counts[kind]})
		}
	}
	readiness := RestartReadiness{
		Ready:    drain != nil && len(blockers) == 0,
		Drain:    drain,
		Blockers: blockers,
		AsOf:     asOf,
	}
	if err := readiness.Validate(); err != nil {
		return RestartReadiness{}, err
	}
	return readiness, nil
}

func (r RestartReadiness) Validate() error {
	if r.Drain != nil {
		if err := r.Drain.Validate(); err != nil {
			return fmt.Errorf("restart readiness drain: %w", err)
		}
		if r.Drain.State != UpdateDrainDraining {
			return fmt.Errorf("restart readiness drain state %q: %w", r.Drain.State, ErrRestartReadinessInconsistent)
		}
	}
	if r.Blockers == nil {
		return fmt.Errorf("restart readiness blockers are nil: %w", ErrRestartReadinessInconsistent)
	}
	last := -1
	for _, blocker := range r.Blockers {
		if !blocker.Kind.valid() {
			return fmt.Errorf("restart blocker kind %q: %w", blocker.Kind, ErrInvalidRestartBlockerKind)
		}
		if blocker.Count < 1 {
			return fmt.Errorf("restart blocker %q count %d: %w", blocker.Kind, blocker.Count, ErrRestartReadinessInconsistent)
		}
		position := slices.Index(AllRestartBlockerKinds, blocker.Kind)
		if position <= last {
			return fmt.Errorf("restart blocker %q out of order: %w", blocker.Kind, ErrRestartReadinessInconsistent)
		}
		last = position
	}
	if r.Ready != (r.Drain != nil && len(r.Blockers) == 0) {
		return fmt.Errorf("restart readiness ready %t: %w", r.Ready, ErrRestartReadinessInconsistent)
	}
	if r.AsOf.IsZero() {
		return fmt.Errorf("restart readiness as_of: %w", ErrMissingTimestamp)
	}
	if r.AsOf.Location() != time.UTC {
		return fmt.Errorf("restart readiness as_of: %w", ErrTimestampNotUTC)
	}
	return nil
}
