package verify

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
)

type BaseOutcome string

const (
	BaseOutcomePassed  BaseOutcome = "passed"
	BaseOutcomeFailed  BaseOutcome = "failed"
	BaseOutcomeMissing BaseOutcome = "missing"
)

var AllBaseOutcomes = []BaseOutcome{BaseOutcomePassed, BaseOutcomeFailed, BaseOutcomeMissing}

func (o BaseOutcome) Valid() bool {
	switch o {
	case BaseOutcomePassed, BaseOutcomeFailed, BaseOutcomeMissing:
		return true
	default:
		return false
	}
}

type BaseComparison struct {
	Ordinal       int
	Argv          []string
	BaseSHA       string
	Placement     Placement
	Outcome       BaseOutcome
	ExitCode      int
	MissingReason string
}

func (c BaseComparison) Command() string { return renderArgv(c.Argv) }

func compareWithBase(
	ctx context.Context, g *gitRunner, opts Options, recipe Recipe, steps []Step, scratch string,
) (*BaseComparison, error) {
	ordinal := len(steps) - 1
	command := recipe.Commands[ordinal]
	room, ok := opts.Rooms[command.Class].(BaseRoom)
	if !ok || steps[ordinal].ExitCode <= 0 {
		return nil, nil
	}
	comparison := BaseComparison{
		Ordinal: ordinal, Argv: slices.Clone(command.Argv), BaseSHA: opts.BaseSHA, Placement: room.Placement(),
	}
	result, err := runOnBase(ctx, g, opts, room, ordinal, command.Argv, scratch)
	if ended := err == nil && result.ExitCode >= 0; !ended && ctx.Err() != nil {
		return nil, fmt.Errorf("compare recipe command %q with the base: %w", command.Argv[0], ctx.Err())
	}
	switch {
	case err != nil:
		comparison.Outcome, comparison.MissingReason = BaseOutcomeMissing, err.Error()
	case result.ExitCode < 0:
		comparison.Outcome, comparison.MissingReason = BaseOutcomeMissing, "the command ended without an exit status"
	case result.ExitCode == 0:
		comparison.Outcome = BaseOutcomePassed
	default:
		comparison.Outcome, comparison.ExitCode = BaseOutcomeFailed, result.ExitCode
	}
	return &comparison, nil
}

func runOnBase(
	ctx context.Context, g *gitRunner, opts Options, room BaseRoom, ordinal int, argv []string, scratch string,
) (StepResult, error) {
	workspace := filepath.Join(scratch, fmt.Sprintf("base-workspace-%d", ordinal))
	defer func() { _ = RemoveScratch(workspace) }()
	if err := g.materialize(ctx, opts.BaseSHA, workspace); err != nil {
		return StepResult{}, err
	}
	return runStep(ctx, opts.Policy.CommandTimeout, func(ctx context.Context) (StepResult, error) {
		return room.RunBaseCommand(ctx, ordinal, opts.BaseSHA, workspace, argv)
	})
}
