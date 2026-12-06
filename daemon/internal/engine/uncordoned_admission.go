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

var errHostsClosed = errors.New("no execution host can take the launch")

type uncordonedPlacement struct {
	host         domain.ExecutionHostID
	digest       domain.Digest
	capabilities domain.CapabilitySnapshot
}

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

func holdForHost(err error, offers ...domain.ExecutionAdmission) error {
	if !refusedForHost(err) || !slices.ContainsFunc(offers, func(offer domain.ExecutionAdmission) bool {
		return offer.Host() != domain.DaemonHostID && domain.RunnerBackendClass(offer.Backend).RunsUnderCordon()
	}) {
		return err
	}
	return errors.Join(ErrCordonNotConformant, err)
}

func refusedForHost(err error) bool {
	return slices.ContainsFunc([]error{
		exec.ErrPreJobRefused, store.ErrBackendNotConformant,
		domain.ErrConformanceConfigurationUnbound, domain.ErrAdmissionConfigurationMismatch,
		domain.ErrAdmissionExceedsConformance,
	}, func(refusal error) bool { return errors.Is(err, refusal) })
}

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
