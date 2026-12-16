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

const namedHostProbeTimeout = time.Minute

type cordonSuite interface {
	Full(context.Context) error
	ProbeBeforeJob(context.Context) error
}

var (
	_ cordonSuite = (*cordon.Suite)(nil)
	_ cordonSuite = cordonhost.ClassSuite{}
)

type cordonProofs struct {
	store   *store.Store
	now     func() time.Time
	logger  *slog.Logger
	changed func()

	mu       sync.Mutex
	proofs   map[hostClass]*hostProof
	desktops map[domain.ExecutionHostID]*hostDesktop

	pinRetry codexPinRetry
}

type hostClass struct {
	host  domain.ExecutionHostID
	class domain.RunnerBackendClass
}

type hostProof struct {
	suite  cordonSuite
	digest func() domain.Digest

	pass        sync.RWMutex
	provedUnder domain.Digest
	passed      bool
	provedOn    string

	settle sync.Mutex
}

func newCordonProofs(st *store.Store, logger *slog.Logger) *cordonProofs {
	return &cordonProofs{
		store: st, now: func() time.Time { return time.Now().UTC() }, logger: logger, changed: func() {},
		proofs: map[hostClass]*hostProof{}, desktops: map[domain.ExecutionHostID]*hostDesktop{},
	}
}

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

func (p *cordonProofs) Recorder(host domain.ExecutionHostID) StoreConformanceRecorder {
	return StoreConformanceRecorder{Store: p.store, Host: host}
}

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

func cordonedFirst(a, b domain.RunnerBackendClass) int {
	rank := func(class domain.RunnerBackendClass) int {
		if class == domain.BackendCordonedHostProcess {
			return 0
		}
		return 1
	}
	return cmp.Compare(rank(a), rank(b))
}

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

func (p *cordonProofs) preJobNamedHost(ctx context.Context, at hostClass, h *hostProof) error {
	if !h.pass.TryRLock() {
		return fmt.Errorf("cordon proofs: a full pass of %s is running on host %q", at.class, at.host)
	}
	current := h.provedUnder == h.digest()
	h.pass.RUnlock()
	if !current {
		return fmt.Errorf("cordon proofs: host %q's %s configuration changed since its last full pass", at.host, at.class)
	}
	probeCtx, cancel := context.WithTimeout(ctx, namedHostProbeTimeout)
	defer cancel()
	err := h.suite.ProbeBeforeJob(probeCtx)
	if err == nil {
		return nil
	}
	noAnswer := errors.Is(err, cordonhost.ErrNoAnswer)
	jobCanceled := noAnswer && ctx.Err() != nil
	var failed *cordon.ConformanceFailure
	undeclared := errors.As(err, &failed) && failed.Check == cordon.CheckDeclaration
	if !jobCanceled && h.pass.TryLock() {
		defer h.pass.Unlock()
		switch {
		case noAnswer, undeclared && h.passed, p.desktopWithheld(at, err):
			h.provedUnder = ""
		case failed != nil:
			h.passed = false
		}
	}
	return errors.Join(err, p.settle(ctx, at, h, false))
}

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

func (p *cordonProofs) full(ctx context.Context, at hostClass, h *hostProof) error {
	h.pass.Lock()
	defer h.pass.Unlock()
	_, err := p.passIfFree(ctx, at, h)
	return err
}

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
	h.provedUnder, h.passed = digest, err == nil
	if at == daemonCordon {
		p.notePinOutcome(err)
	}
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
		p.log(slog.LevelInfo, "the host-process class is proven",
			"host", at.host, "class", at.class, "configuration_digest", digest)
		return nil
	}
	p.log(slog.LevelWarn, "the host-process class declares nothing on this host; unattended admission refuses it "+
		"until a pass succeeds", "host", at.host, "class", at.class, "configuration_digest", digest, "reason", err.Error())
	return nil
}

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

var daemonCordon = hostClass{domain.DaemonHostID, domain.BackendCordonedHostProcess}

type codexPinRetry struct {
	mu        sync.Mutex
	failed    bool
	failures  int
	epoch     int
	pending   bool
	ctx       context.Context
	cancel    context.CancelFunc
	recovered func()
	wg        sync.WaitGroup
}

func codexPinFailed(err error) bool {
	var failed *cordon.ConformanceFailure
	return errors.As(err, &failed) && failed.Check == cordon.CheckCodexCLIPin
}

func (p *cordonProofs) notePinOutcome(err error) {
	r := &p.pinRetry
	r.mu.Lock()
	defer r.mu.Unlock()
	if codexPinFailed(err) {
		r.failed = true
		r.failures++
		p.scheduleRetryLocked()
		return
	}
	wasFailed := r.failed
	r.failed, r.failures, r.pending = false, 0, false
	r.epoch++
	if !wasFailed || err != nil {
		return
	}
	p.log(slog.LevelInfo, "the cordon's Codex CLI pin is restored; held cordoned adapter proofs and admission run again",
		"host", daemonCordon.host)
	if r.ctx == nil || r.recovered == nil || r.ctx.Err() != nil {
		return
	}
	r.wg.Go(r.recovered)
}

func (p *cordonProofs) scheduleRetryLocked() {
	r := &p.pinRetry
	if r.ctx == nil || r.pending || r.ctx.Err() != nil {
		return
	}
	r.pending = true
	epoch, wait := r.epoch, followerBackoff(r.failures)
	p.log(slog.LevelWarn, "the cordon's Codex CLI pin is unavailable; the daemon retries its configured path, PATH, "+
		"and Homebrew's download cache after a backoff", "host", daemonCordon.host, "retry_in", wait, "failures", r.failures)
	ctx := r.ctx
	r.wg.Go(func() { p.retryPin(ctx, epoch, wait) })
}

func (p *cordonProofs) retryPin(ctx context.Context, epoch int, wait time.Duration) {
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-ctx.Done():
		return
	}
	r := &p.pinRetry
	r.mu.Lock()
	if epoch != r.epoch {
		r.mu.Unlock()
		return
	}
	r.pending = false
	current := r.failed
	r.mu.Unlock()
	if !current {
		return
	}
	h, err := p.proof(daemonCordon)
	if err == nil {
		err = p.full(ctx, daemonCordon, h)
	}
	if err != nil && ctx.Err() == nil {
		p.log(slog.LevelWarn, "retry the cordon's Codex CLI pin", "host", daemonCordon.host, "error", err)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if epoch == r.epoch && r.failed {
		p.scheduleRetryLocked()
	}
}

func (p *cordonProofs) startPinRetries(ctx context.Context, recovered func()) {
	r := &p.pinRetry
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.ctx != nil {
		return
	}
	r.ctx, r.cancel = context.WithCancel(ctx)
	r.recovered = recovered
	if r.failed {
		p.scheduleRetryLocked()
	}
}

func (p *cordonProofs) Close(ctx context.Context) error {
	r := &p.pinRetry
	r.mu.Lock()
	if r.cancel != nil {
		r.cancel()
	}
	r.mu.Unlock()
	done := make(chan struct{})
	go func() {
		r.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("stop the Codex CLI pin retries: %w", ctx.Err())
	}
}
