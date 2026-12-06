package cordon

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"
)

var ErrRunEndUnproven = errors.New("cordon: no live process from the launch is unproven")

type proofTarget struct {
	tag     string
	control string
	canary  int
}

type hostProcess struct {
	pid     int
	start   int64
	settled bool
}

type hostProcesses interface {
	live() ([]hostProcess, error)
	member(pid int, target proofTarget) (bool, error)
	same(p hostProcess) (bool, error)
	kill(pid int) error
	lookup(pid int) (p hostProcess, found bool, _ error)
	terminate(pid int) error
}

const proofPollInterval = 10 * time.Millisecond

func endLaunch(ctx context.Context, host hostProcesses, target proofTarget, timeout time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if err := targetFilesPresent(target); err != nil {
		return err
	}
	isMember, err := host.member(target.canary, target)
	if err != nil {
		return fmt.Errorf("%w: query the canary %d: %w", ErrRunEndUnproven, target.canary, err)
	}
	if !isMember {
		return fmt.Errorf("%w: the canary %d does not read as a member", ErrRunEndUnproven, target.canary)
	}
	self := os.Getpid()
	for {
		found, unresolved, err := killMembers(host, target, self)
		if err != nil {
			return err
		}
		if err := targetFilesPresent(target); err != nil {
			return err
		}
		if found == 0 && unresolved == 0 {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("%w: the last pass found %d member(s) and %d process(es) gone before their query: %w",
				ErrRunEndUnproven, found, unresolved, ctx.Err())
		case <-time.After(proofPollInterval):
		}
	}
}

func killMembers(host hostProcesses, target proofTarget, self int) (found, unresolved int, _ error) {
	unresolved, err := eachMember(host, target, self, func(p hostProcess) error {
		found++
		if err := host.kill(p.pid); err != nil {
			return fmt.Errorf("%w: kill %d: %w", ErrRunEndUnproven, p.pid, err)
		}
		return nil
	})
	if err != nil {
		return 0, 0, err
	}
	return found, unresolved, nil
}

func eachMember(host hostProcesses, target proofTarget, self int, do func(hostProcess) error) (unresolved int, _ error) {
	procs, err := host.live()
	if err != nil {
		return 0, fmt.Errorf("%w: list processes: %w", ErrRunEndUnproven, err)
	}
	for _, p := range procs {
		if p.pid <= 1 || p.pid == self {
			continue
		}
		if !p.settled {
			unresolved++
			continue
		}
		isMember, err := host.member(p.pid, target)
		if err != nil {
			return 0, fmt.Errorf("%w: query %d: %w", ErrRunEndUnproven, p.pid, err)
		}
		same, err := host.same(p)
		if err != nil {
			return 0, fmt.Errorf("%w: recheck %d: %w", ErrRunEndUnproven, p.pid, err)
		}
		if !same {
			unresolved++
			continue
		}
		if !isMember {
			continue
		}
		if err := do(p); err != nil {
			return 0, err
		}
	}
	return unresolved, nil
}

func targetFilesPresent(target proofTarget) error {
	for _, path := range []string{target.tag, target.control} {
		if _, err := os.Lstat(path); err != nil {
			return fmt.Errorf("%w: proof file: %w", ErrRunEndUnproven, err)
		}
	}
	return nil
}
