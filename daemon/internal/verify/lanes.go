package verify

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"

	"github.com/freeside-ai/freeside/daemon/internal/procbound"
)

const maxLanes = 2

func recipeLanes(rooms map[ExecutionClass]Room, recipe Recipe, skips []*NotApplicableProof) int {
	var shared LanedRoom
	for i, cmd := range recipe.Commands {
		if skips[i] != nil {
			continue
		}
		room, ok := rooms[cmd.Class].(LanedRoom)
		if !ok || cmd.History || (shared != nil && room != shared) {
			return 1
		}
		shared = room
	}
	if shared == nil {
		return 1
	}
	return min(max(shared.Lanes(), 1), maxLanes)
}

type preparedCommand struct {
	ordinal   int
	step      Step
	room      Room
	workspace string
	cacheDir  string
	run       func(context.Context) (StepResult, error)
}

type roomReturn struct {
	command preparedCommand
	result  StepResult
	err     error
}

type commandEnd struct {
	step   Step
	result StepResult
	err    error
}

func (e commandEnd) failed() bool { return e.err != nil || e.step.ExitCode != 0 }

type recipeRun struct {
	git     *gitRunner
	opts    Options
	recipe  Recipe
	skips   []*NotApplicableProof
	history *history
	scratch string

	returns      chan roomReturn
	running      map[int]context.CancelFunc
	ended        map[int]commandEnd
	firstFailure int
	recorded     int
	steps        []Step
	transcript   *procbound.TailBuffer
}

func runRecipe(
	ctx context.Context, g *gitRunner, opts Options, recipe Recipe, skips []*NotApplicableProof,
	hist *history, scratch string,
) ([]Step, *procbound.TailBuffer, Outcome, error) {
	lanes := recipeLanes(opts.Rooms, recipe, skips)
	r := &recipeRun{
		git: g, opts: opts, recipe: recipe, skips: skips, history: hist, scratch: scratch,
		returns:      make(chan roomReturn, lanes),
		running:      make(map[int]context.CancelFunc, lanes),
		ended:        make(map[int]commandEnd, len(recipe.Commands)),
		firstFailure: len(recipe.Commands),
		steps:        make([]Step, 0, len(recipe.Commands)),
		transcript:   procbound.NewTailBuffer(opts.Policy.MaxTranscriptBytes),
	}
	r.startCommands(ctx, lanes)
	for len(r.running) > 0 {
		r.collect(<-r.returns)
	}
	r.recordInOrder()
	if !r.hasFailure() {
		return r.steps, r.transcript, OutcomePassed, nil
	}
	if err := r.ended[r.firstFailure].err; err != nil {
		return nil, nil, "", err
	}
	return r.steps, r.transcript, OutcomeFailed, nil
}

func (r *recipeRun) startCommands(ctx context.Context, lanes int) {
	for ordinal, cmd := range r.recipe.Commands {
		if r.skips[ordinal] != nil {
			continue
		}
		for len(r.running) == lanes {
			r.collect(<-r.returns)
		}
		r.collectReturned()
		if r.hasFailure() {
			return
		}
		if r.opts.Progress != nil {
			r.opts.Progress(StepProgress{
				Ordinal: ordinal, StepCount: len(r.recipe.Commands), Argv: slices.Clone(cmd.Argv),
			})
		}
		command, err := r.prepare(ctx, ordinal)
		if err != nil {
			r.end(ordinal, commandEnd{err: err})
			return
		}
		r.collectReturned()
		if r.hasFailure() {
			return
		}
		r.start(ctx, command)
	}
}

func (r *recipeRun) hasFailure() bool { return r.firstFailure < len(r.recipe.Commands) }

func (r *recipeRun) prepare(ctx context.Context, ordinal int) (preparedCommand, error) {
	cmd := r.recipe.Commands[ordinal]
	room := r.opts.Rooms[cmd.Class]
	workspace := filepath.Join(r.scratch, fmt.Sprintf("workspace-%d", ordinal))
	cacheDir := buildCacheDir(r.scratch, ordinal)
	command := preparedCommand{
		ordinal: ordinal, room: room, workspace: workspace, cacheDir: cacheDir,
		step: Step{Argv: cmd.Argv, Room: cmd.Class, History: cmd.History},
		run:  func(ctx context.Context) (StepResult, error) { return room.Run(ctx, workspace, cmd.Argv) },
	}
	if err := r.git.materialize(ctx, r.opts.treeSHA(), workspace); err != nil {
		return preparedCommand{}, err
	}
	if laned, ok := room.(LanedRoom); ok {
		if err := r.settle(ctx, laned); err != nil {
			return preparedCommand{}, fmt.Errorf("recipe command %q: %w", cmd.Argv[0], err)
		}
		command.run = func(ctx context.Context) (StepResult, error) {
			return laned.RunCommand(ctx, ordinal, workspace, cmd.Argv)
		}
	}
	var env []string
	if cmd.History {
		if err := r.history.install(workspace); err != nil {
			return preparedCommand{}, err
		}
		env = r.history.env
		envRoom := room.(EnvRoom)
		command.run = func(ctx context.Context) (StepResult, error) {
			return envRoom.RunEnv(ctx, workspace, cmd.Argv, env)
		}
	}
	if cacheRoom, ok := room.(BuildCacheRoom); ok {
		cache, err := seedBuildCache(ctx, r.opts, cacheDir)
		if err != nil {
			return preparedCommand{}, err
		}
		if command.step.BuildCache = &cache; !cache.Cold {
			command.run = func(ctx context.Context) (StepResult, error) {
				return cacheRoom.RunWithBuildCache(ctx, workspace, cacheDir, cmd.Argv, env)
			}
		}
	}
	return command, nil
}

func (r *recipeRun) settle(ctx context.Context, room LanedRoom) error {
	ctx, cancel := context.WithTimeout(ctx, r.opts.Policy.CommandTimeout)
	defer cancel()
	return room.Settle(ctx)
}

func (r *recipeRun) start(ctx context.Context, command preparedCommand) {
	laneCtx, cancel := context.WithCancel(ctx)
	r.running[command.ordinal] = cancel
	go func() {
		result, err := runStep(laneCtx, r.opts.Policy.CommandTimeout, command.run)
		r.returns <- roomReturn{command: command, result: result, err: err}
	}()
}

func (r *recipeRun) collectReturned() {
	for {
		select {
		case returned := <-r.returns:
			r.collect(returned)
		default:
			return
		}
	}
}

func (r *recipeRun) collect(returned roomReturn) {
	command := returned.command
	r.running[command.ordinal]()
	delete(r.running, command.ordinal)
	r.end(command.ordinal, returned.end())
	_ = RemoveScratch(command.workspace)
	_ = RemoveScratch(command.cacheDir)
}

func (r roomReturn) end() commandEnd {
	step := r.command.step
	if r.err != nil {
		return commandEnd{err: fmt.Errorf("recipe command %q: %w", step.Argv[0], r.err)}
	}
	step.ExitCode, step.OutputTruncated = r.result.ExitCode, r.result.Truncated
	if placed, ok := r.command.room.(PlacedRoom); ok {
		placement := placed.Placement()
		if !placement.valid() {
			return commandEnd{err: fmt.Errorf("recipe command %q ran in a room with placement %+v: %w",
				step.Argv[0], placement, ErrInvalidOptions)}
		}
		step.IsolationClass, step.ExecutionHostID = placement.IsolationClass, placement.ExecutionHostID
	}
	return commandEnd{step: step, result: r.result}
}

func (r *recipeRun) end(ordinal int, end commandEnd) {
	r.ended[ordinal] = end
	if end.failed() && ordinal < r.firstFailure {
		r.firstFailure = ordinal
		for later, cancel := range r.running {
			if later > ordinal {
				cancel()
			}
		}
	}
	r.recordInOrder()
}

func (r *recipeRun) recordInOrder() {
	for ; r.recorded < len(r.recipe.Commands) && r.recorded <= r.firstFailure; r.recorded++ {
		cmd := r.recipe.Commands[r.recorded]
		if skip := r.skips[r.recorded]; skip != nil {
			r.steps = append(r.steps, Step{Argv: cmd.Argv, Room: cmd.Class, NotApplicable: skip})
			writeTranscriptSkip(r.transcript, cmd.Argv)
			continue
		}
		end, ok := r.ended[r.recorded]
		if !ok || end.err != nil {
			return
		}
		r.steps = append(r.steps, end.step)
		writeTranscriptStep(r.transcript, cmd.Argv, end.result)
		delete(r.ended, r.recorded)
	}
}
