package engine

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/exec/stage"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

type CordonedCheckPort interface {
	Check(ctx context.Context, check CordonedCheck) (CordonedCheckEnd, error)
	RecoverCheck(ctx context.Context, runID string) (CordonedCheckEnd, error)
	ReleaseFinished(ctx context.Context, runIDs []string)
}

type CordonedCheck struct {
	RunID                        string
	Workspace                    string
	Repository, BaseRef, BaseSHA string
	Argv                         []string
	Class                        domain.RunnerBackendClass
	OperatingMode                domain.OperatingMode
}

type CordonedCheckEnd struct {
	EndedBy   stage.CordonEndedBy
	ExitCode  int
	Output    []byte
	Truncated bool
	Reason    string
}

type CordonedCheckPorts map[domain.ExecutionHostID]CordonedCheckPort

var errNoCheckPort = errors.New("no check port is composed for the admission's host")

func (p CordonedCheckPorts) on(admission domain.CordonedCheckAdmission) (CordonedCheckPort, error) {
	port := p[admission.ExecutionHostID]
	if port == nil {
		return nil, fmt.Errorf("check admission %s on host %q: %w",
			admission.InvocationID, admission.ExecutionHostID, errNoCheckPort)
	}
	return port, nil
}

func WithCordonedChecks(ports CordonedCheckPorts) Option {
	return func(e *Engine) error {
		if len(ports) == 0 {
			return errors.New("with cordoned checks: no ports")
		}
		for host, port := range ports {
			if host == "" || port == nil {
				return fmt.Errorf("with cordoned checks: host %q has no port", host)
			}
		}
		e.cordonedChecks = maps.Clone(ports)
		return nil
	}
}

var errCordonedCheckUnavailable = errors.New("the verification's checks can't be admitted")

func (e *Engine) admitCordonedCheck(
	ctx context.Context, task productionPublicationTask, commands int, secondPlace bool,
) (domain.CordonedCheckAdmission, error) {
	invocationID := task.verificationInvocationID()
	ported := e.cordonedChecks[domain.DaemonHostID] != nil
	named := e.admission != nil && len(e.admission.namedHosts) != 0
	if !named && !ported {
		return domain.CordonedCheckAdmission{}, checkUnavailable(invocationID, "no check port is composed", nil)
	}
	mode, err := e.checkJob(task)
	if err != nil {
		return domain.CordonedCheckAdmission{}, err
	}
	cordon, composed := e.admission.cordons[domain.DaemonHostID]
	if !named && !composed {
		return domain.CordonedCheckAdmission{}, checkUnavailable(
			invocationID, "no cordon is composed on the daemon's host", nil)
	}
	floor, err := domain.RequiredCapabilities(mode, domain.BackendCordonedHostProcess, nil)
	if err != nil {
		return domain.CordonedCheckAdmission{}, checkUnavailable(invocationID, "the mode has no cordoned minimum", err)
	}
	var (
		hosts  []hostAdmission
		closed = make(map[domain.ExecutionHostID][]domain.ExecutionHostCondition)
	)
	if composed {
		declared, err := exec.CheckCapabilities(cordon.backend, floor)
		switch {
		case err == nil:
			hosts = append(hosts, hostAdmission{
				host: domain.DaemonHostID, snapshot: declared, configurationDigest: cordon.configurationDigest,
			})
		case named:
			closed[domain.DaemonHostID] = []domain.ExecutionHostCondition{domain.ExecutionHostProofNotCurrent}
		default:
			return domain.CordonedCheckAdmission{}, checkUnavailable(
				invocationID, "the cordon's declaration is below the minimum", err)
		}
	}
	if named {
		extra, err := e.admission.namedCordonOffers(ctx, e.store, mode, floor, closed)
		if err != nil {
			return domain.CordonedCheckAdmission{}, err
		}
		var hold domain.CordonedLaunchHold
		if hosts, hold, err = e.closeCheckHosts(ctx, mode, append(hosts, extra...), closed); err != nil {
			return domain.CordonedCheckAdmission{}, err
		}
		if len(hosts) == 0 {
			return domain.CordonedCheckAdmission{}, fmt.Errorf("cordoned check %s: %w",
				invocationID, errors.Join(errHostsClosed, &domain.CordonedLaunchCapError{Hold: hold}))
		}
	}
	offers := store.CordonedCheckOffers{Closed: closed, SecondPlace: secondPlace}
	admittedAt := e.admission.now().UTC()
	for _, host := range hosts {
		offers.Offers = append(offers.Offers, store.CordonedCheckOffer{
			Admission: domain.CordonedCheckAdmission{
				InvocationID: invocationID, RunID: task.RunID,
				IsolationClass: domain.BackendCordonedHostProcess, ExecutionHostID: host.host,
				BackendConfigurationDigest: cmp.Or(host.configurationDigest, domain.UnboundBackendConfigurationDigest),
				OperatingMode:              mode, Commands: commands, Places: 1, AdmittedAt: admittedAt,
			},
			Capabilities: host.snapshot.Declared.Snapshot(),
		})
	}
	return e.admitCheckOffers(ctx, task, offers)
}

func (e *Engine) closeCheckHosts(
	ctx context.Context, mode domain.OperatingMode, offered []hostAdmission,
	closed map[domain.ExecutionHostID][]domain.ExecutionHostCondition,
) ([]hostAdmission, domain.CordonedLaunchHold, error) {
	const class = domain.BackendCordonedHostProcess
	var hold domain.CordonedLaunchHold
	if err := e.store.Read(ctx, func(tx *store.ReadTx) error {
		hosts, err := tx.ListExecutionHosts(ctx)
		if err != nil {
			return err
		}
		for _, host := range hosts {
			closing := make(map[domain.ExecutionHostCondition]bool)
			for _, condition := range closed[host.ID] {
				closing[condition] = true
			}
			for _, observed := range host.Conditions {
				if observed.Condition.ClosesEveryLaunch() {
					closing[observed.Condition] = true
				}
			}
			at := slices.IndexFunc(offered, func(offer hostAdmission) bool { return offer.host == host.ID })
			switch {
			case at < 0:
				if len(closing) == 0 {
					closing[domain.ExecutionHostUnreachable] = true
				}
			case e.cordonedChecks[host.ID] == nil:
				closing[domain.ExecutionHostUnreachable] = true
			case host.ID == domain.DaemonHostID && mode == domain.ModeUnattended:
				offer := offered[at]
				proof, found, err := tx.LatestConfigurationConformance(ctx, host.ID, class, offer.configurationDigest)
				if err != nil {
					return fmt.Errorf("host %q %s proof: %w", host.ID, class, err)
				}
				declared := offer.snapshot.Declared.Snapshot()
				if !found || proof.Outcome != domain.ConformancePassed ||
					len(domain.MissingCapabilities(proof.Capabilities, declared)) != 0 {
					closing[domain.ExecutionHostProofNotCurrent] = true
				}
			}
			conditions := []domain.ExecutionHostCondition{}
			for _, condition := range domain.AllExecutionHostConditions {
				if closing[condition] {
					conditions = append(conditions, condition)
				}
			}
			if len(conditions) != 0 {
				closed[host.ID] = conditions
				offered = slices.DeleteFunc(offered, func(offer hostAdmission) bool { return offer.host == host.ID })
			}
			hold.Hosts = append(hold.Hosts, domain.CordonedLaunchHost{HostID: host.ID, Conditions: conditions})
		}
		return nil
	}); err != nil {
		return nil, domain.CordonedLaunchHold{}, fmt.Errorf("offer the %s check: %w", class, err)
	}
	return offered, hold, nil
}

func checkUnavailable(invocation domain.InvocationID, reason string, cause error) error {
	return fmt.Errorf("check admission %s: %s: %w",
		invocation, reason, errors.Join(errCordonedCheckUnavailable, cause))
}

func (e *Engine) checkJob(task productionPublicationTask) (domain.OperatingMode, error) {
	invocationID := task.verificationInvocationID()
	if e.admission == nil {
		return "", checkUnavailable(invocationID, "admission is not configured", nil)
	}
	if role, ok := wardInvocationRole(task.RunID, invocationID); ok {
		return "", fmt.Errorf("check admission %s runs the ward role %s: %w",
			invocationID, role, domain.ErrParentKeyMismatch)
	}
	if !ownVerificationInvocation(task) {
		return "", fmt.Errorf("check admission %s is not one of run %s's verifications: %w",
			invocationID, task.RunID, domain.ErrParentKeyMismatch)
	}
	mode := e.admission.environment.OperatingMode
	switch mode {
	case domain.ModeAttendedDev, domain.ModeUnattended:
		return mode, nil
	}
	return "", fmt.Errorf("check admission %s under mode %q: %w",
		invocationID, mode, domain.ErrInvalidOperatingMode)
}

func (e *Engine) admitCheckOffers(
	ctx context.Context, task productionPublicationTask, offers store.CordonedCheckOffers,
) (domain.CordonedCheckAdmission, error) {
	invocationID := task.verificationInvocationID()
	var admitted domain.CordonedCheckAdmission
	err := e.store.Write(ctx, func(tx *store.WriteTx) error {
		if err := requireTaskExecutionOpen(ctx, &tx.ReadTx, task.RunID); err != nil {
			return err
		}
		var err error
		if admitted, err = tx.AdmitCheckOffers(ctx, offers); err != nil {
			return err
		}
		return clearCheckHold(ctx, tx, task.RunID, invocationID)
	})
	switch {
	case err == nil:
		return admitted, nil
	case errors.Is(err, domain.ErrCordonedLaunchCap):
		return domain.CordonedCheckAdmission{}, err
	case store.ConformanceRefusal(err):
		return domain.CordonedCheckAdmission{}, checkUnavailable(invocationID, "the host's proof doesn't admit it", err)
	case errors.Is(err, domain.ErrUncordonedOnDaemonOwnerHost):
		return domain.CordonedCheckAdmission{}, checkUnavailable(invocationID, "the host's run account doesn't admit it", err)
	case errors.Is(err, store.ErrCordonedCheckClassChanged):
		return domain.CordonedCheckAdmission{}, checkUnavailable(invocationID, "it holds its place under another class", err)
	case errors.Is(err, store.ErrNotFound):
		removed, readErr := e.offeredHostRemoved(ctx, offers)
		if readErr != nil {
			return domain.CordonedCheckAdmission{}, fmt.Errorf("read the hosts offered to check %q: %w", invocationID, readErr)
		}
		if removed {
			return domain.CordonedCheckAdmission{}, checkUnavailable(invocationID, "an offered host was removed", nil)
		}
	}
	return domain.CordonedCheckAdmission{}, err
}

func (e *Engine) offeredHostRemoved(ctx context.Context, offers store.CordonedCheckOffers) (removed bool, err error) {
	err = e.store.Read(ctx, func(tx *store.ReadTx) error {
		hosts, err := tx.ListExecutionHosts(ctx)
		if err != nil {
			return err
		}
		removed = slices.ContainsFunc(offers.Offers, func(offer store.CordonedCheckOffer) bool {
			return !slices.ContainsFunc(hosts, func(host domain.ExecutionHost) bool {
				return host.ID == offer.Admission.ExecutionHostID
			})
		})
		return nil
	})
	return removed, err
}

func checkHoldRecorded(
	ctx context.Context, tx *store.ReadTx, runID domain.RunID, invocation domain.InvocationID,
) (bool, error) {
	hold, present, err := tx.GetRunHold(ctx, runID)
	if err != nil || !present || hold.InvocationID == nil || *hold.InvocationID != invocation {
		return false, err
	}
	return hold.Reason == domain.HoldCordonedLaunchCap || hold.Reason == domain.HoldBackendNotConformant, nil
}

func clearCheckHold(
	ctx context.Context, tx *store.WriteTx, runID domain.RunID, invocation domain.InvocationID,
) error {
	recorded, err := checkHoldRecorded(ctx, &tx.ReadTx, runID, invocation)
	if err != nil || !recorded {
		return err
	}
	for _, reason := range []domain.RunHoldReason{domain.HoldCordonedLaunchCap, domain.HoldBackendNotConformant} {
		if err := tx.ClearRunHoldCause(ctx, runID, reason); err != nil {
			return err
		}
	}
	return nil
}

func ownVerificationInvocation(task productionPublicationTask) bool {
	if task.VerificationID == "" {
		return false
	}
	if task.VerificationID == productionVerificationInvocationIDForProducer(task.RunID, task.ProducingInvocationID) {
		return true
	}
	publication := domain.ProductionPublicationInvocationID(task.RunID)
	if successor := task.Successor; successor != nil {
		if successor.RunID != task.RunID {
			return false
		}
		if task.VerificationID == reentryVerificationInvocationID(*successor) &&
			task.PublicationID == successor.PublicationID() {
			return true
		}
		publication = successor.PublicationID()
	}
	return task.PublicationID == publication && task.VerificationID == handoffVerificationInvocationID(task)
}
