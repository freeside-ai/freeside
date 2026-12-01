package daemoncompose

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/cordon"
	"github.com/freeside-ai/freeside/daemon/internal/cordonhost"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

// namedHostProbeTimeout bounds a named host's pre-job probe. A probe it
// cuts short refuses the job and has the class proved again.
const namedHostProbeTimeout = time.Minute

// cordonSuite is what cordonProofs runs on a host: the full suite and the
// pre-job probe. A suite in this process and a host launcher's client both
// offer it.
type cordonSuite interface {
	Full(context.Context) error
	ProbeBeforeJob(context.Context) error
}

var (
	_ cordonSuite = (*cordon.Suite)(nil)
	_ cordonSuite = cordonhost.ClassSuite{}
)

// cordonProofs runs the suite of each class on each execution host it holds
// and keeps each host's proof condition (plan §5.7, Conformance per host).
// It runs a class's full suite on a host when the host joins, on the doctor
// schedule, after a named host's hello names another configuration digest
// for the class or another launcher process, and before a job on the daemon's
// host when that digest has changed since its last pass; the
// pre-job probe runs on the job's own host, for its class. Each record a host's suite writes is
// bound to that host by the recorder Recorder hands out and names its
// suite's class, so a pass on one host admits nothing on another, and a
// pass of one class nothing of another.
//
// It sets domain.ExecutionHostProofNotCurrent on a host exactly when the
// host's newest cordoned record isn't a pass, after each full pass and each
// failed probe ends; a recheck under way doesn't set it. Only cordoned
// records count: an uncordoned class's proof decides only its own
// admission. A host it holds no cordoned suite for keeps whatever
// conditions it has.
//
// A pass of a class that needs desktop control captures and types at its
// host's console, and so does the cordoned class's where the launcher holds an
// approval. Add, Join, and RunScheduled skip both
// while a desktop-control run may be running there, as one may on any host declared lost, and record
// nothing for the skip; a skipped class is proved at the next Join or
// scheduled pass after the run, or once the host isn't lost. Passes that use
// the desktop never overlap on a host (hostDesktop).
//
// Tier A: it binds each record to the host whose suite wrote it, and
// decides when a host's proof of a class is run again.
type cordonProofs struct {
	store  *store.Store
	now    func() time.Time
	logger *slog.Logger
	// changed is told of each change to a host's proof condition.
	changed func()

	mu       sync.Mutex
	proofs   map[hostClass]*hostProof
	desktops map[domain.ExecutionHostID]*hostDesktop
}

// hostClass is one class on one execution host.
type hostClass struct {
	host  domain.ExecutionHostID
	class domain.RunnerBackendClass
}

// hostProof is one class's suite on one host and what the runner knows of
// its passes.
type hostProof struct {
	suite cordonSuite
	// digest reads the class's current configuration digest on the host.
	digest func() domain.Digest

	// pass serializes the class's full passes, so two never overlap on a
	// host, and guards the fields below it but settle.
	pass sync.Mutex
	// provedUnder is the configuration digest the class's last completed
	// full pass ran under, whatever its outcome; empty until one completes,
	// after one that didn't, after a probe that shows the launcher may have
	// lost what the pass declared (preJobNamedHost), and after a check that
	// failed for want of desktop control (desktopWithheld).
	provedUnder domain.Digest
	// passed is whether the last pass passed and no probe since has failed
	// a check of it.
	passed bool
	// provedOn is the launcher process Join last completed a pass on.
	provedOn string

	// settle serializes the host's condition updates apart from its
	// passes, so a probe's failure is settled without waiting out a pass,
	// and each update reads the newest record after the one before it.
	settle sync.Mutex
}

func newCordonProofs(st *store.Store, logger *slog.Logger) *cordonProofs {
	return &cordonProofs{
		store: st, now: func() time.Time { return time.Now().UTC() }, logger: logger, changed: func() {},
		proofs: map[hostClass]*hostProof{}, desktops: map[domain.ExecutionHostID]*hostDesktop{},
	}
}

// Desktop is host's desktop, the same one on every call.
func (p *cordonProofs) Desktop(host domain.ExecutionHostID) *hostDesktop {
	p.mu.Lock()
	defer p.mu.Unlock()
	d, ok := p.desktops[host]
	if !ok {
		d = newHostDesktop(p.store, host)
		p.desktops[host] = d
	}
	return d
}

// ForgetDesktop has the next Join prove host's desktop classes again, for a
// host that can grant desktop control again after it couldn't, and its
// cordoned class if that didn't pass, as it can't on a host whose launcher
// holds approvals while the console is another's. It waits out
// a pass of theirs, which may have run while the host couldn't.
func (p *cordonProofs) ForgetDesktop(host domain.ExecutionHostID) {
	p.mu.Lock()
	var classes []domain.RunnerBackendClass
	var proofs []*hostProof
	for at, h := range p.proofs {
		if at.host == host && (at.class.NeedsDesktopControl() || at.class == domain.BackendCordonedHostProcess) {
			classes, proofs = append(classes, at.class), append(proofs, h)
		}
	}
	p.mu.Unlock()
	for i, h := range proofs {
		h.pass.Lock()
		if classes[i].NeedsDesktopControl() || !h.passed {
			h.provedUnder = ""
		}
		h.pass.Unlock()
	}
}

// Recorder is the recorder a suite on host writes its records through.
func (p *cordonProofs) Recorder(host domain.ExecutionHostID) StoreConformanceRecorder {
	return StoreConformanceRecorder{Store: p.store, Host: host}
}

// Add holds suite as class's on host, whose current configuration digest
// for the class digest reads, and runs its full pass. The suite must record
// class through Recorder(host). A failed pass leaves the class undeclared
// on the host and is logged; Add returns only a record the store didn't
// take, a condition it couldn't write, or ctx's end.
func (p *cordonProofs) Add(
	ctx context.Context, host domain.ExecutionHostID, class domain.RunnerBackendClass,
	suite cordonSuite, digest func() domain.Digest,
) error {
	at := hostClass{host, class}
	h := &hostProof{suite: suite, digest: digest}
	p.mu.Lock()
	if _, held := p.proofs[at]; held {
		p.mu.Unlock()
		return fmt.Errorf("cordon proofs: host %q already has a %s suite", host, class)
	}
	p.proofs[at] = h
	p.mu.Unlock()
	return p.full(ctx, at, h)
}

// Join holds suite as class's on host as Add does, unless it already holds
// one, and runs the class's full pass unless the last one completed under
// its configuration digest there and on launcher, the host's launcher
// process: a launcher declares nothing it didn't prove since it started. It
// returns what Add would, or that the pass didn't complete; a pass it skipped
// returns nil, and the next Join tries again.
func (p *cordonProofs) Join(
	ctx context.Context, host domain.ExecutionHostID, class domain.RunnerBackendClass,
	suite cordonSuite, digest func() domain.Digest, launcher string,
) error {
	at := hostClass{host, class}
	p.mu.Lock()
	h, held := p.proofs[at]
	if !held {
		h = &hostProof{suite: suite, digest: digest}
		p.proofs[at] = h
	}
	p.mu.Unlock()
	h.pass.Lock()
	defer h.pass.Unlock()
	if h.provedUnder == h.digest() && h.provedOn == launcher {
		return nil
	}
	if ran, err := p.passIfFree(ctx, at, h); !ran || err != nil {
		return err
	}
	if h.provedUnder == "" {
		return cordonhost.ErrNoAnswer
	}
	h.provedOn = launcher
	return nil
}

// RunScheduled runs the full pass of every class on every host it holds, as
// the scheduled doctor pass does: one at a time, hosts in id order, and
// each host's cordoned class first, since the host's proof condition reads
// that one. One failed pass doesn't stop the others; it returns, joined,
// what Add would.
func (p *cordonProofs) RunScheduled(ctx context.Context) error {
	p.mu.Lock()
	held := slices.SortedFunc(maps.Keys(p.proofs), func(a, b hostClass) int {
		return cmp.Or(cmp.Compare(a.host, b.host), cordonedFirst(a.class, b.class), cmp.Compare(a.class, b.class))
	})
	proofs := make([]*hostProof, len(held))
	for i, at := range held {
		proofs[i] = p.proofs[at]
	}
	p.mu.Unlock()
	var errs []error
	for i, at := range held {
		if ctx.Err() != nil {
			return errors.Join(append(errs, ctx.Err())...)
		}
		errs = append(errs, p.full(ctx, at, proofs[i]))
	}
	return errors.Join(errs...)
}

// cordonedFirst orders the cordoned class before any other.
func cordonedFirst(a, b domain.RunnerBackendClass) int {
	rank := func(class domain.RunnerBackendClass) int {
		if class == domain.BackendCordonedHostProcess {
			return 0
		}
		return 1
	}
	return cmp.Compare(rank(a), rank(b))
}

// PreJob proves class on host before a job of it runs there. On the daemon's
// host it reruns the class's full pass when its configuration digest there
// differs from the one its last pass ran under, then runs its pre-job probe.
// A failed probe refuses the job and settles the host's proof condition.
//
// The stage driver calls it holding the lock every other start, inspection,
// and cancellation takes. A named host may be busy or not answer, so a job
// there, cordoned or uncordoned, waits for no pass and at most
// namedHostProbeTimeout for its probe: it is refused while a pass runs, and
// until Join or the doctor schedule has proved a changed configuration. A
// desktop class's
// job is refused while a pass that uses its host's desktop runs.
func (p *cordonProofs) PreJob(ctx context.Context, host domain.ExecutionHostID, class domain.RunnerBackendClass) error {
	at := hostClass{host, class}
	h, err := p.proof(at)
	if err != nil {
		return err
	}
	if host != domain.DaemonHostID {
		if class.NeedsDesktopControl() && !p.Desktop(host).free() {
			return errDesktopPass(at)
		}
		return p.preJobNamedHost(ctx, at, h)
	}
	// The digest is compared and the pass run under one hold of the pass
	// lock, so jobs that see the same change rerun it once.
	h.pass.Lock()
	if h.provedUnder != h.digest() {
		err = p.passLocked(ctx, at, h)
	}
	h.pass.Unlock()
	if err != nil {
		return err
	}
	probeErr := h.suite.ProbeBeforeJob(ctx)
	if probeErr == nil {
		return nil
	}
	return errors.Join(probeErr, p.settle(ctx, at, h, false))
}

// desktopWithheld reports whether err failed a check because the host couldn't
// grant desktop control at that moment. That may
// last less than the time between two hellos, so no hello need ever tell that
// control is back: the class is proved again at the next hello that has it.
//
// The cordoned class is joined at every hello, with control or without, since
// a pass it can't make there must leave a failed record, not the one before
// it. So it counts here only while the host was last heard to have control; a
// host heard to be without it is proved again when it has it (ForgetDesktop).
func (p *cordonProofs) desktopWithheld(at hostClass, err error) bool {
	var failed *cordon.ConformanceFailure
	if !errors.As(err, &failed) {
		return false
	}
	if at.class == domain.BackendCordonedHostProcess {
		return failed.Check == cordon.CheckDesktop && p.Desktop(at.host).controllable()
	}
	return at.class.NeedsDesktopControl() && failed.Check == cordon.CheckApprovals
}

func errDesktopPass(at hostClass) error {
	return fmt.Errorf("cordon proofs: a full pass is using host %q's desktop, which a job of %s needs", at.host, at.class)
}

// preJobNamedHost is PreJob on a named host. A failed probe settles the
// host's proof condition when the class is the one that has one (settle).
//
// A probe, or a launch's, that fails a check once its connection has dropped
// withdraws the launcher's declaration, and the record of that can't reach
// the store, which still reads the class as proved. So an unanswered probe,
// or one refused for want of a declaration the last pass made, marks the
// class for the next Join. Until that has run, a host that doesn't answer is
// asked nothing more here.
func (p *cordonProofs) preJobNamedHost(ctx context.Context, at hostClass, h *hostProof) error {
	if !h.pass.TryLock() {
		return fmt.Errorf("cordon proofs: a full pass of %s is running on host %q", at.class, at.host)
	}
	current := h.provedUnder == h.digest()
	h.pass.Unlock()
	if !current {
		return fmt.Errorf("cordon proofs: host %q's %s configuration changed since its last full pass", at.host, at.class)
	}
	ctx, cancel := context.WithTimeout(ctx, namedHostProbeTimeout)
	defer cancel()
	err := h.suite.ProbeBeforeJob(ctx)
	if err == nil {
		return nil
	}
	var failed *cordon.ConformanceFailure
	undeclared := errors.As(err, &failed) && failed.Check == cordon.CheckDeclaration
	// A pass that began meanwhile settles both for itself.
	if h.pass.TryLock() {
		defer h.pass.Unlock()
		switch {
		case errors.Is(err, cordonhost.ErrNoAnswer), undeclared && h.passed, p.desktopWithheld(at, err):
			h.provedUnder = ""
		case failed != nil:
			h.passed = false
		}
	}
	return errors.Join(err, p.settle(ctx, at, h, false))
}

// Settle brings host's proof condition in line with its newest cordoned
// record, for a caller that saw a check of class fail outside the runner,
// such as the probe a launch that requires proof runs again, with failed the
// failure it saw. Only the cordoned class has a condition to settle. A
// desktop class whose probe failed for want of desktop control is proved
// again, since the probe withdrew its proof.
func (p *cordonProofs) Settle(
	ctx context.Context, host domain.ExecutionHostID, class domain.RunnerBackendClass, failed error,
) error {
	at := hostClass{host, class}
	h, err := p.proof(at)
	if err != nil {
		return err
	}
	if p.desktopWithheld(at, failed) {
		h.pass.Lock()
		h.provedUnder = ""
		h.pass.Unlock()
	}
	return p.settle(ctx, at, h, false)
}

func (p *cordonProofs) proof(at hostClass) (*hostProof, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	h, ok := p.proofs[at]
	if !ok {
		return nil, fmt.Errorf("cordon proofs: no %s suite for host %q", at.class, at.host)
	}
	return h, nil
}

// full runs a class's full pass on its host and settles the host's proof
// condition. A failed pass is logged and returns nil; it returns a record
// the store didn't take, a condition it couldn't write, or ctx's end.
func (p *cordonProofs) full(ctx context.Context, at hostClass, h *hostProof) error {
	h.pass.Lock()
	defer h.pass.Unlock()
	_, err := p.passIfFree(ctx, at, h)
	return err
}

// passIfFree runs passLocked, unless the pass uses a desktop that a run
// may be using, and reports whether it did. It asks once it holds the
// desktop, which a launch takes before it begins, so no run starts between.
func (p *cordonProofs) passIfFree(ctx context.Context, at hostClass, h *hostProof) (ran bool, err error) {
	if desktop := p.Desktop(at.host); mayBeUsedByPass(at.class) {
		if err := desktop.take(ctx); err != nil {
			return false, err
		}
		defer desktop.release()
		if used, err := desktop.inUse(ctx); used || err != nil {
			return false, err
		}
	}
	return true, p.passLocked(ctx, at, h)
}

// passLocked is full's body, run with h.pass held.
//
// A job's waits for the pass before it, which the same shutdown may have cut
// short, and a second one's marker would refuse the runs the configuration
// started. So it isn't begun once ctx has ended.
func (p *cordonProofs) passLocked(ctx context.Context, at hostClass, h *hostProof) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	digest := h.digest()
	h.provedUnder = ""
	err := h.suite.Full(ctx)
	settleErr := p.settle(ctx, at, h, true)
	switch {
	case err == nil:
	case errors.Is(err, cordonhost.ErrNoAnswer) && ctx.Err() == nil:
		p.log(slog.LevelWarn, "the host-process class's pass was cut short; it runs again once the host answers",
			"host", at.host, "class", at.class, "reason", err.Error())
		return settleErr
	case errors.Is(err, cordon.ErrConformanceRecord):
		return errors.Join(err, settleErr)
	case ctx.Err() != nil:
		return ctx.Err()
	}
	// The pass completed under digest, whatever its outcome, so a job
	// reruns it only when the configuration changes again. One refused for a
	// replaced binary counts: it's refused the same way until its program
	// restarts, which changes the digest or the launcher process.
	h.provedUnder, h.passed = digest, err == nil
	if p.desktopWithheld(at, err) {
		h.provedUnder = ""
	}
	if settleErr != nil {
		return settleErr
	}
	if errors.Is(err, cordon.ErrBinaryReplaced) {
		p.log(slog.LevelWarn, "the host-process class's pass didn't run, or didn't finish: the host's binary was "+
			"replaced; it runs again once the program restarts", "host", at.host, "class", at.class, "reason", err.Error())
		return nil
	}
	if err == nil {
		// The digest is what `freesided doctor -cordon-configuration-digest`
		// takes for the cordoned class, so the log is where an operator
		// finds it.
		p.log(slog.LevelInfo, "the host-process class is proven",
			"host", at.host, "class", at.class, "configuration_digest", digest)
		return nil
	}
	p.log(slog.LevelWarn, "the host-process class declares nothing on this host; unattended admission refuses it "+
		"until a pass succeeds", "host", at.host, "class", at.class, "configuration_digest", digest, "reason", err.Error())
	return nil
}

// settle sets the host's proof condition when its newest cordoned record
// isn't a pass and clears it when it is, after a check of the cordoned
// class; any other class's leaves the condition alone. It reads first and writes only when the
// condition changes, because every Write moves the server revision.
//
// Outside a pass (endOfPass false), a superseded newest record means a
// recheck is under way, and the pass settles the host when it ends, so
// settle leaves the condition as it is; a probe refused because a pass
// began records nothing, which leaves the marker newest. Every pass
// settles at its end, a canceled one included, since it runs without ctx's
// cancel, as the suite records its own steps. A canceled pass's marker
// stays newest, since it records no failure, and sets the condition until
// the next pass. A pass refused before it began, for a replaced binary,
// writes no marker, so settle reads the record before it.
func (p *cordonProofs) settle(ctx context.Context, at hostClass, h *hostProof, endOfPass bool) error {
	if at.class != domain.BackendCordonedHostProcess {
		return nil
	}
	host := at.host
	ctx = context.WithoutCancel(ctx)
	h.settle.Lock()
	defer h.settle.Unlock()
	var (
		newest      domain.ConformanceOutcome
		found, held bool
	)
	if err := p.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		newest, found, held, err = proofCondition(ctx, tx, host)
		return err
	}); err != nil {
		return fmt.Errorf("read host %q's proof: %w", host, err)
	}
	if !endOfPass && found && newest == domain.ConformanceSuperseded {
		return nil
	}
	notCurrent := !found || newest != domain.ConformancePassed
	if notCurrent == held {
		return nil
	}
	if err := p.store.Write(ctx, func(tx *store.WriteTx) error {
		if notCurrent {
			_, err := tx.SetExecutionHostCondition(ctx, host, domain.ExecutionHostProofNotCurrent, p.now())
			return err
		}
		_, err := tx.ClearExecutionHostCondition(ctx, host, domain.ExecutionHostProofNotCurrent)
		return err
	}); err != nil {
		return fmt.Errorf("settle host %q's proof condition: %w", host, err)
	}
	p.changed()
	return nil
}

// proofCondition reads the outcome of host's newest cordoned record, if it
// has one, and whether the host carries the proof condition now.
func proofCondition(
	ctx context.Context, tx *store.ReadTx, host domain.ExecutionHostID,
) (newest domain.ConformanceOutcome, found, held bool, err error) {
	record, found, err := tx.LatestBackendConformance(ctx, host, domain.BackendCordonedHostProcess)
	if err != nil {
		return "", false, false, err
	}
	h, err := tx.ExecutionHost(ctx, host)
	if err != nil {
		return "", false, false, err
	}
	held = slices.ContainsFunc(h.Conditions, func(o domain.HostObservedCondition) bool {
		return o.Condition == domain.ExecutionHostProofNotCurrent
	})
	return record.Outcome, found, held, nil
}

func (p *cordonProofs) log(level slog.Level, msg string, args ...any) {
	if p.logger != nil {
		p.logger.Log(context.Background(), level, msg, args...)
	}
}
