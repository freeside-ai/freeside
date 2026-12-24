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

type HoldReason string

const (
	HoldUnreadable    HoldReason = "unreadable"
	HoldDeleteFailed  HoldReason = "delete_failed"
	HoldRunningDevice HoldReason = "running_device"
)

var AllHoldReasons = []HoldReason{HoldUnreadable, HoldDeleteFailed, HoldRunningDevice}

func (r HoldReason) valid() bool {
	switch r {
	case HoldUnreadable, HoldDeleteFailed, HoldRunningDevice:
		return true
	default:
		return false
	}
}

type DeviceHold struct {
	Reason  HoldReason
	Devices []string
}

const maxHeldDevices = 32

func (h DeviceHold) Valid() bool {
	return h.Reason.valid() && len(h.Devices) <= maxHeldDevices && !slices.ContainsFunc(h.Devices, func(id string) bool {
		return !deviceID.MatchString(id)
	})
}

const holdVersion = "freeside.cordon.simulator-hold/v1"

type holdRecord struct {
	Version string     `json:"version"`
	RunID   string     `json:"run_id"`
	Reason  HoldReason `json:"reason"`
	Devices []string   `json:"devices"`
}

func (b *Backend) DeviceHold(ctx context.Context, runID string) (*DeviceHold, error) {
	l, err := b.existingRun(ctx, runID)
	if errors.Is(err, ErrNoRun) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if _, err := os.Lstat(l.ended); !errors.Is(err, os.ErrNotExist) {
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
	if _, ok := acceptsRecordVersion(simulatorHoldFormatName, rec.Version); !ok || rec.RunID != runID || !hold.Valid() {
		return nil, fmt.Errorf("cordon: the device hold is not %s's", runID)
	}
	return &hold, nil
}

const deviceRecordVersion = "freeside.cordon.simulator-device/v1"

type deviceRecord struct {
	Version   string           `json:"version"`
	RunID     string           `json:"run_id"`
	Device    string           `json:"device"`
	Processes []claimedProcess `json:"processes"`
}

const simulatorEndVersion = "freeside.cordon.simulator-end/v1"

type simulatorEnd struct {
	Version string   `json:"version"`
	RunID   string   `json:"run_id"`
	Deleted []string `json:"deleted"`
	Left    []string `json:"left"`
}

type deviceEnd struct {
	sim      simulatorHost
	l        layout
	runID    string
	base     simBaseline
	tracked  map[string][]claimedProcess
	said     func(error)
	lastSaid string
}

const simulatorPollInterval = 5 * time.Second

func (d *deviceEnd) await(ctx context.Context) error {
	var shown *DeviceHold
	for {
		hold, err := d.pass(ctx)
		if hold == nil && err == nil {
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

func (d *deviceEnd) pass(ctx context.Context) (*DeviceHold, error) {
	done, err := d.recorded()
	if err != nil || done {
		return nil, err
	}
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

func (d *deviceEnd) recorded() (bool, error) {
	var end simulatorEnd
	err := readRecordUpTo(d.l.simulatorEnd, &end, maxSimulatorRecordBytes)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err == nil {
		if _, ok := acceptsRecordVersion(simulatorEndFormatName, end.Version); !ok || end.RunID != d.runID {
			err = fmt.Errorf("cordon: the device end is not %s's", d.runID)
		}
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

func (d *deviceEnd) existed(id string) bool {
	return slices.ContainsFunc(d.base.Devices, func(b baselineDevice) bool { return b.ID == id })
}

func (d *deviceEnd) owned(dev simDevice) bool {
	return !d.existed(dev.id) && strings.HasPrefix(dev.name, simulatorPrefix(d.runID))
}

func (d *deviceEnd) ranBefore(id string) bool {
	return slices.ContainsFunc(d.base.Devices, func(b baselineDevice) bool { return b.ID == id && b.Running }) ||
		slices.ContainsFunc(d.base.Simulators, func(s baselineSimulator) bool { return s.Device != nil && *s.Device == id })
}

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

func (d *deviceEnd) deviceRecord(id string) (deviceRecord, error) {
	var rec deviceRecord
	if err := readRecordUpTo(filepath.Join(d.l.simulator, id+".json"), &rec, maxSimulatorRecordBytes); err != nil {
		return deviceRecord{}, err
	}
	if _, ok := acceptsRecordVersion(simulatorDeviceFormatName, rec.Version); !ok || rec.RunID != d.runID || rec.Device != id {
		return deviceRecord{}, fmt.Errorf("cordon: the record of device %s is not %s's", id, d.runID)
	}
	return rec, nil
}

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

func (d *deviceEnd) simulatorBefore(p simProcess) bool {
	return slices.ContainsFunc(d.base.Simulators, func(s baselineSimulator) bool { return s.claimedProcess == p.claimed() })
}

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

func readHeld(l layout, runID string) (*endRecord, error) {
	var rec endRecord
	if err := readRecord(l.held, &rec); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	if _, ok := acceptsRecordVersion(endFormatName, rec.Version); !ok || rec.RunID != runID || !rec.EndedBy.valid() {
		return nil, fmt.Errorf("cordon: the held end is not %s's", runID)
	}
	return &rec, nil
}

func replaceRecord(path string, rec any) error { return replaceRecordUpTo(path, rec, maxRecordBytes) }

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
