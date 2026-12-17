package usagecollect

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

const (
	DefaultRefreshAge  = 48 * time.Hour
	DefaultBackoffBase = 5 * time.Minute
	DefaultBackoffCap  = 6 * time.Hour
	PeriodicInterval   = time.Minute
	PeriodicReadAge    = 15 * time.Minute
)

var (
	ErrNoCollector = errors.New("no usage collector for the collector enrollment's harness client")
	ErrNotRunning  = errors.New("usage collection is not running")

	errCollectorChanged = errors.New("the pool's collector changed during collection")
	errDiscarded        = errors.New("reading discarded")
	errUnchanged        = errors.New("collector unchanged")
)

type Outcome string

const (
	OutcomeCollected  Outcome = "collected"
	OutcomeFailed     Outcome = "failed"
	OutcomeDiscarded  Outcome = "discarded"
	OutcomeBackingOff Outcome = "backing_off"
)

var AllOutcomes = []Outcome{OutcomeCollected, OutcomeFailed, OutcomeDiscarded, OutcomeBackingOff}

func (o Outcome) valid() bool {
	switch o {
	case OutcomeCollected, OutcomeFailed, OutcomeDiscarded, OutcomeBackingOff:
		return true
	default:
		return false
	}
}

type Report struct {
	Pool         domain.UsagePoolID           `json:"pool"`
	Outcome      Outcome                      `json:"outcome"`
	BackoffUntil *time.Time                   `json:"backoff_until"`
	Observation  *domain.PoolUsageObservation `json:"observation"`
	Windows      []WindowFreshness            `json:"windows"`
}

type Config struct {
	RefreshAge  time.Duration
	BackoffBase time.Duration
	BackoffCap  time.Duration
	Periodic    bool
	Now         func() time.Time
	Logger      *slog.Logger
}

type Coordinator struct {
	store      *store.Store
	collectors map[domain.HarnessClientKind]runnerio.UsageCollector
	cfg        Config

	mu       sync.Mutex
	runCtx   context.Context
	inflight map[domain.UsagePoolID]*collection
	backoffs map[domain.UsagePoolID]backoff
	resets   map[domain.UsagePoolID]*time.Timer
	epochs   map[domain.UsagePoolID]int
	reads    map[domain.UsagePoolID]periodicRead
	running  sync.WaitGroup
}

type collection struct {
	done             chan struct{}
	report           Report
	err              error
	again            bool
	againPastBackoff bool
	operatorJoined   bool
	periodic         bool
	epoch            int
}

type periodicRead struct {
	collector   domain.ClientEnrollmentID
	generation  int
	at          time.Time
	unsupported bool
}

func (r periodicRead) holds(
	collector domain.ClientEnrollmentID, generation int, dueAt time.Time, now time.Time,
) bool {
	return r.collector == collector && r.generation == generation &&
		(r.unsupported || (now.Before(r.at.Add(PeriodicReadAge)) && !dueAt.After(r.at)))
}

type selection struct {
	record     domain.PoolUsageObservation
	enrollment domain.ClientEnrollment
	enabled    bool
	generation int
}

type attempt struct {
	report     Report
	retryAfter time.Duration
	harness    domain.HarnessClientKind
	read       periodicRead
	skipped    bool
}

type backoff struct {
	failures int
	until    time.Time
}

func New(
	st *store.Store, collectors map[domain.HarnessClientKind]runnerio.UsageCollector, cfg Config,
) *Coordinator {
	if cfg.RefreshAge <= 0 {
		cfg.RefreshAge = DefaultRefreshAge
	}
	if cfg.BackoffBase <= 0 {
		cfg.BackoffBase = DefaultBackoffBase
	}
	if cfg.BackoffCap <= 0 {
		cfg.BackoffCap = DefaultBackoffCap
	}
	if cfg.Now == nil {
		cfg.Now = func() time.Time { return time.Now().UTC() }
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.New(slog.DiscardHandler)
	}
	return &Coordinator{
		store: st, collectors: collectors, cfg: cfg,
		inflight: map[domain.UsagePoolID]*collection{},
		backoffs: map[domain.UsagePoolID]backoff{},
		resets:   map[domain.UsagePoolID]*time.Timer{},
		epochs:   map[domain.UsagePoolID]int{},
		reads:    map[domain.UsagePoolID]periodicRead{},
	}
}

func (c *Coordinator) Start(ctx context.Context) {
	c.mu.Lock()
	c.runCtx = ctx
	c.mu.Unlock()
	var records []domain.PoolUsageObservation
	if err := c.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		records, err = tx.ListPoolUsageObservations(ctx)
		return err
	}); err != nil {
		c.cfg.Logger.Warn("usage collection: arm reset timers", "error", err)
	}
	now := c.cfg.Now()
	c.mu.Lock()
	for _, record := range records {
		c.armReset(record, false)
	}
	c.mu.Unlock()
	for _, record := range records {
		if resetMissed(record, now) {
			c.trigger(record.Pool, "reset passed while stopped", false)
		}
	}
	if c.cfg.Periodic {
		c.running.Go(func() { c.runPeriodic(ctx) })
	}
}

func (c *Coordinator) runPeriodic(ctx context.Context) {
	ticker := time.NewTicker(PeriodicInterval)
	defer ticker.Stop()
	for {
		c.periodicPass(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (c *Coordinator) periodicPass(ctx context.Context) {
	var selections []selection
	if err := c.store.Read(ctx, func(tx *store.ReadTx) error {
		pools, err := collectedPools(ctx, tx)
		if err != nil {
			return err
		}
		for _, pool := range pools {
			selected, err := selectCollector(ctx, tx, pool)
			if err != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				c.cfg.Logger.Warn("usage collection: periodic check skipped a pool", "pool", pool, "error", err)
				continue
			}
			selections = append(selections, selected)
		}
		return nil
	}); err != nil {
		if ctx.Err() == nil {
			c.cfg.Logger.Warn("usage collection: periodic check", "error", err)
		}
		return
	}
	now := c.cfg.Now()
	for _, selected := range selections {
		c.mu.Lock()
		due := c.periodicDue(selected, now)
		c.mu.Unlock()
		if !due {
			continue
		}
		if _, _, err := c.begin(selected.record.Pool, func(*collection) {}, true); err != nil {
			return
		}
	}
}

func (c *Coordinator) periodicDue(selected selection, now time.Time) bool {
	harness := selected.enrollment.HarnessClient
	dueAt := readingsDueAt(selected.record, c.cfg.RefreshAge)
	return harness == domain.HarnessClientCodexCLI && c.collectors[harness] != nil &&
		selected.enabled && selected.generation > 0 &&
		!now.Before(dueAt) &&
		!c.reads[selected.record.Pool].holds(selected.record.Collector, selected.generation, dueAt, now)
}

func (c *Coordinator) Wait() {
	c.mu.Lock()
	ctx := c.runCtx
	c.mu.Unlock()
	<-ctx.Done()
	c.mu.Lock()
	for pool, timer := range c.resets {
		timer.Stop()
		delete(c.resets, pool)
	}
	c.mu.Unlock()
	c.running.Wait()
}

func (c *Coordinator) CollectAll(ctx context.Context) error {
	var pools []domain.UsagePoolID
	if err := c.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		pools, err = collectedPools(ctx, tx)
		return err
	}); err != nil {
		return fmt.Errorf("list usage pools: %w", err)
	}
	for _, pool := range pools {
		c.trigger(pool, "scheduled pass", false)
	}
	return nil
}

func collectedPools(ctx context.Context, tx *store.ReadTx) ([]domain.UsagePoolID, error) {
	identities, err := tx.ListAuthIdentities(ctx)
	if err != nil {
		return nil, err
	}
	var pools []domain.UsagePoolID
	seen := map[domain.UsagePoolID]bool{}
	for _, identity := range identities {
		pool := identity.EffectiveUsagePool()
		if seen[pool] {
			continue
		}
		seen[pool] = true
		switch _, err := tx.DefaultPoolCollector(ctx, pool); {
		case err == nil:
			pools = append(pools, pool)
		case !errors.Is(err, store.ErrNotFound):
			return nil, err
		}
	}
	return pools, nil
}

func (c *Coordinator) RequestRefresh(pool domain.UsagePoolID) {
	if _, until, err := c.begin(pool, func(running *collection) { running.operatorJoined = true }, false); err != nil {
		c.cfg.Logger.Warn("usage collection not started", "pool", pool, "trigger", "operator refresh", "error", err)
	} else if !until.IsZero() {
		c.cfg.Logger.Info("usage collection backing off", "pool", pool, "trigger", "operator refresh", "until", until)
	}
}

func (c *Coordinator) RateLimitEvent(pool domain.UsagePoolID) {
	c.trigger(pool, "rate-limit event", false)
}

func (c *Coordinator) CaptureArrived(
	ctx context.Context, pool domain.UsagePoolID, enrollment domain.ClientEnrollmentID, generation int,
) error {
	var collects bool
	if err := c.store.Read(ctx, func(tx *store.ReadTx) error {
		record, err := storedOrDefault(ctx, tx, pool)
		if errors.Is(err, store.ErrNotFound) {
			return nil
		}
		if err != nil || record.Collector != enrollment {
			return err
		}
		current, err := currentGeneration(ctx, tx, enrollment)
		collects = current == generation
		return err
	}); err != nil {
		return fmt.Errorf("usage capture for %s: %w", pool, err)
	}
	if !collects {
		return nil
	}
	c.mu.Lock()
	delete(c.backoffs, pool)
	if running := c.inflight[pool]; running != nil {
		running.againPastBackoff = true
	}
	c.mu.Unlock()
	c.trigger(pool, "usage capture", true)
	return nil
}

func (c *Coordinator) Refresh(ctx context.Context, pool domain.UsagePoolID) (Report, error) {
	running, until, err := c.start(pool, false)
	if err != nil {
		return Report{}, err
	}
	if running == nil {
		record, err := c.storedRecord(ctx, pool)
		if err != nil {
			return Report{}, err
		}
		report := c.report(pool, OutcomeBackingOff, record)
		report.BackoffUntil = &until
		return report, nil
	}
	select {
	case <-running.done:
		return running.report, running.err
	case <-ctx.Done():
		return Report{}, ctx.Err()
	}
}

func (c *Coordinator) ApplyPartial(
	ctx context.Context, pool domain.UsagePoolID, reading domain.WindowReading,
) (bool, error) {
	var applied domain.PoolUsageObservation
	needsCollection := false
	err := c.store.Write(ctx, func(tx *store.WriteTx) error {
		stored, err := tx.GetPoolUsageObservation(ctx, pool)
		if errors.Is(err, store.ErrNotFound) {
			needsCollection = true
			return errDiscarded
		}
		if err != nil {
			return err
		}
		enrollment, err := tx.GetClientEnrollment(ctx, stored.Collector)
		if err != nil {
			return err
		}
		var ok bool
		if applied, ok = applyPartial(stored, reading, enrollment.HarnessClient); !ok {
			needsCollection = true
			return errDiscarded
		}
		err = tx.RecordPoolUsageObservation(ctx, applied, c.cfg.Now())
		if errors.Is(err, store.ErrReadingGenerationReplaced) || errors.Is(err, store.ErrStaleWrite) {
			return errDiscarded
		}
		return err
	})
	if needsCollection {
		c.trigger(pool, "dropped partial update", false)
	}
	if errors.Is(err, errDiscarded) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("apply partial usage update to %s: %w", pool, err)
	}
	c.mu.Lock()
	c.armReset(applied, false)
	c.mu.Unlock()
	return true, nil
}

func (c *Coordinator) SetCollector(
	ctx context.Context, pool domain.UsagePoolID, collector domain.ClientEnrollmentID,
) (Reassignment, error) {
	result, err := Reassign(ctx, c.store, pool, collector, c.cfg.Now)
	if err != nil || !result.Recorded {
		return result, err
	}
	c.CollectorReassigned(pool)
	return result, nil
}

func (c *Coordinator) CollectorReassigned(pool domain.UsagePoolID) {
	c.mu.Lock()
	c.epochs[pool]++
	delete(c.backoffs, pool)
	delete(c.reads, pool)
	if timer := c.resets[pool]; timer != nil {
		timer.Stop()
		delete(c.resets, pool)
	}
	c.mu.Unlock()
	c.trigger(pool, "collector reassigned", true)
}

type Reassignment struct {
	Pool              domain.UsagePoolID        `json:"pool"`
	PreviousCollector domain.ClientEnrollmentID `json:"previous_collector"`
	Collector         domain.ClientEnrollmentID `json:"collector"`
	Recorded          bool                      `json:"recorded"`
}

func Reassign(
	ctx context.Context, st *store.Store, pool domain.UsagePoolID, collector domain.ClientEnrollmentID,
	now func() time.Time,
) (Reassignment, error) {
	var (
		result   Reassignment
		applyErr error
	)
	err := st.Write(ctx, func(tx *store.WriteTx) error {
		if result, applyErr = ReassignTx(ctx, tx, pool, collector, now()); applyErr != nil {
			return applyErr
		}
		if !result.Recorded {
			return errUnchanged
		}
		return nil
	})
	switch {
	case errors.Is(err, errUnchanged):
		return result, nil
	case applyErr != nil:
		return Reassignment{}, applyErr
	case err != nil:
		return Reassignment{}, fmt.Errorf("reassign the collector of %s to %s: %w", pool, collector, err)
	}
	return result, nil
}

func ReassignTx(
	ctx context.Context, tx *store.WriteTx, pool domain.UsagePoolID, collector domain.ClientEnrollmentID, at time.Time,
) (Reassignment, error) {
	result := Reassignment{Pool: pool, Collector: collector}
	record, err := storedOrDefault(ctx, &tx.ReadTx, pool)
	if err == nil {
		result.PreviousCollector = record.Collector
		if record.Collector == collector {
			return result, nil
		}
		err = tx.RequireEnrollmentOnPool(ctx, pool, collector)
	}
	if err == nil {
		err = tx.RecordPoolUsageObservation(ctx, reassigned(record, collector), at)
	}
	if err != nil {
		return Reassignment{}, fmt.Errorf("reassign the collector of %s to %s: %w", pool, collector, err)
	}
	result.Recorded = true
	return result, nil
}

func (c *Coordinator) trigger(pool domain.UsagePoolID, reason string, fresh bool) {
	if _, until, err := c.start(pool, fresh); err != nil {
		c.cfg.Logger.Warn("usage collection not started", "pool", pool, "trigger", reason, "error", err)
	} else if !until.IsZero() {
		c.cfg.Logger.Info("usage collection backing off", "pool", pool, "trigger", reason, "until", until)
	}
}

func (c *Coordinator) start(pool domain.UsagePoolID, fresh bool) (*collection, time.Time, error) {
	return c.begin(pool, func(running *collection) { running.again = running.again || fresh }, false)
}

func (c *Coordinator) begin(
	pool domain.UsagePoolID, join func(*collection), periodic bool,
) (*collection, time.Time, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	ctx := c.runCtx
	if ctx == nil || ctx.Err() != nil {
		return nil, time.Time{}, ErrNotRunning
	}
	if running := c.inflight[pool]; running != nil {
		join(running)
		running.periodic = running.periodic && periodic
		return running, time.Time{}, nil
	}
	if held := c.backoffs[pool]; c.cfg.Now().Before(held.until) {
		return nil, held.until, nil
	}
	running := &collection{done: make(chan struct{}), epoch: c.epochs[pool], periodic: periodic}
	c.inflight[pool] = running
	c.running.Go(func() {
		result, err := c.collect(ctx, pool, running)
		if result.skipped {
			close(running.done)
			return
		}
		report := result.report
		changed := errors.Is(err, errCollectorChanged)
		if changed {
			report, err = c.report(pool, OutcomeDiscarded, nil), nil
		}
		c.mu.Lock()
		delete(c.inflight, pool)
		c.settle(pool, running, report, result)
		again := running.again || (running.operatorJoined &&
			(result.harness != domain.HarnessClientCodexCLI || report.Outcome == OutcomeDiscarded))
		if running.againPastBackoff {
			delete(c.backoffs, pool)
		}
		c.mu.Unlock()
		running.report, running.err = report, err
		close(running.done)
		switch {
		case changed || again:
			c.trigger(pool, "event during collection", false)
		case err != nil && !errors.Is(err, ErrNoCollector) && ctx.Err() == nil:
			c.cfg.Logger.Warn("usage collection failed", "pool", pool, "error", err)
		}
	})
	return running, time.Time{}, nil
}

func (c *Coordinator) settle(pool domain.UsagePoolID, running *collection, report Report, result attempt) {
	if running.epoch != c.epochs[pool] {
		return
	}
	switch report.Outcome {
	case OutcomeCollected:
		delete(c.backoffs, pool)
		c.reads[pool] = result.read
	case OutcomeFailed:
		held := c.backoffs[pool]
		held.failures++
		delay := c.cfg.BackoffBase
		for i := 1; i < held.failures && delay < c.cfg.BackoffCap; i++ {
			delay *= 2
		}
		delay = max(min(delay, c.cfg.BackoffCap), result.retryAfter)
		held.until = c.cfg.Now().Add(delay)
		c.backoffs[pool] = held
	case OutcomeDiscarded, OutcomeBackingOff:
	}
	if report.Observation != nil {
		c.armReset(*report.Observation, report.Outcome != OutcomeCollected)
	}
}

func (c *Coordinator) armReset(record domain.PoolUsageObservation, owed bool) {
	if timer := c.resets[record.Pool]; timer != nil {
		timer.Stop()
		delete(c.resets, record.Pool)
	}
	if c.runCtx == nil || c.runCtx.Err() != nil {
		return
	}
	now := c.cfg.Now()
	at, ok := nextReset(record, now)
	if retry := now.Add(c.cfg.BackoffBase); owed && resetMissed(record, now) && (!ok || retry.Before(at)) {
		at, ok = retry, true
	}
	if !ok {
		return
	}
	pool := record.Pool
	if until := c.backoffs[pool].until; until.After(at) {
		at = until
	}
	c.resets[pool] = time.AfterFunc(at.Sub(now), func() { c.resetReached(pool) })
}

func (c *Coordinator) resetReached(pool domain.UsagePoolID) {
	_, until, err := c.start(pool, true)
	if err != nil || until.IsZero() {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.runCtx.Err() != nil {
		return
	}
	if timer := c.resets[pool]; timer != nil {
		timer.Stop()
	}
	c.resets[pool] = time.AfterFunc(until.Sub(c.cfg.Now()), func() { c.resetReached(pool) })
}

func (c *Coordinator) collect(ctx context.Context, pool domain.UsagePoolID, running *collection) (attempt, error) {
	var selected selection
	if err := c.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		selected, err = selectCollector(ctx, tx, pool)
		return err
	}); err != nil {
		return attempt{}, fmt.Errorf("collect usage for %s: %w", pool, err)
	}
	record, enrollment, generation := selected.record, selected.enrollment, selected.generation
	startedAt := c.cfg.Now()
	c.mu.Lock()
	skipped := running.periodic && !c.periodicDue(selected, startedAt)
	if skipped {
		delete(c.inflight, pool)
	}
	c.mu.Unlock()
	if skipped {
		return attempt{skipped: true}, nil
	}
	out := attempt{harness: enrollment.HarnessClient}
	collector := c.collectors[enrollment.HarnessClient]
	if collector == nil {
		return out, fmt.Errorf("collect usage for %s: %s is %s: %w",
			pool, enrollment.ID, enrollment.HarnessClient, ErrNoCollector)
	}
	var (
		result  runnerio.UsageCollection
		callErr error
	)
	if generation == 0 {
		callErr = noGenerationToRead(enrollment)
	} else {
		result, callErr = collector.CollectUsage(ctx, runnerio.UsageCollectionRequest{
			Enrollment: enrollment, Generation: generation,
		})
	}
	if ctx.Err() != nil {
		return out, ctx.Err()
	}
	if callErr == nil {
		callErr = requireStamped(result.Windows, enrollment.ID, generation)
	}
	var throttle *runnerio.UsageThrottleError
	if errors.As(callErr, &throttle) {
		out.retryAfter = throttle.RetryAfter
	}
	var written, held domain.PoolUsageObservation
	err := c.store.Write(ctx, func(tx *store.WriteTx) error {
		at := c.cfg.Now()
		stored, err := storedOrDefault(ctx, &tx.ReadTx, pool)
		if err != nil {
			return err
		}
		held = stored
		c.mu.Lock()
		superseded := c.inflight[pool].epoch != c.epochs[pool]
		c.mu.Unlock()
		if superseded || stored.Collector != record.Collector {
			return errCollectorChanged
		}
		if !sameReadings(stored.Windows, record.Windows) {
			return errDiscarded
		}
		if current, err := currentGeneration(ctx, &tx.ReadTx, record.Collector); err != nil {
			return err
		} else if signInEnded := current == 0 && callErr != nil; current != generation && !signInEnded {
			return errDiscarded
		}
		written = applyCollection(stored, result, callErr, at)
		err = tx.RecordPoolUsageObservation(ctx, written, at)
		switch {
		case errors.Is(err, store.ErrReadingGenerationReplaced), errors.Is(err, store.ErrStaleWrite):
			return errDiscarded
		case err != nil && callErr == nil:
			callErr = err
			written = applyCollection(stored, runnerio.UsageCollection{}, err, at)
			return tx.RecordPoolUsageObservation(ctx, written, at)
		}
		return err
	})
	switch {
	case errors.Is(err, errDiscarded):
		out.report = c.report(pool, OutcomeDiscarded, &held)
		return out, nil
	case err != nil:
		return out, fmt.Errorf("record usage for %s: %w", pool, err)
	}
	outcome := OutcomeCollected
	if written.LastAttempt.Status == domain.CollectionAttemptFailed {
		outcome = OutcomeFailed
	}
	out.report = c.report(pool, outcome, &written)
	out.read = periodicRead{
		collector: record.Collector, generation: generation, at: startedAt,
		unsupported: written.LastAttempt.Status == domain.CollectionAttemptUnsupported,
	}
	return out, nil
}

func selectCollector(ctx context.Context, tx *store.ReadTx, pool domain.UsagePoolID) (selection, error) {
	record, err := storedOrDefault(ctx, tx, pool)
	if err != nil {
		return selection{}, err
	}
	enrollment, err := tx.GetClientEnrollment(ctx, record.Collector)
	if err != nil {
		return selection{}, err
	}
	identity, err := tx.GetAuthIdentity(ctx, enrollment.AuthIdentityID)
	if err != nil {
		return selection{}, err
	}
	generation, err := currentGeneration(ctx, tx, record.Collector)
	if err != nil {
		return selection{}, err
	}
	return selection{record: record, enrollment: enrollment, enabled: identity.Enabled, generation: generation}, nil
}

func (c *Coordinator) storedRecord(ctx context.Context, pool domain.UsagePoolID) (*domain.PoolUsageObservation, error) {
	var record *domain.PoolUsageObservation
	err := c.store.Read(ctx, func(tx *store.ReadTx) error {
		stored, err := tx.GetPoolUsageObservation(ctx, pool)
		switch {
		case err == nil:
			record = &stored
		case !errors.Is(err, store.ErrNotFound):
			return err
		}
		return nil
	})
	return record, err
}

func (c *Coordinator) report(pool domain.UsagePoolID, outcome Outcome, record *domain.PoolUsageObservation) Report {
	report := Report{Pool: pool, Outcome: outcome, Observation: record, Windows: []WindowFreshness{}}
	if record != nil {
		report.Windows = windowsFreshness(*record, c.cfg.Now(), c.cfg.RefreshAge)
	}
	return report
}

func storedOrDefault(ctx context.Context, tx *store.ReadTx, pool domain.UsagePoolID) (domain.PoolUsageObservation, error) {
	record, err := tx.GetPoolUsageObservation(ctx, pool)
	if !errors.Is(err, store.ErrNotFound) {
		return record, err
	}
	collector, err := tx.DefaultPoolCollector(ctx, pool)
	if err != nil {
		return domain.PoolUsageObservation{}, err
	}
	return domain.PoolUsageObservation{Pool: pool, Collector: collector}, nil
}

func currentGeneration(ctx context.Context, tx *store.ReadTx, id domain.ClientEnrollmentID) (int, error) {
	current, err := tx.UsageSampleGeneration(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return 0, nil
	}
	return current.Ordinal, err
}

func noGenerationToRead(enrollment domain.ClientEnrollment) error {
	if enrollment.AuthMethod.SignsInPerHost() {
		return errors.New("no open execution host holds a current sign-in approved for usage readings. " +
			"Sign in again with `freesided auth re-enroll` and approve usage_reading")
	}
	return errors.New("the collector has no credential generation it can read usage with. Check its enrollment and retry")
}

func sameReadings(left, right []domain.WindowReading) bool {
	return slices.EqualFunc(left, right, func(l, r domain.WindowReading) bool {
		return l.Window == r.Window && l.EnrollmentID == r.EnrollmentID && l.Generation == r.Generation &&
			l.ObservedAt.Equal(r.ObservedAt)
	})
}

func requireStamped(readings []domain.WindowReading, enrollment domain.ClientEnrollmentID, generation int) error {
	for _, reading := range readings {
		if reading.EnrollmentID != enrollment || reading.Generation != generation {
			return fmt.Errorf("collector returned window %s stamped %s generation %d, asked under %s generation %d",
				reading.Window, reading.EnrollmentID, reading.Generation, enrollment, generation)
		}
	}
	return nil
}
