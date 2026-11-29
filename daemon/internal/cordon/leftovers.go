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

// What is left on a host the operator declared lost (#2167; plan §5.7, Host
// states). The daemon ended that host's attempts without asking it, so it
// gives the host no launch until this report names nothing. The report
// changes nothing on the host: it ends no process and deletes no device.

// Leftovers is what is left on a host of the runs this account's launches
// made. Every entry is an identifier, never a device's name, since a run
// writes those.
type Leftovers struct {
	// Runs are the runs that are, or may yet be, alive.
	Runs []string
	// Marked are the Simulator devices a run marked as its own that exist, or
	// that a run began to delete and whose processes are alive.
	Marked []string
	// Running are the devices that aren't a run's own, started running after
	// its program did, and still run. A run whose device step is done has
	// none: its step waited for them.
	Running []string
	// Complete is whether everything was read. A report that isn't complete
	// is never empty, whatever it names.
	Complete bool
}

// maxLeftovers bounds each list. What it cuts off is named once something
// before it is gone, and a report it cut names something.
const maxLeftovers = maxHeldDevices

// Empty reports whether everything was read and nothing is left.
func (l Leftovers) Empty() bool {
	return l.Complete && len(l.Runs)+len(l.Marked)+len(l.Running) == 0
}

// Valid reports whether l is well formed: bounded lists of run and device
// identifiers. The launcher's client checks what a host sent.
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

// Leftovers reads what is left on this host. Beside anything it can't read
// it returns an error and a report that isn't complete, which still names
// what it could read: a live run must be named for the daemon to cancel it,
// and one bad record, or a device process that run just started, would
// otherwise hide it. A run it can't read counts as alive. The conformance
// suite's own probe launches aren't reported.
//
// Tier A: a lost host gets launches again on an empty report alone, so a
// path that skips a live run or device here lets a second writer start
// beside the first.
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

// runIDsIn lists the run identifiers that name a directory in dir, none when
// dir doesn't exist.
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

// mayBeAlive reports whether anything of runID is alive or may yet start:
//
//   - A run with an end record isn't: the run-end proof passed.
//   - One recovery claimed never started.
//   - One nothing claimed may yet be started, unless its cancellation is
//     recorded, which a supervisor reads after its claim and then runs no
//     program. The cancellation is read before the claim, so a claim that
//     comes between the two finds it.
//   - One whose supervisor is alive is.
//   - One whose supervisor is gone is alive while any process runs under its
//     rules.
func (b *Backend) mayBeAlive(ctx context.Context, runID string, host hostProcesses) (bool, error) {
	l, err := b.existingRun(ctx, runID)
	if errors.Is(err, ErrNoRun) {
		return false, nil // released since the listing, so it had ended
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
	// The supervisor records the end as its last step, so one that has just
	// exited may have left a record since the read above. The run had ended
	// then, and this finds no process of it.
	c, target, err := b.proofCanary(l, host)
	if err != nil {
		return false, err
	}
	defer c.close()
	return memberAlive(ctx, host, target, b.cfg.EndProofTimeout)
}

// memberAlive reports whether a process other than target's canary runs
// under target's rules. Like endLaunch, it trusts a pass that finds no such
// process only when it found the canary and every listed process was settled
// and still there after its query. Unlike endLaunch, it ends nothing.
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

// leftDevices reads Leftovers' Marked and Running over every run that
// recorded a device baseline. Those records outlive the runs' directories,
// so a run already released still counts. It reads the devices only when
// there is such a run, since a host may have no Simulator.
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
			// The step waited out everything else. What runs now and didn't
			// before this run is whoever used the host since.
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

// Bounded is l with each list sorted, its repeats dropped, and cut to the
// bound. No list is nil.
func (l Leftovers) Bounded() Leftovers {
	bound := func(ids []string) []string {
		ids = slices.Compact(slices.Sorted(slices.Values(ids)))
		return append([]string{}, ids[:min(len(ids), maxLeftovers)]...)
	}
	return Leftovers{Runs: bound(l.Runs), Marked: bound(l.Marked), Running: bound(l.Running), Complete: l.Complete}
}
