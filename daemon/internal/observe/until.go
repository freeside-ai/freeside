package observe

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/observe/observedb"
)

var ErrUntilTimeout = errors.New("condition not met before timeout")

type untilKind string

const (
	untilCard          untilKind = "card"
	untilStageStarted  untilKind = "stage-started"
	untilStageFinished untilKind = "stage-finished"
	untilParkEnded     untilKind = "park-ended"
)

var allUntilKinds = []untilKind{untilCard, untilStageStarted, untilStageFinished, untilParkEnded}

func (k untilKind) valid() bool {
	switch k {
	case untilCard, untilStageStarted, untilStageFinished, untilParkEnded:
		return true
	default:
		return false
	}
}

var (
	startableStages  = []domain.StageName{domain.StageNameSpecification, domain.StageNameImplementation}
	finishableStages = []domain.StageName{domain.StageNameImplementation}
)

type Until struct {
	kind      untilKind
	attention domain.AttentionType
	stage     domain.StageName
}

func ParseUntil(text string) (Until, error) {
	name, value, hasValue := strings.Cut(text, "=")
	kind := untilKind(name)
	if !kind.valid() {
		return Until{}, fmt.Errorf("%w: -until %q: condition must be one of %v", ErrUsage, text, allUntilKinds)
	}
	switch kind {
	case untilCard:
		attention := domain.AttentionType(value)
		switch {
		case !slices.Contains(domain.AllAttentionTypes, attention):
			return Until{}, fmt.Errorf("%w: -until %q: unknown attention type %q", ErrUsage, text, value)
		case attention == domain.AttentionReadyForFinalReview:
			return Until{}, fmt.Errorf("%w: -until %q: the snapshot never lists %s items; wait for the outcome instead",
				ErrUsage, text, attention)
		}
		return Until{kind: kind, attention: attention}, nil
	case untilStageStarted, untilStageFinished:
		stage, stages := domain.StageName(value), startableStages
		if kind == untilStageFinished {
			stages = finishableStages
		}
		if !slices.Contains(stages, stage) {
			return Until{}, fmt.Errorf("%w: -until %q: stage must be one of %v; no other stage records this milestone on the run",
				ErrUsage, text, stages)
		}
		return Until{kind: kind, stage: stage}, nil
	case untilParkEnded:
		if hasValue {
			return Until{}, fmt.Errorf("%w: -until %q: park-ended takes no value", ErrUsage, text)
		}
		return Until{kind: kind}, nil
	}
	return Until{}, fmt.Errorf("%w: -until %q", ErrUsage, text)
}

func (u Until) String() string {
	switch u.kind {
	case untilCard:
		return string(u.kind) + "=" + string(u.attention)
	case untilStageStarted, untilStageFinished:
		return string(u.kind) + "=" + string(u.stage)
	case untilParkEnded:
		return string(u.kind)
	}
	return ""
}

func (u Until) Holds(snapshot observedb.Snapshot) bool {
	switch u.kind {
	case untilCard:
		return slices.ContainsFunc(snapshot.AttentionItems, func(item observedb.AttentionItem) bool {
			return item.Type == u.attention && len(item.RequestedDecision) > 0
		})
	case untilStageStarted:
		return stageMilestone(snapshot, u.stage, domain.MilestoneInvocationStarted)
	case untilStageFinished:
		return stageMilestone(snapshot, u.stage, domain.MilestoneTerminalRecorded)
	case untilParkEnded:
		return slices.ContainsFunc(snapshot.Observation.Milestones, func(m domain.RunMilestone) bool {
			return m.Kind == domain.MilestoneInvocationAdmitted
		})
	}
	return false
}

func stageMilestone(snapshot observedb.Snapshot, stage domain.StageName, kind domain.RunMilestoneKind) bool {
	invocations := map[domain.InvocationID]bool{}
	for _, admission := range snapshot.Admissions {
		if canonical, err := domain.CanonicalStageRole(admission.Stage); err == nil && canonical == stage {
			invocations[admission.InvocationID] = true
		}
	}
	return slices.ContainsFunc(snapshot.Observation.Milestones, func(m domain.RunMilestone) bool {
		return m.Kind == kind && m.InvocationID != nil && invocations[*m.InvocationID]
	})
}

type SnapshotObserver interface {
	ObserveSnapshot(ctx context.Context, runID domain.RunID) (observedb.Snapshot, error)
}

type WaitConfig struct {
	RunID    domain.RunID
	Until    Until
	Timeout  time.Duration
	Interval time.Duration
	Window   time.Duration
}

func Wait(ctx context.Context, src SnapshotObserver, out io.Writer, cfg WaitConfig) error {
	switch {
	case cfg.RunID == "":
		return fmt.Errorf("until: run id: %w", domain.ErrEmptyID)
	case cfg.Timeout <= 0:
		return fmt.Errorf("until: timeout must be positive, got %s", cfg.Timeout)
	}
	interval := cfg.Interval
	if interval <= 0 {
		interval = DefaultInterval
	}
	window := cfg.Window
	if window <= 0 {
		window = domain.DefaultObservationFreshnessWindow
	}
	waitCtx, cancel := context.WithTimeout(ctx, cfg.Timeout)
	defer cancel()

	f := newFollower(out, window)
	started := false
	ended := func(how string, err error) error {
		if lineErr := f.line("until  " + cfg.Until.String() + "  " + how); lineErr != nil {
			return lineErr
		}
		return err
	}
	stopped := func() error {
		if ctx.Err() != nil {
			return ended("interrupted", fmt.Errorf("until %q: %w", cfg.RunID, ctx.Err()))
		}
		return ended("timed out", fmt.Errorf("until %q after %s: %w", cfg.Until, cfg.Timeout, ErrUntilTimeout))
	}
	for {
		snapshot, err := src.ObserveSnapshot(waitCtx, cfg.RunID)
		if err != nil {
			if waitCtx.Err() != nil {
				return stopped()
			}
			return fmt.Errorf("until %q: %w", cfg.RunID, err)
		}
		if !started {
			if err := f.line("run " + identifier(string(cfg.RunID))); err != nil {
				return err
			}
			started = true
		}
		if _, err := f.emit(snapshot.Observation, time.Now().UTC()); err != nil {
			return err
		}
		if cfg.Until.Holds(snapshot) {
			return ended("met", nil)
		}
		select {
		case <-waitCtx.Done():
			return stopped()
		case <-time.After(interval):
		}
	}
}
