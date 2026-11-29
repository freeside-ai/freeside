package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

// AdmissionOffers is what a caller hands the admitting write for one new
// admission (#2166): the admission it built for each host it can run on, and
// the hosts it found closed to the launch with the conditions that close
// each: a cordon that declares less than the class's floor reads as
// proof_not_current, and an uncordoned launch names what placeUncordoned
// found.
// The store chooses one admission, so the choice reads the counts, waits, and
// proofs of the transaction that records it. Every admission names the same
// invocation, run, stage, attempt, class, mode, and base, so they differ only
// in what the host decides: the host, its configuration digest, its declared
// capabilities, and the id those derive. Only a launch under the cordon has
// more than one host to offer; every other class runs on the daemon's host
// and offers one admission. A host neither offered nor closed has no cordon
// here.
type AdmissionOffers struct {
	Admissions []domain.ExecutionAdmission
	Closed     map[domain.ExecutionHostID][]domain.ExecutionHostCondition
}

// OfferAdmission is the offers of an admission that can run on one host only.
func OfferAdmission(admission domain.ExecutionAdmission) AdmissionOffers {
	return AdmissionOffers{Admissions: []domain.ExecutionAdmission{admission}}
}

// ErrUncordonedUnplaced joins placement's refusal of an uncordoned launch. It
// waits on hosts a cordoned launch doesn't need, and a wait records no hosts,
// so it takes no place in the cordoned launch order: a full host of its own
// would otherwise hold back a cordoned launch another host has room for. It
// joins a refused RequireReplayPlace for the same reason, whichever class the
// launch is, because a replay waits on its recorded host alone.
var ErrUncordonedUnplaced = errors.New("the launch waits outside the cordoned launch order")

// ErrInvalidAdmissionOffers refuses offers that are empty, name a host twice,
// close a host for no condition, differ in more than their host, or offer a
// class that doesn't run under the cordon on more than one host.
var ErrInvalidAdmissionOffers = errors.New("invalid admission offers")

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
			admission.Base != first.Base {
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
	return nil
}

// offerOn is the admission offered on host, if any.
func (o AdmissionOffers) offerOn(host domain.ExecutionHostID) (domain.ExecutionAdmission, bool) {
	for _, admission := range o.Admissions {
		if admission.Host() == host {
			return admission, true
		}
	}
	return domain.ExecutionAdmission{}, false
}

// cordonedPlacement is placeAdmission's choice: admission is the offer every
// gate then runs on and the write records. capped says the cordoned count
// applies to it; refusal, when set, is the count's refusal, which
// requireNewAdmissionGates returns where the cap gate always ran, after the
// usage pool, so a launch waiting on its pool slot never joins the cordoned
// order.
type cordonedPlacement struct {
	admission domain.ExecutionAdmission
	capped    bool
	refusal   error
}

// placeAdmission chooses the host a new admission runs on (plan §5.7
// Placement; issue #2166). An admission on another class, or one that names
// no identity, takes no pool slot and starts no writer, so it isn't counted
// and keeps its one offer.
//
// A launch under the cordon, cordoned or uncordoned, goes to an eligible
// host with room. A host is eligible when it was offered, its offer passes
// the host's current proof (the mint conformance gate the admission then
// passes again), it is in no condition that closes every launch, and it is
// not under memory pressure. For an uncordoned launch the recorded
// proof_not_current closes no host: it is the cordoned class's proof, and the
// offer's own proof decides. A host the caller closed reads as the conditions
// it named, one with no offer as unreachable, and an offer its proof doesn't
// cover as proof_not_current.
// An uncordoned launch takes a place in its host's count like a cordoned
// one, because it is a cordoned launch with some denials lifted. A host's
// room is its CordonedCount against the launches under the cordon running
// there: a launch holds its place from admission until its
// export or outcome is recorded, which the cordon records only once the run's
// end is proven on its host, so a place stays held while its host is
// unreachable. A host whose Simulator another run holds is also full, at one
// of one, to a launch that needs the Simulator (simulatorHolder), and one
// whose desktop another run holds to a launch that needs desktop control
// (desktopControlHolder). Among
// eligible hosts with room it prefers the host of the
// task's latest launch under the cordon, which holds its worktree and warm caches,
// then the one running fewest cordoned launches, then the lowest id. The
// daemon's host gets no preference.
//
// The choice waits under the cordoned_launch_cap hold
// (*domain.CordonedLaunchCapError) when no eligible host has room, or when an
// older task's cordoned launch waits. Every cordoned launch can use the same
// hosts, so any older live wait holds a newer launch back; an uncordoned
// launch waits behind them but never joins their order
// (ErrUncordonedUnplaced). The refusal's fact names every
// host, in id order, with what closes it and, when full, its count. When no
// offer passes its host's proof at all, the admission is the first offer and
// carries no refusal, so the conformance gate refuses it as not proven, as it
// did before placement.
//
// A launch that already holds a place, such as a supersession of one whose
// dispatch stands, keeps its recorded host while that host is offered,
// proven, and in no condition that closes every launch, under a count
// lowered since or under memory pressure, as a held memory reservation does.
// Otherwise it is placed
// again like a new launch, with its own place left out of the counts, so a
// readmission whose host's configuration moved or closed goes to another
// host.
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
		hosts: hosts, closed: offers.Closed,
		proof: func(host domain.ExecutionHostID) error {
			offer, _ := offers.offerOn(host)
			return tx.requireBackendConformant(ctx, offer, backendConformanceMint)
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

// hostCandidates is one launch under the cordon and the hosts it can run on,
// which chooseLaunchHost chooses among: a writer's offers, or the offers of a
// verification's checks.
type hostCandidates struct {
	invocation domain.InvocationID
	run        domain.RunID
	class      domain.RunnerBackendClass
	admittedAt time.Time
	// hosts are the offered ones and closed those the caller found closed.
	hosts  []domain.ExecutionHostID
	closed map[domain.ExecutionHostID][]domain.ExecutionHostCondition
	// proof is the mint conformance gate on an offered host's admission.
	proof func(domain.ExecutionHostID) error
}

// hostChoice is chooseLaunchHost's choice. host is empty when no offered host
// passes its proof, and when refusal is set it is one that does.
type hostChoice struct {
	host    domain.ExecutionHostID
	refusal error
}

// chooseLaunchHost is the host choice placeAdmission documents, for a writer
// and for a verification's checks alike.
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
		counts[other.host]++
		holders = append(holders, other.invocation)
	}
	hosts, err := tx.ListExecutionHosts(ctx)
	if err != nil {
		return hostChoice{}, err
	}
	for _, offered := range launch.hosts {
		if !slices.ContainsFunc(hosts, func(host domain.ExecutionHost) bool { return host.ID == offered }) {
			// The run-account gate names an uncordoned launch's missing host.
			if err := tx.requireUncordonedHost(ctx, launch.invocation, launch.class, offered); err != nil {
				return hostChoice{}, err
			}
			return hostChoice{}, fmt.Errorf("host %q: %w", offered, ErrNotFound)
		}
	}
	worktree, err := tx.taskWorktreeHost(ctx, launch.run)
	if err != nil {
		return hostChoice{}, err
	}
	var (
		considered = make([]domain.CordonedLaunchHost, 0, len(hosts))
		open       []domain.ExecutionHostID
		proven     domain.ExecutionHostID
	)
	uncordoned := launch.class.Uncordoned()
	for _, host := range hosts {
		closed := make(map[domain.ExecutionHostCondition]bool)
		for _, observed := range host.Conditions {
			// The recorded proof_not_current is the cordoned class's. An
			// uncordoned launch's own proof is checked on its offer below.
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
		}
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
	createdAt, err := tx.runTaskCreatedAt(ctx, launch.run)
	if err != nil {
		return hostChoice{}, err
	}
	self := launchWait{
		invocation: launch.invocation, resource: LaunchWaitCordonedLaunch,
		run: launch.run, taskCreatedAt: createdAt,
	}
	ahead, err := tx.launchesAhead(ctx, LaunchWaitCordonedLaunch, self, holders, launch.admittedAt)
	if err != nil {
		return hostChoice{}, err
	}
	if ahead > 0 || len(open) == 0 {
		var refusal error = &domain.CordonedLaunchCapError{
			Hold: domain.CordonedLaunchHold{Hosts: considered, Ahead: ahead},
		}
		if uncordoned {
			refusal = errors.Join(ErrUncordonedUnplaced, refusal)
		}
		return hostChoice{host: proven, refusal: fmt.Errorf(
			"cordoned launch %q: %d of %d hosts open, %d older cordoned launches wait ahead: %w",
			launch.invocation, len(open), len(hosts), ahead, refusal)}, nil
	}
	// open is in id order, so the first host with the fewest wins a tie.
	chosen := open[0]
	for _, host := range open[1:] {
		if counts[host] < counts[chosen] {
			chosen = host
		}
	}
	if slices.Contains(open, worktree) {
		chosen = worktree
	}
	return hostChoice{host: chosen}, nil
}

// underMemoryPressure reports whether host's record says its memory pressure
// isn't normal (plan §5.4 Machine Capacity; #3423). Like the cordoned count it
// closes the host only to a launch that needs a new place there, so placement
// asks it beside the count, after keeping a held place.
func underMemoryPressure(host domain.ExecutionHost) bool {
	return slices.ContainsFunc(host.Conditions, func(observed domain.HostObservedCondition) bool {
		return observed.Condition == domain.ExecutionHostMemoryPressure
	})
}

// RequireReplayPlace is the cordoned count's and the pressure hold's gate on a
// recorded admission about to be started again (#3423). A refused start gives
// its place back (InternalTx.ReleaseOutboxDispatch), so starting that admission
// again takes a new place on its recorded host with no placement to pass over a
// pressured or full one. It asks the count too because the hold delays the
// launch: another may take the place it gave back before the pressure clears.
//
// An admission under the cordon passes when it holds its place now, when it
// has ended and needs none, or when its recorded host's memory pressure is
// normal and its count has room. The refusal is
// *domain.CordonedLaunchCapError naming that host, joined with
// ErrUncordonedUnplaced. It does nothing for a launch that takes no place.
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
			count++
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
		return nil
	}
	return fmt.Errorf("replay cordoned launch %q on host %q, closed by %v: %w",
		admission.InvocationID, host.ID, entry.Conditions,
		errors.Join(ErrUncordonedUnplaced, &domain.CordonedLaunchCapError{Hold: domain.CordonedLaunchHold{
			Hosts: []domain.CordonedLaunchHost{entry},
		}}))
}

// requireCordonedPlace is the cordoned count's gate on a placed admission: it
// returns the placement's refusal, or ends the launch's cordoned_launch wait
// on a pass. An admission the count doesn't apply to passes.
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

// ConformanceRefusal reports whether err is the conformance gate refusing an
// admission's proof, rather than failing to read it.
func ConformanceRefusal(err error) bool {
	return errors.Is(err, ErrBackendNotConformant) ||
		errors.Is(err, domain.ErrConformanceConfigurationUnbound) ||
		errors.Is(err, domain.ErrAdmissionConfigurationMismatch) ||
		errors.Is(err, domain.ErrAdmissionExceedsConformance)
}

// taskWorktreeHost is the host of the latest admission under the cordon,
// cordoned or uncordoned, of the task whose run runID is, which holds the
// task's worktree, or "" when the task has none. The stored body decides the
// class, the host, and the order.
func (tx *ReadTx) taskWorktreeHost(ctx context.Context, runID domain.RunID) (domain.ExecutionHostID, error) {
	run, err := tx.GetRun(ctx, runID)
	if err != nil {
		return "", err
	}
	if run.TaskID == "" {
		return "", nil
	}
	ids, err := queryIDs[domain.InvocationID](ctx, tx, listTaskExecutionAdmissionsSQL, string(run.TaskID))
	if err != nil {
		return "", fmt.Errorf("list task %q admissions: %w", run.TaskID, err)
	}
	var latest *domain.ExecutionAdmission
	for _, id := range ids {
		admission, err := tx.GetExecutionAdmissionRecord(ctx, id)
		if err != nil {
			return "", err
		}
		if !domain.RunnerBackendClass(admission.Backend).RunsUnderCordon() {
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

const listTaskExecutionAdmissionsSQL = `
SELECT invocation_id FROM execution_admissions
WHERE run_id IN (SELECT id FROM runs WHERE task_id = ?)
ORDER BY rowid`

// runningCordonedLaunch is one cordoned launch that holds its host's place.
type runningCordonedLaunch struct {
	invocation domain.InvocationID
	host       domain.ExecutionHostID
}

// runningCordonedLaunches returns every cordoned execution admission that
// holds a pool slot and has no recorded export or outcome, with the host it
// runs on, and every cordoned check admission that holds its place
// (AdmitCheckOffers), so writers and a verification's checks share each
// host's count. The stored body is the authority for the class and the host,
// as it is for the slot's identity.
func (tx *ReadTx) runningCordonedLaunches(ctx context.Context) ([]runningCordonedLaunch, error) {
	checks, err := tx.openCordonedChecks(ctx)
	if err != nil {
		return nil, err
	}
	running := make([]runningCordonedLaunch, 0, len(checks))
	for _, check := range checks {
		running = append(running, runningCordonedLaunch{invocation: check.InvocationID, host: check.ExecutionHostID})
	}
	writers, err := tx.runningCordonedWriters(ctx)
	if err != nil {
		return nil, err
	}
	return append(running, writers...), nil
}

// runningCordonedWriters is runningCordonedLaunches' writers.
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
		// An uncordoned run is a cordoned launch with some denials lifted,
		// so it takes a place in its host's count.
		if domain.RunnerBackendClass(admission.Backend).RunsUnderCordon() {
			running = append(running, runningCordonedLaunch{invocation: id, host: admission.Host()})
		}
	}
	return running, nil
}
