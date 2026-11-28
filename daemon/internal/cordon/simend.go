package cordon

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/atomicfile"
)

// How a Simulator run ends (#3630). Once the run-end proof has passed, every
// path that records an end first takes the device step: it shuts down,
// deletes, and shows gone each device that is the run's, and it holds the
// end while any other device that wasn't running before the program started
// is running. The hold has no timeout, because the only thing that could end
// it early is exporting a run whose device may still be writing.

// HoldReason is why a Simulator run's end waits.
type HoldReason string

const (
	// HoldUnreadable means the devices, their processes, or the run's own
	// device records couldn't be read or written.
	HoldUnreadable HoldReason = "unreadable"
	// HoldDeleteFailed means one of the run's own devices, or a process of
	// it, is still there.
	HoldDeleteFailed HoldReason = "delete_failed"
	// HoldRunningDevice means a device that isn't the run's, and wasn't
	// running before its program started, is running.
	HoldRunningDevice HoldReason = "running_device"
)

// AllHoldReasons lists every valid HoldReason; it is the single registration
// point.
var AllHoldReasons = []HoldReason{HoldUnreadable, HoldDeleteFailed, HoldRunningDevice}

func (r HoldReason) valid() bool {
	switch r {
	case HoldUnreadable, HoldDeleteFailed, HoldRunningDevice:
		return true
	default:
		return false
	}
}

// DeviceHold is what holds a Simulator run's end. Devices are identifiers,
// never names, since the run writes those. It is empty when nothing that
// holds the run names its device.
type DeviceHold struct {
	Reason  HoldReason
	Devices []string
}

// maxHeldDevices bounds what a hold names, so its record and its notice stay
// readable; the first ones, stopped, make room for the rest.
const maxHeldDevices = 32

// Valid reports whether h is well formed: a known reason and a bounded list
// of device identifiers. The launcher's client checks what a host sent.
func (h DeviceHold) Valid() bool {
	return h.Reason.valid() && len(h.Devices) <= maxHeldDevices && !slices.ContainsFunc(h.Devices, func(id string) bool {
		return !deviceID.MatchString(id)
	})
}

const holdVersion = "freeside.cordon.simulator-hold/v1"

// holdRecord is ctl/device-hold.json, the one record of a launch that is
// replaced: what holds the end now. Nothing is decided from it.
type holdRecord struct {
	Version string     `json:"version"`
	RunID   string     `json:"run_id"`
	Reason  HoldReason `json:"reason"`
	Devices []string   `json:"devices"`
}

// DeviceHold returns what holds runID's end, or nil when nothing does: the
// run hasn't ended, its end is recorded, or it has no directory.
func (b *Backend) DeviceHold(ctx context.Context, runID string) (*DeviceHold, error) {
	l, err := b.existingRun(ctx, runID)
	if errors.Is(err, ErrNoRun) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if _, err := os.Lstat(l.ended); !errors.Is(err, os.ErrNotExist) {
		// Recorded, so a hold file left beside it holds nothing.
		return nil, err
	}
	var rec holdRecord
	if err := readRecord(l.deviceHold, &rec); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	hold := DeviceHold{Reason: rec.Reason, Devices: rec.Devices}
	if rec.Version != holdVersion || rec.RunID != runID || !hold.Valid() {
		return nil, fmt.Errorf("cordon: the device hold is not %s's", runID)
	}
	return &hold, nil
}

const deviceRecordVersion = "freeside.cordon.simulator-device/v1"

// deviceRecord is <device>.json, written before a device of the run's is
// shut down: that the run owns it, and every process of its tree a step has
// seen, which must be gone before the run ends. A step that sees more
// rewrites it, so a later step that knows only the records waits for them
// too.
type deviceRecord struct {
	Version   string           `json:"version"`
	RunID     string           `json:"run_id"`
	Device    string           `json:"device"`
	Processes []claimedProcess `json:"processes"`
}

const simulatorEndVersion = "freeside.cordon.simulator-end/v1"

// simulatorEnd is a Simulator run's ended.json, the last record of its
// device step: the devices it deleted, and each device created during the
// run, without the run's prefix, that is stopped and stays. The run may
// have created one of those and left data in it (plan §5.7).
type simulatorEnd struct {
	Version string   `json:"version"`
	RunID   string   `json:"run_id"`
	Deleted []string `json:"deleted"`
	Left    []string `json:"left"`
}

// deviceEnd is one run's device step. base decides which devices it may
// touch, so the supervisor gives it the one it took, which nothing of the
// run could have rewritten, and recovery the record of it.
type deviceEnd struct {
	sim   simulatorHost
	l     layout
	runID string
	base  simBaseline
	// tracked holds each deleted device's processes as this step saw them,
	// over the ones its record names.
	tracked map[string][]claimedProcess
	// said gets why a step couldn't read or write, once for as long as it
	// stays the same, and may be nil.
	said     func(error)
	lastSaid string
}

// simulatorPollInterval paces the checks of a held end.
const simulatorPollInterval = 5 * time.Second

// await takes the device step until nothing holds the run's end, and shows
// what does meanwhile. Only ctx's end stops it short.
func (d *deviceEnd) await(ctx context.Context) error {
	var shown *DeviceHold
	for {
		hold, err := d.pass(ctx)
		if hold == nil && err == nil {
			// Stale once the end is recorded, so a failed removal is nothing.
			_ = os.Remove(d.l.deviceHold)
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			d.say(err)
			hold = &DeviceHold{Reason: HoldUnreadable, Devices: []string{}}
		}
		if shown == nil || shown.Reason != hold.Reason || !slices.Equal(shown.Devices, hold.Devices) {
			if err := replaceRecord(d.l.deviceHold, holdRecord{
				Version: holdVersion, RunID: d.runID, Reason: hold.Reason, Devices: hold.Devices,
			}); err != nil {
				// Retried at the next check: a hold that can't be shown still holds.
				d.say(err)
				shown = nil
			} else {
				shown = hold
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(simulatorPollInterval):
		}
	}
}

func (d *deviceEnd) say(err error) {
	if d.said != nil && err.Error() != d.lastSaid {
		d.lastSaid = err.Error()
		d.said(err)
	}
}

// pass takes the device step once. It returns nil once the step's end
// record is written, which makes every later step on the run a no-op, and
// otherwise what holds the end, or why that can't be told.
func (d *deviceEnd) pass(ctx context.Context) (*DeviceHold, error) {
	done, err := d.recorded()
	if err != nil || done {
		return nil, err
	}
	// The processes are read here too, so a step that can't read them runs
	// no command.
	devices, _, err := d.read(ctx)
	if err != nil {
		return nil, err
	}
	for _, dev := range devices {
		if d.owned(dev) {
			if err := d.remove(ctx, dev); err != nil {
				return nil, err
			}
		}
	}
	// Whatever the commands said, what is there now decides.
	devices, procs, err := d.read(ctx)
	if err != nil {
		return nil, err
	}
	deleted, err := d.deviceRecords()
	if err != nil {
		return nil, err
	}
	failed, lingering := d.remaining(devices, procs, deleted)
	running, unnamed := d.newlyRunning(devices, procs, failed)
	switch {
	case len(failed) > 0:
		return heldBy(HoldDeleteFailed, append(failed, running...)), nil
	case len(running) > 0 || unnamed:
		return heldBy(HoldRunningDevice, running), nil
	case lingering:
		return heldBy(HoldDeleteFailed, nil), nil
	}
	end := simulatorEnd{Version: simulatorEndVersion, RunID: d.runID, Deleted: slices.Sorted(maps.Keys(deleted)), Left: []string{}}
	if end.Deleted == nil {
		end.Deleted = []string{}
	}
	for _, dev := range devices {
		if !d.existed(dev.id) {
			end.Left = append(end.Left, dev.id)
		}
	}
	return nil, writeRecordUpTo(d.l.simulatorEnd, end, maxSimulatorRecordBytes)
}

func heldBy(reason HoldReason, devices []string) *DeviceHold {
	slices.Sort(devices)
	devices = slices.Compact(devices)
	return &DeviceHold{Reason: reason, Devices: append([]string{}, devices[:min(len(devices), maxHeldDevices)]...)}
}

// recorded reports whether the step's end record exists.
func (d *deviceEnd) recorded() (bool, error) {
	var end simulatorEnd
	err := readRecordUpTo(d.l.simulatorEnd, &end, maxSimulatorRecordBytes)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err == nil && (end.Version != simulatorEndVersion || end.RunID != d.runID) {
		err = fmt.Errorf("cordon: the device end is not %s's", d.runID)
	}
	return err == nil, err
}

func (d *deviceEnd) read(ctx context.Context) ([]simDevice, []simProcess, error) {
	devices, err := d.sim.devices(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("cordon: read the devices: %w", err)
	}
	procs, err := d.sim.processes()
	if err != nil {
		return nil, nil, fmt.Errorf("cordon: read the device processes: %w", err)
	}
	return devices, procs, nil
}

// existed reports whether a device was there before the run's program
// started.
func (d *deviceEnd) existed(id string) bool {
	return slices.ContainsFunc(d.base.Devices, func(b baselineDevice) bool { return b.ID == id })
}

// owned reports whether a device is the run's to delete: it wasn't there
// before the program started, and its name starts with the run's prefix.
// Tier A: it is the one gate on a delete, re-checked on a fresh read right
// before each one (remove).
func (d *deviceEnd) owned(dev simDevice) bool {
	return !d.existed(dev.id) && strings.HasPrefix(dev.name, simulatorPrefix(d.runID))
}

// ranBefore reports whether a device was running before the program started,
// in any set.
func (d *deviceEnd) ranBefore(id string) bool {
	return slices.ContainsFunc(d.base.Devices, func(b baselineDevice) bool { return b.ID == id && b.Running }) ||
		slices.ContainsFunc(d.base.Simulators, func(s baselineSimulator) bool { return s.Device != nil && *s.Device == id })
}

// track records an owned device and the processes it has now, read here
// rather than with the device list, since another device's shutdown may have
// taken minutes since. It reads only what is in the device's process tree: a
// process the run moved out of it can't be told from any other of the
// account's, which is what plan §14 accepts of an uncordoned run.
func (d *deviceEnd) track(id string) error {
	procs, err := d.sim.processes()
	if err != nil {
		return fmt.Errorf("cordon: read the device processes: %w", err)
	}
	path := filepath.Join(d.l.simulator, id+".json")
	rec, err := d.deviceRecord(id)
	recorded := err == nil
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	known := len(rec.Processes)
	for _, p := range slices.Concat(d.tracked[id], processTree(procs, id)) {
		if !slices.Contains(rec.Processes, p) {
			rec.Processes = append(rec.Processes, p)
		}
	}
	d.tracked[id] = rec.Processes
	if recorded && len(rec.Processes) == known {
		return nil
	}
	return replaceRecordUpTo(path, deviceRecord{
		Version: deviceRecordVersion, RunID: d.runID, Device: id, Processes: append([]claimedProcess{}, rec.Processes...),
	}, maxSimulatorRecordBytes)
}

// deviceRecord reads a device's record. A missing one's error matches
// os.ErrNotExist.
func (d *deviceEnd) deviceRecord(id string) (deviceRecord, error) {
	var rec deviceRecord
	if err := readRecordUpTo(filepath.Join(d.l.simulator, id+".json"), &rec, maxSimulatorRecordBytes); err != nil {
		return deviceRecord{}, err
	}
	if rec.Version != deviceRecordVersion || rec.RunID != d.runID || rec.Device != id {
		return deviceRecord{}, fmt.Errorf("cordon: the record of device %s is not %s's", id, d.runID)
	}
	return rec, nil
}

// remove records an owned device, shuts it down, and deletes it, each by its
// identifier. A command that failed isn't an error: what the caller reads
// next decides.
func (d *deviceEnd) remove(ctx context.Context, dev simDevice) error {
	if err := d.track(dev.id); err != nil {
		return err
	}
	if dev.running {
		if err := d.sim.shutdown(ctx, dev.id); err != nil {
			d.say(err)
		}
	}
	now, err := d.sim.devices(ctx)
	if err != nil {
		return fmt.Errorf("cordon: read the devices before a delete: %w", err)
	}
	for _, again := range now {
		if again.id == dev.id && d.owned(again) && !again.running {
			if err := d.sim.delete(ctx, dev.id); err != nil {
				d.say(err)
			}
		}
	}
	return nil
}

// deviceRecords reads the processes of each device the step has begun to
// delete, in this process or an earlier one.
func (d *deviceEnd) deviceRecords() (map[string][]claimedProcess, error) {
	entries, err := os.ReadDir(d.l.simulator)
	if err != nil {
		return nil, fmt.Errorf("cordon: read the device records: %w", err)
	}
	records := map[string][]claimedProcess{}
	for _, e := range entries {
		id, ok := strings.CutSuffix(e.Name(), ".json")
		if !ok || !deviceID.MatchString(id) {
			continue
		}
		rec, err := d.deviceRecord(id)
		if err != nil {
			return nil, err
		}
		records[id] = append(rec.Processes, d.tracked[id]...)
	}
	return records, nil
}

// remaining lists the run's own devices that aren't shown gone: still
// listed, or with a process of their tree alive. lingering reports a helper
// that started during the run and may be a deleted device's: it names no
// device, so it counts only while no device from before the run, which may
// own it, is running.
func (d *deviceEnd) remaining(devices []simDevice, procs []simProcess, deleted map[string][]claimedProcess) (failed []string, lingering bool) {
	ranBefore := false
	for _, dev := range devices {
		if _, begun := deleted[dev.id]; begun || d.owned(dev) {
			failed = append(failed, dev.id)
		}
		ranBefore = ranBefore || (dev.running && d.ranBefore(dev.id))
	}
	for id, tree := range deleted {
		if slices.ContainsFunc(procs, func(p simProcess) bool {
			return (p.name == launchdSim && p.device == id) || slices.Contains(tree, p.claimed())
		}) {
			failed = append(failed, id)
		}
	}
	for _, p := range procs {
		ranBefore = ranBefore || (p.name == launchdSim && (d.simulatorBefore(p) || d.ranBefore(p.device)))
	}
	lingering = len(deleted) > 0 && !ranBefore && slices.ContainsFunc(procs, func(p simProcess) bool {
		return slices.Contains(deviceHelpers, p.name) && !slices.Contains(d.base.Helpers, p.claimed())
	})
	return failed, lingering
}

// newlyRunning lists each device, beside those in failed, that is running
// now and wasn't before the program started, whether simctl lists it or only
// its launchd_sim shows it. unnamed reports a new launchd_sim whose device
// can't be told.
func (d *deviceEnd) newlyRunning(devices []simDevice, procs []simProcess, failed []string) (running []string, unnamed bool) {
	for _, dev := range devices {
		if dev.running && !d.ranBefore(dev.id) && !slices.Contains(failed, dev.id) {
			running = append(running, dev.id)
		}
	}
	for _, p := range procs {
		switch {
		case p.name != launchdSim || d.simulatorBefore(p) || slices.Contains(failed, p.device):
		case p.device == "":
			unnamed = true
		case !d.ranBefore(p.device):
			running = append(running, p.device)
		}
	}
	return running, unnamed
}

// simulatorBefore reports whether p is a launchd_sim the baseline saw.
func (d *deviceEnd) simulatorBefore(p simProcess) bool {
	return slices.ContainsFunc(d.base.Simulators, func(s baselineSimulator) bool { return s.claimedProcess == p.claimed() })
}

// recoveredDeviceEnd is runID's device step from its baseline record, or nil
// when it has none, which means its program never started.
func (b *Backend) recoveredDeviceEnd(l layout, runID string) (*deviceEnd, error) {
	base, err := readBaseline(l.baseline, runID)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &deviceEnd{sim: b.newSimulator(simctlEnv(b.cfg)), l: l, runID: runID, base: base, tracked: map[string][]claimedProcess{}}, nil
}

// endDevices takes a run's device step for recovery, waiting while something
// holds it, until ctx ends or Detach runs.
func (b *Backend) endDevices(ctx context.Context, d *deviceEnd) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		select {
		case <-b.detached:
			cancel()
		case <-ctx.Done():
		}
	}()
	err := d.await(ctx)
	if err != nil && b.attached() != nil {
		return fmt.Errorf("%w: %s stays held", ErrDetached, d.runID)
	}
	return err
}

// readHeld reads the end a supervisor was about to record when it began its
// run's device step, or nil when there is none.
func readHeld(l layout, runID string) (*endRecord, error) {
	var rec endRecord
	if err := readRecord(l.held, &rec); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	if rec.Version != endRecordVersion || rec.RunID != runID || !rec.EndedBy.valid() {
		return nil, fmt.Errorf("cordon: the held end is not %s's", runID)
	}
	return &rec, nil
}

// replaceRecord writes rec over what path holds.
func replaceRecord(path string, rec any) error { return replaceRecordUpTo(path, rec, maxRecordBytes) }

// replaceRecordUpTo is replaceRecord with a limit of its own.
func replaceRecordUpTo(path string, rec any, limit int) error {
	body, err := encodeRecord(path, rec, limit)
	if err != nil {
		return err
	}
	if err := atomicfile.WriteFile(path, body, 0o600); err != nil {
		return fmt.Errorf("cordon: write %s: %w", path, err)
	}
	return nil
}
