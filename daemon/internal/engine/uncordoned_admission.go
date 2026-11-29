package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

// errHostsClosed marks a launch that no host can take now: an uncordoned one
// with no host open to it, or a recorded attempt under the cordon with no host
// to move to. It joins the *domain.CordonedLaunchCapError the launch holds
// under, so the hold names each host and what closes it, but the launch joins
// no cordoned launch order (recordLaunchOrder): it waits on a host, not on the
// cap, and holds back no cordoned launch behind it.
var errHostsClosed = errors.New("no execution host can take the launch")

// uncordonedPlacement is the host an uncordoned writer launch is admitted
// on, and what its admission binds there: under unattended, the
// configuration the host runs the class under and the capabilities its
// passed proof of that configuration declares; under attended_dev, neither.
type uncordonedPlacement struct {
	host         domain.ExecutionHostID
	digest       domain.Digest
	capabilities domain.CapabilitySnapshot
}

// placeUncordoned finds the hosts an uncordoned writer launch of class can
// run on under mode (#3629). It re-checks, from the host records and proofs read
// in one transaction, the three things an uncordoned launch needs: a host
// whose run account isn't the daemon owner's, which is the only place the
// Simulator and desktop-control settings are honored; a host open to the
// launch; and, under unattended, a passed proof of the class's
// configuration on that host. A host is closed to the launch by each
// condition that closes every launch except the recorded proof_not_current,
// which is the cordoned class's, by a no_simulator or no_desktop_control the
// class needs, by the conditions of the class's settings on the daemon
// owner's account, and under unattended by proof_not_current when this daemon
// yields no configuration for the class on the host, or no passed proof of it
// exists there that declares the class's unattended floor
// (domain.RequiredCapabilities), so a weaker proof on one host never shadows a
// full one on another. It returns each open host's placement, in id order, for
// the store to choose among by worktree, load, and count
// (store.AdmissionOffers), and the conditions that close each other host. When
// none is open it refuses with a *domain.CordonedLaunchCapError naming every
// host and its conditions, with none ahead, joined with
// errHostsClosed. It writes nothing; the store re-checks the run
// account (store.ReadTx.RequireUncordonedHost) and the proof
// (store.ReadTx.RequireBackendConformant) when the admission is recorded, and
// the start authority again before the driver starts it. Only the store closes a
// host whose Simulator or desktop another run holds
// (store.WriteTx.RequireSimulatorFree, RequireDesktopControlFree).
func (e *Engine) placeUncordoned(
	ctx context.Context, mode domain.OperatingMode, class domain.RunnerBackendClass,
) ([]uncordonedPlacement, map[domain.ExecutionHostID][]domain.ExecutionHostCondition, error) {
	floor, err := domain.RequiredCapabilities(mode, class, nil)
	if err != nil {
		return nil, nil, fmt.Errorf("place the %s launch: %w", class, err)
	}
	var (
		hold   domain.CordonedLaunchHold
		open   []uncordonedPlacement
		closed = make(map[domain.ExecutionHostID][]domain.ExecutionHostCondition)
	)
	if err := e.store.Read(ctx, func(tx *store.ReadTx) error {
		hosts, err := tx.ListExecutionHosts(ctx)
		if err != nil {
			return err
		}
		for _, host := range hosts {
			closing, placement, err := e.uncordonedHostConditions(ctx, tx, mode, class, floor, host)
			if err != nil {
				return err
			}
			if len(closing) == 0 {
				open = append(open, placement)
			} else {
				closed[host.ID] = closing
			}
			hold.Hosts = append(hold.Hosts, domain.CordonedLaunchHost{HostID: host.ID, Conditions: closing})
		}
		return nil
	}); err != nil {
		return nil, nil, fmt.Errorf("place the %s launch: %w", class, err)
	}
	if len(open) > 0 {
		return open, closed, nil
	}
	return nil, nil, fmt.Errorf("place the %s launch: %w",
		class, errors.Join(errHostsClosed, &domain.CordonedLaunchCapError{Hold: hold}))
}

// uncordonedHostConditions returns what closes host to an uncordoned launch
// of class with floor, in domain.AllExecutionHostConditions order and never
// nil, and where it is empty the placement on host.
func (e *Engine) uncordonedHostConditions(
	ctx context.Context, tx *store.ReadTx, mode domain.OperatingMode,
	class domain.RunnerBackendClass, floor []domain.RunnerCapability, host domain.ExecutionHost,
) ([]domain.ExecutionHostCondition, uncordonedPlacement, error) {
	needs := func(condition domain.ExecutionHostCondition) bool {
		return (condition == domain.ExecutionHostNoSimulator && class.NeedsSimulator()) ||
			(condition == domain.ExecutionHostNoDesktopControl && class.NeedsDesktopControl())
	}
	closing := make(map[domain.ExecutionHostCondition]bool)
	if host.RunAccount.DaemonOwner {
		closing[domain.ExecutionHostNoSimulator] = class.NeedsSimulator()
		closing[domain.ExecutionHostNoDesktopControl] = class.NeedsDesktopControl()
	}
	for _, observed := range host.Conditions {
		// The cordoned class's proof decides this condition. The class's own
		// proof decides here, below.
		if observed.Condition == domain.ExecutionHostProofNotCurrent {
			continue
		}
		if observed.Condition.ClosesEveryLaunch() || needs(observed.Condition) {
			closing[observed.Condition] = true
		}
	}
	placement := uncordonedPlacement{host: host.ID}
	if mode == domain.ModeUnattended {
		digest, capabilities, proved, err := e.admission.hostProof(ctx, tx, host.ID, class, floor)
		if err != nil {
			return nil, uncordonedPlacement{}, err
		}
		placement.digest, placement.capabilities = digest, capabilities
		closing[domain.ExecutionHostProofNotCurrent] = !proved
	}
	conditions := []domain.ExecutionHostCondition{}
	for _, condition := range domain.AllExecutionHostConditions {
		if closing[condition] {
			conditions = append(conditions, condition)
		}
	}
	return conditions, placement, nil
}

// hostRefusal marks a dispatch refused of an attempt admitted under the
// cordon on a named host so that it holds only that attempt
// (ErrCordonNotConformant). The proof, the configuration, and the pre-job
// probe it was refused for are those of one extra host, which may be off, and
// say nothing about the work behind it. Any other error, and one of any other
// attempt, a cordoned one on the daemon's host among them, is returned
// unchanged.
func (e *Engine) hostRefusal(ctx context.Context, invocation domain.InvocationID, err error) error {
	if !refusedForHost(err) {
		return err
	}
	var admission domain.ExecutionAdmission
	if readErr := e.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		admission, err = tx.GetExecutionAdmissionRecord(ctx, invocation)
		if errors.Is(err, store.ErrNotFound) {
			return nil
		}
		return err
	}); readErr != nil {
		return errors.Join(err, readErr)
	}
	return holdForHost(err, admission)
}

// holdOffers is holdForHost for the write that places one of offers. It also
// holds the attempt when an offered named host was removed between the read
// that offered it and that write, which the store answers with no host-specific
// refusal: the next pass leaves the host out of its offers.
func (e *Engine) holdOffers(ctx context.Context, err error, offers ...domain.ExecutionAdmission) error {
	if !errors.Is(err, store.ErrNotFound) && !errors.Is(err, domain.ErrUncordonedOnDaemonOwnerHost) {
		return holdForHost(err, offers...)
	}
	removed := false
	if readErr := e.store.Read(ctx, func(tx *store.ReadTx) error {
		hosts, err := tx.ListExecutionHosts(ctx)
		if err != nil {
			return err
		}
		removed = slices.ContainsFunc(offers, func(offer domain.ExecutionAdmission) bool {
			return !slices.ContainsFunc(hosts, func(host domain.ExecutionHost) bool { return host.ID == offer.Host() })
		})
		return nil
	}); readErr != nil {
		return errors.Join(err, readErr)
	}
	if removed {
		return errors.Join(ErrCordonNotConformant, err)
	}
	return err
}

// holdForHost is hostRefusal for an attempt whose admission, or the offers of
// one not stored yet, the caller holds. An attempt with any offer on a named
// host is held, because the refusal may be that host's.
func holdForHost(err error, offers ...domain.ExecutionAdmission) error {
	if !refusedForHost(err) || !slices.ContainsFunc(offers, func(offer domain.ExecutionAdmission) bool {
		return offer.Host() != domain.DaemonHostID && domain.RunnerBackendClass(offer.Backend).RunsUnderCordon()
	}) {
		return err
	}
	return errors.Join(ErrCordonNotConformant, err)
}

// refusedForHost reports a refusal of a class's proof, its configuration, or
// its pre-job probe.
func refusedForHost(err error) bool {
	return slices.ContainsFunc([]error{
		exec.ErrPreJobRefused, store.ErrBackendNotConformant,
		domain.ErrConformanceConfigurationUnbound, domain.ErrAdmissionConfigurationMismatch,
		domain.ErrAdmissionExceedsConformance,
	}, func(refusal error) bool { return errors.Is(err, refusal) })
}

// unstartedHostLaunch returns the admission of a closed workflow's launch
// which the driver never started and which holds its host, or nil. A
// Simulator launch holds any host (store.ReadTx.SimulatorLaunches), and every
// launch holds a named one (store.ReadTx.ExecutionHostLaunches), which could
// then never be removed or, once declared lost, return (#2167). Nothing else
// would ever end it. One the driver knows, or can't answer for, keeps its host: the
// driver records how that one ends, or Stop ends it when the driver had saved
// its intent and won't restart it in a closed workflow
// (stage.ErrWorkflowClosed).
func (e *Engine) unstartedHostLaunch(
	ctx context.Context, invocation domain.InvocationID,
) (*domain.ExecutionAdmission, error) {
	var admission domain.ExecutionAdmission
	if err := e.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		admission, err = tx.GetExecutionAdmissionRecord(ctx, invocation)
		if errors.Is(err, store.ErrNotFound) {
			return nil
		}
		return err
	}); err != nil {
		return nil, err
	}
	if !domain.RunnerBackendClass(admission.Backend).NeedsSimulator() && admission.Host() == domain.DaemonHostID {
		return nil, nil
	}
	if _, err := e.driver.Inspect(ctx, invocation); !errors.Is(err, exec.ErrUnknownInvocation) {
		return nil, nil
	}
	return &admission, nil
}
