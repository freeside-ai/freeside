package cordon

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

type Leftovers struct {
	Runs     []string
	Marked   []string
	Running  []string
	Complete bool
}

const maxLeftovers = maxHeldDevices

func (l Leftovers) Empty() bool {
	return l.Complete && len(l.Runs)+len(l.Marked)+len(l.Running) == 0
}

func (l Leftovers) Valid() bool {
	if len(l.Runs) > maxLeftovers || len(l.Marked) > maxLeftovers || len(l.Running) > maxLeftovers {
		return false
	}
	for _, id := range l.Runs {
		if !plainRunID(id) {
			return false
		}
	}
	for _, id := range slices.Concat(l.Marked, l.Running) {
		if !deviceID.MatchString(id) {
			return false
		}
	}
	return true
}

func (b *Backend) Leftovers(ctx context.Context) (Leftovers, error) {
	host, err := b.newHost()
	if err != nil {
		return Leftovers{}, err
	}
	var left Leftovers
	ids, err := runIDsIn(b.cfg.RunsRoot)
	if err != nil {
		return Leftovers{}, err
	}
	var unread []error
	for _, id := range ids {
		if strings.HasPrefix(id, probeRunPrefix) {
			continue
		}
		alive, err := b.mayBeAlive(ctx, id, host)
		if err != nil {
			unread = append(unread, fmt.Errorf("cordon: read whether %s is alive: %w", id, err))
		}
		if alive || err != nil {
			left.Runs = append(left.Runs, id)
		}
	}
	if left.Marked, left.Running, err = b.leftDevices(ctx); err != nil {
		unread = append(unread, err)
	}
	left.Complete = len(unread) == 0
	return left.Bounded(), errors.Join(unread...)
}

func runIDsIn(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("cordon: list %s: %w", dir, err)
	}
	var ids []string
	for _, e := range entries {
		if e.IsDir() && plainRunID(e.Name()) {
			ids = append(ids, e.Name())
		}
	}
	return ids, nil
}

func (b *Backend) mayBeAlive(ctx context.Context, runID string, host hostProcesses) (bool, error) {
	l, err := b.existingRun(ctx, runID)
	if errors.Is(err, ErrNoRun) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if _, err := readEndRecord(l, runID); !errors.Is(err, ErrNoEndRecord) {
		return false, err
	}
	canceled, err := cancellationRequested(l, runID)
	if err != nil {
		return false, err
	}
	claim, err := readClaim(l, runID)
	if errors.Is(err, os.ErrNotExist) {
		return !canceled, nil
	}
	if err != nil || claim.Supervisor == nil {
		return false, err
	}
	alive, err := host.same(claim.Supervisor.hostProcess())
	if err != nil || alive {
		return alive, err
	}
	c, target, err := b.proofCanary(l, host)
	if err != nil {
		return false, err
	}
	defer c.close()
	return memberAlive(ctx, host, target, b.cfg.EndProofTimeout)
}

func memberAlive(ctx context.Context, host hostProcesses, target proofTarget, timeout time.Duration) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	self := os.Getpid()
	for {
		if err := targetFilesPresent(target); err != nil {
			return false, err
		}
		canary, others := false, false
		unresolved, err := eachMember(host, target, self, func(p hostProcess) error {
			if p.pid == target.canary {
				canary = true
			} else {
				others = true
			}
			return nil
		})
		if err != nil {
			return false, err
		}
		if err := targetFilesPresent(target); err != nil {
			return false, err
		}
		switch {
		case others:
			return true, nil
		case unresolved == 0 && !canary:
			return false, fmt.Errorf("%w: the canary %d does not read as a member", ErrRunEndUnproven, target.canary)
		case unresolved == 0:
			return false, nil
		}
		select {
		case <-ctx.Done():
			return false, fmt.Errorf("%w: the last pass found %d process(es) gone before their query: %w",
				ErrRunEndUnproven, unresolved, ctx.Err())
		case <-time.After(proofPollInterval):
		}
	}
}

func (b *Backend) leftDevices(ctx context.Context) (marked, running []string, _ error) {
	ids, err := runIDsIn(filepath.Dir(simulatorRecords(b.cfg.RunsRoot, "any")))
	if err != nil {
		return nil, nil, err
	}
	var steps []*deviceEnd
	for _, id := range ids {
		step, err := b.recoveredDeviceEnd(layoutFor(b.cfg.RunsRoot, id), id)
		if err != nil {
			return nil, nil, err
		}
		if step != nil {
			steps = append(steps, step)
		}
	}
	if len(steps) == 0 {
		return nil, nil, nil
	}
	devices, procs, err := steps[0].read(ctx)
	if err != nil {
		return nil, nil, err
	}
	var unnamedIn []error
	for _, step := range steps {
		done, err := step.recorded()
		if err != nil {
			return nil, nil, err
		}
		if done {
			for _, dev := range devices {
				if step.owned(dev) {
					marked = append(marked, dev.id)
				}
			}
			continue
		}
		deleted, err := step.deviceRecords()
		if err != nil {
			return nil, nil, err
		}
		failed, lingering := step.remaining(devices, procs, deleted)
		newly, unnamed := step.newlyRunning(devices, procs, failed)
		if lingering || unnamed {
			unnamedIn = append(unnamedIn, fmt.Errorf("cordon: a device process that started during %s names no device", step.runID))
		}
		marked, running = append(marked, failed...), append(running, newly...)
	}
	return marked, running, errors.Join(unnamedIn...)
}

func (l Leftovers) Bounded() Leftovers {
	bound := func(ids []string) []string {
		ids = slices.Compact(slices.Sorted(slices.Values(ids)))
		return append([]string{}, ids[:min(len(ids), maxLeftovers)]...)
	}
	return Leftovers{Runs: bound(l.Runs), Marked: bound(l.Marked), Running: bound(l.Running), Complete: l.Complete}
}
