package observe

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/observe/observedb"
)

const DefaultInterval = time.Second

var ErrNoObservedTimeline = errors.New("run has no observed timeline")

type Observer interface {
	ObserveRun(ctx context.Context, runID domain.RunID) (domain.RunObservation, error)
}

type authenticatedObserver interface {
	ObserveConclusion(
		ctx context.Context, runID domain.RunID,
	) (domain.RunObservation, domain.RunConclusion, error)
}

type Config struct {
	RunID    domain.RunID
	Interval time.Duration
	Window   time.Duration
	Once     bool
	Now      func() time.Time
}

func Follow(ctx context.Context, obs Observer, out io.Writer, cfg Config) error {
	if cfg.RunID == "" {
		return fmt.Errorf("follow: run id: %w", domain.ErrEmptyID)
	}
	interval := cfg.Interval
	if interval <= 0 {
		interval = DefaultInterval
	}
	window := cfg.Window
	if window <= 0 {
		window = domain.DefaultObservationFreshnessWindow
	}
	now := cfg.Now
	if now == nil {
		now = func() time.Time { return time.Now().UTC() }
	}

	f := newFollower(out, window)
	started := false
	var (
		last            Conclusion
		lastObservation domain.RunObservation
	)
	for {
		observation, conclusion, err := observeConclusion(ctx, obs, cfg.RunID)
		if err != nil {
			if started && ctx.Err() != nil {
				if err := f.printStatusIfStale(lastObservation, now()); err != nil {
					return err
				}
				return f.emitOutcome(last)
			}
			return fmt.Errorf("follow %q: %w", cfg.RunID, err)
		}
		lastObservation = observation
		if !started {
			if !observed(observation) {
				return fmt.Errorf("follow %q: %w", cfg.RunID, ErrNoObservedTimeline)
			}
			if err := f.line("run " + identifier(string(cfg.RunID))); err != nil {
				return err
			}
			started = true
		}
		at := now()
		changed, err := f.emit(observation, at)
		if err != nil {
			return err
		}
		last = conclusion
		done := cfg.Once || (conclusion.Final && !changed)
		if !done {
			select {
			case <-ctx.Done():
				done, at = true, now()
			case <-time.After(interval):
			}
		}
		if !done {
			continue
		}
		if err := f.printStatusIfStale(observation, at); err != nil {
			return err
		}
		return f.emitOutcome(conclusion)
	}
}

func observeConclusion(
	ctx context.Context, obs Observer, runID domain.RunID,
) (domain.RunObservation, Conclusion, error) {
	if authenticated, ok := obs.(authenticatedObserver); ok {
		return authenticated.ObserveConclusion(ctx, runID)
	}
	observation, err := obs.ObserveRun(ctx, runID)
	if err != nil {
		return domain.RunObservation{}, Conclusion{}, err
	}
	return observation, Conclude(observation), nil
}

func observed(o domain.RunObservation) bool {
	return len(o.Milestones) > 0 || len(o.Invocations) > 0 || o.Hold != nil
}

type follower struct {
	out        io.Writer
	window     time.Duration
	seen       map[string]bool
	statusKey  string
	lastBlock  string
	haveStatus bool
}

func newFollower(out io.Writer, window time.Duration) *follower {
	return &follower{out: out, window: window, seen: map[string]bool{}}
}

func (f *follower) line(text string) error {
	if _, err := fmt.Fprintln(f.out, text); err != nil {
		return fmt.Errorf("follow: write output: %w", err)
	}
	return nil
}

func (f *follower) emit(o domain.RunObservation, asOf time.Time) (bool, error) {
	changed := false
	for _, m := range o.Milestones {
		key := milestoneKey(m)
		if f.seen[key] {
			continue
		}
		f.seen[key] = true
		if err := f.line(formatMilestone(m)); err != nil {
			return changed, err
		}
		changed = true
	}
	_, state := statusBlock(o, asOf, f.window)
	if f.haveStatus && strings.Join(state, "\n") == f.statusKey {
		return changed, nil
	}
	if err := f.printStatus(o, asOf); err != nil {
		return changed, err
	}
	return true, nil
}

func (f *follower) printStatusIfStale(o domain.RunObservation, asOf time.Time) error {
	if f.haveStatus && f.block(o, asOf) == f.lastBlock {
		return nil
	}
	return f.printStatus(o, asOf)
}

func (f *follower) printStatus(o domain.RunObservation, asOf time.Time) error {
	header, state := statusBlock(o, asOf, f.window)
	lines := append([]string{header}, state...)
	f.haveStatus = true
	f.statusKey, f.lastBlock = strings.Join(state, "\n"), strings.Join(lines, "\n")
	for _, text := range lines {
		if err := f.line(text); err != nil {
			return err
		}
	}
	return nil
}

func (f *follower) block(o domain.RunObservation, asOf time.Time) string {
	header, state := statusBlock(o, asOf, f.window)
	return strings.Join(append([]string{header}, state...), "\n")
}

func (f *follower) emitOutcome(c Conclusion) error {
	text := "outcome  " + string(c.Outcome)
	if c.Reason != nil {
		text += "  reason=" + string(*c.Reason)
	}
	if c.Terminal != nil {
		text += "  terminal=" + string(*c.Terminal)
	}
	return f.line(text)
}

func milestoneKey(m domain.RunMilestone) string {
	invocation := ""
	if m.InvocationID != nil {
		invocation = string(*m.InvocationID)
	}
	return string(m.Kind) + "\x00" + invocation
}

func formatMilestone(m domain.RunMilestone) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s  %s", stamp(m.RecordedAt), m.Kind)
	if m.InvocationID != nil {
		fmt.Fprintf(&b, "  invocation=%s", identifier(string(*m.InvocationID)))
	}
	if m.Terminal != nil {
		fmt.Fprintf(&b, "  terminal=%s", *m.Terminal)
	}
	if m.Outcome != nil {
		fmt.Fprintf(&b, "  outcome=%s", *m.Outcome)
	}
	if m.Reason != nil {
		fmt.Fprintf(&b, "  reason=%s", *m.Reason)
	}
	return b.String()
}

func statusBlock(
	o domain.RunObservation, asOf time.Time, window time.Duration,
) (string, []string) {
	header := fmt.Sprintf("status  elapsed=%s  last-observed=%s",
		elapsedField(o, asOf, Conclude(o).Final), lastObservedField(o))
	state := []string{holdLine(o)}
	observations := make(map[domain.InvocationID]domain.InvocationObservation, len(o.Invocations))
	for _, obs := range o.Invocations {
		observations[obs.InvocationID] = obs
	}
	for _, id := range invocationIDs(o) {
		obs, ok := observations[id]
		var last *domain.InvocationObservation
		if ok {
			last = &obs
		}
		liveness := domain.DeriveInvocationLiveness(last, asOf, window)
		if last == nil {
			state = append(state, fmt.Sprintf("  invocation  %s  liveness=%s",
				identifier(string(id)), liveness))
			continue
		}
		state = append(state,
			fmt.Sprintf("  invocation  %s  status=%s  liveness=%s  observed-at=%s",
				identifier(string(id)), last.Status, liveness, stamp(last.ObservedAt)))
	}
	return header, state
}

func holdLine(o domain.RunObservation) string {
	if o.Hold == nil {
		return "  hold  none"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "  hold  %s", o.Hold.Reason)
	if o.Hold.InvocationID != nil {
		fmt.Fprintf(&b, "  invocation=%s", identifier(string(*o.Hold.InvocationID)))
	}
	fmt.Fprintf(&b, "  first-observed=%s  last-observed=%s",
		stamp(o.Hold.FirstObservedAt), stamp(o.Hold.LastObservedAt))
	return b.String()
}

func invocationIDs(o domain.RunObservation) []domain.InvocationID {
	seen := map[domain.InvocationID]bool{}
	ids := []domain.InvocationID{}
	add := func(id domain.InvocationID) {
		if id == "" || seen[id] {
			return
		}
		seen[id] = true
		ids = append(ids, id)
	}
	for _, obs := range o.Invocations {
		add(obs.InvocationID)
	}
	for _, m := range o.Milestones {
		if m.InvocationID != nil {
			add(*m.InvocationID)
		}
	}
	slices.Sort(ids)
	return ids
}

func elapsedField(o domain.RunObservation, asOf time.Time, final bool) string {
	if final {
		elapsed, ok := o.Elapsed(asOf)
		if !ok {
			return "unknown"
		}
		return elapsed.Truncate(time.Second).String()
	}
	submitted, ok := o.SubmittedAt()
	if !ok || asOf.Before(submitted) {
		return "unknown"
	}
	return asOf.Sub(submitted).Truncate(time.Second).String()
}

func lastObservedField(o domain.RunObservation) string {
	at, ok := o.LastObservedAt()
	if !ok {
		return "unknown"
	}
	return stamp(at)
}

func stamp(t time.Time) string {
	return t.UTC().Format(time.RFC3339)
}

func identifier(id string) string {
	if !safeIdentifier(id) {
		return strconv.Quote(id)
	}
	return id
}

func safeIdentifier(id string) bool {
	if id == "" {
		return false
	}
	for _, r := range id {
		if r == ' ' || r == '"' || !strconv.IsPrint(r) {
			return false
		}
	}
	return true
}

type (
	Outcome    = domain.RunOutcome
	Conclusion = domain.RunConclusion
)

type SupervisionState string

const (
	SupervisionUnobserved             SupervisionState = "unobserved"
	SupervisionPending                SupervisionState = "pending"
	SupervisionWaitingForSpecApproval SupervisionState = "waiting_for_specification_approval"
	SupervisionImplementationBound    SupervisionState = "implementation_bound"
	SupervisionAttentionRequired      SupervisionState = "attention_required"
	SupervisionPublicationReady       SupervisionState = "publication_ready"
	SupervisionPublished              SupervisionState = "published"
	SupervisionBlocked                SupervisionState = "blocked"
	SupervisionFailed                 SupervisionState = "failed"
	SupervisionLost                   SupervisionState = "lost"
	SupervisionCompleted              SupervisionState = "completed"
	SupervisionStopped                SupervisionState = "stopped"
	SupervisionAbandoned              SupervisionState = "abandoned"
)

var AllSupervisionStates = []SupervisionState{
	SupervisionUnobserved,
	SupervisionPending,
	SupervisionWaitingForSpecApproval,
	SupervisionImplementationBound,
	SupervisionAttentionRequired,
	SupervisionPublicationReady,
	SupervisionPublished,
	SupervisionBlocked,
	SupervisionFailed,
	SupervisionLost,
	SupervisionCompleted,
	SupervisionStopped,
	SupervisionAbandoned,
}

func (s SupervisionState) valid() bool {
	switch s {
	case SupervisionUnobserved,
		SupervisionPending,
		SupervisionWaitingForSpecApproval,
		SupervisionImplementationBound,
		SupervisionAttentionRequired,
		SupervisionPublicationReady,
		SupervisionPublished,
		SupervisionBlocked,
		SupervisionFailed,
		SupervisionLost,
		SupervisionCompleted,
		SupervisionStopped,
		SupervisionAbandoned:
		return true
	default:
		return false
	}
}

const (
	OutcomePending   = domain.RunOutcomePending
	OutcomePublished = domain.RunOutcomePublished
	OutcomeBlocked   = domain.RunOutcomeBlocked
	OutcomeFailed    = domain.RunOutcomeFailed
	OutcomeLost      = domain.RunOutcomeLost
	OutcomeCompleted = domain.RunOutcomeCompleted
	OutcomeHandedOff = domain.RunOutcomeHandedOff
	OutcomeStopped   = domain.RunOutcomeStopped
	OutcomeAbandoned = domain.RunOutcomeAbandoned
)

var AllOutcomes = domain.AllRunOutcomes

var (
	ErrInvalidOutcome        = domain.ErrInvalidRunOutcome
	ErrOutcomeDetailMismatch = domain.ErrRunOutcomeDetailMismatch
)

func Conclude(observation domain.RunObservation) Conclusion {
	return domain.ConcludeRun(observation)
}

func deriveSupervisionState(snapshot observedb.Snapshot, conclusion Conclusion) SupervisionState {
	if conclusion.Final {
		switch {
		case conclusion.Outcome == OutcomePublished && !publicationAccepted(snapshot):
			return SupervisionPublicationReady
		case conclusion.Outcome == OutcomeHandedOff:
			return SupervisionImplementationBound
		}
		return SupervisionState(conclusion.Outcome)
	}
	for _, item := range snapshot.AttentionItems {
		if item.Type == domain.AttentionSpecApproval && len(item.RequestedDecision) > 0 {
			return SupervisionWaitingForSpecApproval
		}
	}
	for _, item := range snapshot.AttentionItems {
		if len(item.RequestedDecision) > 0 {
			return SupervisionAttentionRequired
		}
	}
	if snapshot.Attempt != nil && snapshot.Attempt.ApprovedSpecDigest != "" &&
		snapshot.Observation.RunID == snapshot.Attempt.SpecificationRunID {
		return SupervisionImplementationBound
	}
	return SupervisionState(conclusion.Outcome)
}

func publicationAccepted(snapshot observedb.Snapshot) bool {
	if !snapshot.PublicationReadyAuthenticated ||
		snapshot.ProducingInvocationID == "" || snapshot.PublicationInvocationID == "" {
		return false
	}
	completed := false
	ready := false
	for _, milestone := range snapshot.Observation.Milestones {
		if milestone.InvocationID == nil {
			continue
		}
		if milestone.Kind == domain.MilestoneTerminalRecorded &&
			*milestone.InvocationID == snapshot.ProducingInvocationID &&
			milestone.Terminal != nil && *milestone.Terminal == domain.ObservedStatusCompleted {
			completed = true
		}
		if milestone.Kind == domain.MilestonePublicationReady &&
			*milestone.InvocationID == snapshot.PublicationInvocationID {
			ready = true
		}
	}
	return completed && ready
}
