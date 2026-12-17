package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

type AdmissionOffers struct {
	Admissions []domain.ExecutionAdmission
	Closed     map[domain.ExecutionHostID][]domain.ExecutionHostCondition
}

func OfferAdmission(admission domain.ExecutionAdmission) AdmissionOffers {
	return AdmissionOffers{Admissions: []domain.ExecutionAdmission{admission}}
}

var ErrUncordonedUnplaced = errors.New("the launch waits outside the cordoned launch order")

var ErrInvalidAdmissionOffers = errors.New("invalid admission offers")

func sameBackupEncryptionWaiver(a, b *domain.BackupEncryptionWaiver) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func (o AdmissionOffers) validate() error {
	if len(o.Admissions) == 0 {
		return fmt.Errorf("no admission offered: %w", ErrInvalidAdmissionOffers)
	}
	first := o.Admissions[0]
	hosts := make(map[domain.ExecutionHostID]bool, len(o.Admissions)+len(o.Closed))
	for _, admission := range o.Admissions {
		if admission.InvocationID != first.InvocationID || admission.RunID != first.RunID ||
			admission.StageID != first.StageID || admission.AttemptID != first.AttemptID ||
			admission.Backend != first.Backend || admission.OperatingMode != first.OperatingMode ||
			admission.Base != first.Base ||
			!sameBackupEncryptionWaiver(admission.BackupEncryptionWaiver, first.BackupEncryptionWaiver) {
			return fmt.Errorf("offer %q differs from offer %q beyond its host: %w",
				admission.ID, first.ID, ErrInvalidAdmissionOffers)
		}
		if hosts[admission.Host()] {
			return fmt.Errorf("host %q offered twice: %w", admission.Host(), ErrInvalidAdmissionOffers)
		}
		hosts[admission.Host()] = true
	}
	for host, conditions := range o.Closed {
		if host == "" || hosts[host] || len(conditions) == 0 {
			return fmt.Errorf("closed host %q empty, offered, or closed for no condition: %w",
				host, ErrInvalidAdmissionOffers)
		}
		hosts[host] = true
	}
	if len(hosts) > 1 && !domain.RunnerBackendClass(first.Backend).RunsUnderCordon() {
		return fmt.Errorf("class %q offered on %d hosts: %w", first.Backend, len(hosts), ErrInvalidAdmissionOffers)
	}
	if specificationLaunch(first) {
		for host := range hosts {
			if host != domain.DaemonHostID {
				return fmt.Errorf("specification launch %q offered on host %q, not the daemon's: %w",
					first.InvocationID, host, ErrInvalidAdmissionOffers)
			}
		}
	}
	return nil
}

func specificationLaunch(admission domain.ExecutionAdmission) bool {
	return admission.StageID == domain.SpecificationStageID(admission.RunID)
}

func (o AdmissionOffers) offerOn(host domain.ExecutionHostID) (domain.ExecutionAdmission, bool) {
	for _, admission := range o.Admissions {
		if admission.Host() == host {
			return admission, true
		}
	}
	return domain.ExecutionAdmission{}, false
}

type cordonedPlacement struct {
	admission domain.ExecutionAdmission
	capped    bool
	refusal   error
}

func (tx *WriteTx) placeAdmission(ctx context.Context, offers AdmissionOffers) (cordonedPlacement, error) {
	first := offers.Admissions[0]
	class := domain.RunnerBackendClass(first.Backend)
	if !class.RunsUnderCordon() || first.AuthIdentityID == nil {
		return cordonedPlacement{admission: first}, nil
	}
	hosts := make([]domain.ExecutionHostID, 0, len(offers.Admissions))
	for _, offer := range offers.Admissions {
		hosts = append(hosts, offer.Host())
	}
	choice, err := tx.chooseLaunchHost(ctx, hostCandidates{
		invocation: first.InvocationID, run: first.RunID, class: class, admittedAt: first.AdmittedAt,
		hosts: hosts, closed: offers.Closed, daemonHostOnly: specificationLaunch(first),
		proof: func(host domain.ExecutionHostID) error {
			offer, _ := offers.offerOn(host)
			return tx.requireBackendConformant(ctx, offer, backendConformanceMint)
		},
		signIn: func(host domain.ExecutionHostID) error {
			offer, _ := offers.offerOn(host)
			return tx.RequireHostSignIn(ctx, offer)
		},
	})
	if err != nil {
		return cordonedPlacement{}, fmt.Errorf("place cordoned launch %q: %w", first.InvocationID, err)
	}
	if choice.host == "" {
		return cordonedPlacement{admission: first}, nil
	}
	admission, _ := offers.offerOn(choice.host)
	return cordonedPlacement{admission: admission, capped: true, refusal: choice.refusal}, nil
}

type hostCandidates struct {
	invocation domain.InvocationID
	run        domain.RunID
	class      domain.RunnerBackendClass
	admittedAt time.Time
	hosts      []domain.ExecutionHostID
	closed     map[domain.ExecutionHostID][]domain.ExecutionHostCondition
	proof      func(domain.ExecutionHostID) error
	signIn     func(domain.ExecutionHostID) error

	daemonHostOnly bool
}

func (c hostCandidates) hostCheck() bool { return c.run == "" }

type hostChoice struct {
	host        domain.ExecutionHostID
	refusal     error
	secondPlace bool
}

func (tx *WriteTx) chooseLaunchHost(ctx context.Context, launch hostCandidates) (hostChoice, error) {
	running, err := tx.runningCordonedLaunches(ctx)
	if err != nil {
		return hostChoice{}, err
	}
	counts := make(map[domain.ExecutionHostID]int)
	holders := make([]domain.InvocationID, 0, len(running))
	var held domain.ExecutionHostID
	for _, other := range running {
		if other.invocation == launch.invocation {
			held = other.host
			continue
		}
		counts[other.host] += other.places
		holders = append(holders, other.invocation)
	}
	hosts, err := tx.ListExecutionHosts(ctx)
	if err != nil {
		return hostChoice{}, err
	}
	if launch.daemonHostOnly {
		hosts = slices.DeleteFunc(hosts, func(host domain.ExecutionHost) bool { return host.ID != domain.DaemonHostID })
	}
	for _, offered := range launch.hosts {
		if !slices.ContainsFunc(hosts, func(host domain.ExecutionHost) bool { return host.ID == offered }) {
			if err := tx.requireUncordonedHost(ctx, launch.invocation, launch.class, offered); err != nil {
				return hostChoice{}, err
			}
			return hostChoice{}, fmt.Errorf("host %q: %w", offered, ErrNotFound)
		}
	}
	var worktree domain.ExecutionHostID
	if launch.hostCheck() {
		hosts = slices.DeleteFunc(hosts, func(host domain.ExecutionHost) bool {
			return !slices.Contains(launch.hosts, host.ID)
		})
	} else if worktree, err = tx.taskWorktreeHost(ctx, launch.run); err != nil {
		return hostChoice{}, err
	}
	var (
		considered = make([]domain.CordonedLaunchHost, 0, len(hosts))
		open       []domain.ExecutionHostID
		proven     domain.ExecutionHostID
		signedOut  bool
	)
	uncordoned := launch.class.Uncordoned()
	for _, host := range hosts {
		closed := make(map[domain.ExecutionHostCondition]bool)
		for _, observed := range host.Conditions {
			if observed.Condition == domain.ExecutionHostProofNotCurrent && uncordoned {
				continue
			}
			if observed.Condition.ClosesEveryLaunch() {
				closed[observed.Condition] = true
			}
		}
		offered := slices.Contains(launch.hosts, host.ID)
		closedBy, callerClosed := launch.closed[host.ID]
		switch {
		case callerClosed:
			for _, condition := range closedBy {
				closed[condition] = true
			}
		case !offered:
			if len(closed) == 0 {
				closed[domain.ExecutionHostUnreachable] = true
			}
		default:
			err := launch.proof(host.ID)
			switch {
			case err == nil:
				if proven == "" {
					proven = host.ID
				}
			case ConformanceRefusal(err):
				closed[domain.ExecutionHostProofNotCurrent] = true
			default:
				return hostChoice{}, err
			}
			if launch.signIn != nil {
				if err := launch.signIn(host.ID); errors.Is(err, domain.ErrNoAntigravitySignIn) {
					closed[domain.ExecutionHostNoAntigravitySignIn] = true
				} else if err != nil {
					return hostChoice{}, err
				}
			}
		}
		signedOut = signedOut || closed[domain.ExecutionHostNoAntigravitySignIn]
		entry := domain.CordonedLaunchHost{HostID: host.ID, Conditions: []domain.ExecutionHostCondition{}}
		if launch.class.NeedsSimulator() {
			holder, err := tx.simulatorHolder(ctx, host.ID, launch.invocation)
			if err != nil {
				return hostChoice{}, err
			}
			if holder != "" {
				closed[domain.ExecutionHostCordonedCountFull] = true
				entry.CordonedCount = simulatorInUse()
			}
		}
		if launch.class.NeedsDesktopControl() {
			holder, err := tx.desktopControlHolder(ctx, host.ID, launch.invocation)
			if err != nil {
				return hostChoice{}, err
			}
			if holder != "" {
				closed[domain.ExecutionHostCordonedCountFull] = true
				entry.CordonedCount = desktopControlInUse()
			}
		}
		if host.ID == held && offered && len(closed) == 0 {
			return hostChoice{host: host.ID}, nil
		}
		if underMemoryPressure(host) {
			closed[domain.ExecutionHostMemoryPressure] = true
		}
		if count, limit := counts[host.ID], host.CordonedCount(); count >= limit {
			closed[domain.ExecutionHostCordonedCountFull] = true
			entry.CordonedCount = &domain.CordonedLaunchCount{Running: count, Limit: limit}
		}
		for _, condition := range domain.AllExecutionHostConditions {
			if closed[condition] {
				entry.Conditions = append(entry.Conditions, condition)
			}
		}
		considered = append(considered, entry)
		if len(entry.Conditions) == 0 {
			open = append(open, host.ID)
		}
	}
	if proven == "" {
		return hostChoice{}, nil
	}
	self := launchWait{invocation: launch.invocation, resource: LaunchWaitCordonedLaunch, run: launch.run}
	if !launch.hostCheck() {
		if self.taskCreatedAt, err = tx.runTaskCreatedAt(ctx, launch.run); err != nil {
			return hostChoice{}, err
		}
	}
	waiting, err := tx.liveLaunchWaits(ctx, LaunchWaitCordonedLaunch, self, holders, launch.admittedAt)
	if err != nil {
		return hostChoice{}, err
	}
	ahead := len(waiting)
	if !launch.hostCheck() {
		ahead = waitsAhead(waiting, self)
	}
	if ahead > 0 || len(open) == 0 {
		var refusal error = &domain.CordonedLaunchCapError{
			Hold: domain.CordonedLaunchHold{Hosts: considered, Ahead: ahead},
		}
		if uncordoned || signedOut {
			refusal = errors.Join(ErrUncordonedUnplaced, refusal)
		}
		return hostChoice{host: proven, refusal: fmt.Errorf(
			"cordoned launch %q: %d of %d hosts open, %d cordoned launches wait ahead: %w",
			launch.invocation, len(open), len(hosts), ahead, refusal)}, nil
	}
	chosen := open[0]
	for _, host := range open[1:] {
		if counts[host] < counts[chosen] {
			chosen = host
		}
	}
	if slices.Contains(open, worktree) {
		chosen = worktree
	}
	at := slices.IndexFunc(hosts, func(host domain.ExecutionHost) bool { return host.ID == chosen })
	return hostChoice{
		host: chosen, secondPlace: len(waiting) == 0 && counts[chosen]+2 <= hosts[at].CordonedCount(),
	}, nil
}

func underMemoryPressure(host domain.ExecutionHost) bool {
	return slices.ContainsFunc(host.Conditions, func(observed domain.HostObservedCondition) bool {
		return observed.Condition == domain.ExecutionHostMemoryPressure
	})
}

func (tx *WriteTx) RequireReplayPlace(ctx context.Context, admission domain.ExecutionAdmission) error {
	if !domain.RunnerBackendClass(admission.Backend).RunsUnderCordon() || admission.AuthIdentityID == nil {
		return nil
	}
	ended, err := tx.executionTerminal(ctx, admission.InvocationID)
	if err != nil {
		return fmt.Errorf("replay cordoned launch %q: %w", admission.InvocationID, err)
	}
	if ended {
		return nil
	}
	running, err := tx.runningCordonedLaunches(ctx)
	if err != nil {
		return fmt.Errorf("replay cordoned launch %q: %w", admission.InvocationID, err)
	}
	count := 0
	for _, launch := range running {
		if launch.invocation == admission.InvocationID {
			return nil
		}
		if launch.host == admission.Host() {
			count += launch.places
		}
	}
	host, err := tx.ExecutionHost(ctx, admission.Host())
	if err != nil {
		return fmt.Errorf("replay cordoned launch %q: %w", admission.InvocationID, err)
	}
	entry := domain.CordonedLaunchHost{HostID: host.ID, Conditions: []domain.ExecutionHostCondition{}}
	if limit := host.CordonedCount(); count >= limit {
		entry.Conditions = append(entry.Conditions, domain.ExecutionHostCordonedCountFull)
		entry.CordonedCount = &domain.CordonedLaunchCount{Running: count, Limit: limit}
	}
	if underMemoryPressure(host) {
		entry.Conditions = append(entry.Conditions, domain.ExecutionHostMemoryPressure)
	}
	if len(entry.Conditions) == 0 {
		return tx.requireSignInPlace(ctx, admission)
	}
	return fmt.Errorf("replay cordoned launch %q on host %q, closed by %v: %w",
		admission.InvocationID, host.ID, entry.Conditions,
		errors.Join(ErrUncordonedUnplaced, &domain.CordonedLaunchCapError{Hold: domain.CordonedLaunchHold{
			Hosts: []domain.CordonedLaunchHost{entry},
		}}))
}

func (tx *ReadTx) RequireHostSignIn(ctx context.Context, admission domain.ExecutionAdmission) error {
	perHost, err := tx.admittedPerHost(ctx, admission)
	if err != nil || !perHost {
		return err
	}
	binding := admission.AgentBinding
	return tx.RequireAntigravitySignIn(ctx, binding.EnrollmentID, admission.Host(), binding.EnrollmentGeneration)
}

func (tx *ReadTx) admittedPerHost(ctx context.Context, admission domain.ExecutionAdmission) (bool, error) {
	if admission.AgentBinding == nil {
		return false, nil
	}
	enrollment, err := tx.GetClientEnrollment(ctx, admission.AgentBinding.EnrollmentID)
	if err != nil {
		return false, err
	}
	return enrollment.AuthMethod.SignsInPerHost(), nil
}

func (tx *ReadTx) requireSignInPlace(ctx context.Context, admission domain.ExecutionAdmission) error {
	err := tx.RequireHostSignIn(ctx, admission)
	if !errors.Is(err, domain.ErrNoAntigravitySignIn) {
		return err
	}
	return fmt.Errorf("launch %q: %w", admission.InvocationID,
		errors.Join(ErrUncordonedUnplaced, &domain.CordonedLaunchCapError{Hold: domain.CordonedLaunchHold{
			Hosts: []domain.CordonedLaunchHost{{
				HostID:     admission.Host(),
				Conditions: []domain.ExecutionHostCondition{domain.ExecutionHostNoAntigravitySignIn},
			}},
		}}, err))
}

func (tx *WriteTx) requireCordonedPlace(ctx context.Context, placement cordonedPlacement) error {
	if !placement.capped {
		return nil
	}
	if placement.refusal != nil {
		return placement.refusal
	}
	if _, err := tx.tx.ExecContext(ctx, deleteLaunchWaitSQL, placement.admission.InvocationID); err != nil {
		return fmt.Errorf("end cordoned launch %q wait: %w", placement.admission.InvocationID, err)
	}
	return nil
}

func ConformanceRefusal(err error) bool {
	return errors.Is(err, ErrBackendNotConformant) ||
		errors.Is(err, domain.ErrConformanceConfigurationUnbound) ||
		errors.Is(err, domain.ErrAdmissionConfigurationMismatch) ||
		errors.Is(err, domain.ErrAdmissionExceedsConformance)
}

func (tx *ReadTx) taskWorktreeHost(ctx context.Context, runID domain.RunID) (domain.ExecutionHostID, error) {
	run, err := tx.GetRun(ctx, runID)
	if err != nil {
		return "", err
	}
	if run.TaskID == "" {
		return "", nil
	}
	admissions, err := tx.ListTaskExecutionAdmissionRecords(ctx, run.TaskID)
	if err != nil {
		return "", err
	}
	var latest *domain.ExecutionAdmission
	for _, admission := range admissions {
		if !domain.RunnerBackendClass(admission.Backend).RunsUnderCordon() || specificationLaunch(admission) {
			continue
		}
		if latest == nil || !admission.AdmittedAt.Before(latest.AdmittedAt) {
			latest = &admission
		}
	}
	if latest == nil {
		return "", nil
	}
	return latest.Host(), nil
}

type runningCordonedLaunch struct {
	invocation domain.InvocationID
	host       domain.ExecutionHostID
	places     int
}

func (tx *ReadTx) runningCordonedLaunches(ctx context.Context) ([]runningCordonedLaunch, error) {
	checks, err := tx.openCordonedChecks(ctx)
	if err != nil {
		return nil, err
	}
	running := make([]runningCordonedLaunch, 0, len(checks))
	for _, check := range checks {
		running = append(running, runningCordonedLaunch{
			invocation: check.InvocationID, host: check.ExecutionHostID, places: check.Places,
		})
	}
	writers, err := tx.runningCordonedWriters(ctx)
	if err != nil {
		return nil, err
	}
	reviews, err := tx.runningCordonedReviews(ctx)
	if err != nil {
		return nil, err
	}
	return append(append(running, writers...), reviews...), nil
}

func (tx *ReadTx) runningCordonedWriters(ctx context.Context) ([]runningCordonedLaunch, error) {
	candidates, err := queryIDs[domain.InvocationID](ctx, tx, listSlotCandidateExecutionsSQL, "")
	if err != nil {
		return nil, fmt.Errorf("list slot-holding executions: %w", err)
	}
	var running []runningCordonedLaunch
	for _, id := range candidates {
		terminal, err := tx.executionTerminal(ctx, id)
		if err != nil {
			return nil, err
		}
		if terminal {
			continue
		}
		admission, err := tx.GetExecutionAdmissionRecord(ctx, id)
		if err != nil {
			return nil, err
		}
		if domain.RunnerBackendClass(admission.Backend).RunsUnderCordon() {
			running = append(running, runningCordonedLaunch{invocation: id, host: admission.Host(), places: 1})
		}
	}
	return running, nil
}
