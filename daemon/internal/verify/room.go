package verify

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

type StepResult struct {
	ExitCode  int
	Output    []byte
	Truncated bool
}

type Room interface {
	Run(ctx context.Context, workdir string, argv []string) (StepResult, error)
}

type Placement struct {
	IsolationClass  domain.RunnerBackendClass
	ExecutionHostID domain.ExecutionHostID
}

type PlacedRoom interface {
	Room
	Placement() Placement
}

func (p Placement) valid() bool {
	return slices.Contains(domain.AllRunnerBackendClasses, p.IsolationClass) && p.ExecutionHostID != ""
}

type EnvRoom interface {
	Room
	RunEnv(ctx context.Context, workdir string, argv, env []string) (StepResult, error)
}

type LanedRoom interface {
	PlacedRoom
	Lanes() int
	Settle(ctx context.Context) error
	RunCommand(ctx context.Context, ordinal int, workdir string, argv []string) (StepResult, error)
}

type BaseRoom interface {
	PlacedRoom
	RunBaseCommand(ctx context.Context, ordinal int, baseSHA, workdir string, argv []string) (StepResult, error)
}

func CheckRoomEnv(env []string, fixed ...string) error {
	seen := make(map[string]bool, len(env))
	for _, entry := range env {
		key, value, ok := strings.Cut(entry, "=")
		if !ok || !envKeyPattern.MatchString(key) {
			return fmt.Errorf("room environment entry %q is not KEY=VALUE: %w", entry, ErrInvalidOptions)
		}
		if strings.ContainsAny(value, "\x00\r\n") {
			return fmt.Errorf("room environment value for %s carries NUL, CR, or LF: %w", key, ErrInvalidOptions)
		}
		if slices.Contains(fixed, key) {
			return fmt.Errorf("room environment entry would replace the room's own %s: %w", key, ErrInvalidOptions)
		}
		if seen[key] {
			return fmt.Errorf("room environment names %s twice: %w", key, ErrInvalidOptions)
		}
		seen[key] = true
	}
	return nil
}

var envKeyPattern = regexp.MustCompile(`^[A-Z_][A-Z0-9_]*$`)
