package cordon

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/procbound"
)

// A Simulator launch's devices (#3630). CoreSimulator creates and runs a
// device as the account, outside every launch's sandbox, so the run-end
// proof can't find it. What the launch owns is settled by two facts the
// launch can't rewrite: which devices existed before its program started
// (the baseline), and the prefix it was told to start each of its devices'
// names with. A device that is in the baseline, or whose name lacks the
// prefix, is never shut down or deleted.

// simulatorPrefix is what runID's program starts the name of every device
// it creates with. Its length is fixed and its digest is the run's own, so
// no run's prefix starts another's.
func simulatorPrefix(runID string) string {
	sum := sha256.Sum256([]byte(runID))
	return "freeside-" + hex.EncodeToString(sum[:8]) + "-"
}

// simulatorRequest is the supervisor request's Simulator part: what the
// supervisor, whose own environment is empty, reads and ends the run's
// devices with.
type simulatorRequest struct {
	// Prefix is the run's device-name prefix (simulatorPrefix).
	Prefix string `json:"prefix"`
	// Env is simctl's whole environment.
	Env []string `json:"env"`
}

// simctlEnv is simctl's whole environment. The developer directory is the
// one xcode-select names, as the launch's is: an inherited DEVELOPER_DIR
// would read another Xcode's simctl.
func simctlEnv(cfg Config) []string {
	return []string{"HOME=" + cfg.Home, "PATH=/usr/bin:/bin:/usr/sbin:/sbin"}
}

// simDevice is one device as `simctl list` names it, or as the baseline
// records it. Its name is the run's to write, so it is only ever compared.
type simDevice struct {
	id, name string
	// running is false only for a device simctl reports shut down: one
	// booting, shutting down, or in a state this code doesn't know still
	// has, or may have, processes.
	running bool
}

// simProcess is one live process of the account.
type simProcess struct {
	pid, ppid int
	start     int64
	// name is the kernel's name for the process, cut to 16 bytes.
	name string
	// device is the device a launchd_sim runs, or empty when the process
	// is no launchd_sim or its arguments name no device.
	device string
}

func (p simProcess) claimed() claimedProcess { return claimedProcess{PID: p.pid, Start: p.start} }

// launchdSim is a device's first process: every other process of the
// device's own tree descends from it.
const launchdSim = "launchd_sim"

// deviceHelpers are CoreSimulator's per-device helpers that run outside the
// device's process tree and name no device in their arguments, cut as the
// kernel cuts a process name. Two CoreSimulator services outlive every
// device and aren't listed: CoreSimulatorService and SimulatorTrampoline
// belong to the account's CoreSimulator and not to a device.
var deviceHelpers = []string{"CoreSimulatorBri", "SimRenderServer", "SimMetalHost"}

// simulatorHost is what a Simulator launch's baseline and end ask of the
// host. A read either answers for every device and process or fails.
type simulatorHost interface {
	// devices lists the account's default device set.
	devices(ctx context.Context) ([]simDevice, error)
	// processes lists the account's live processes, which is how a device in
	// another set, such as XCTest's clones, is seen.
	processes() ([]simProcess, error)
	// shutdown and delete act on one device of the default set, named by its
	// identifier.
	shutdown(ctx context.Context, device string) error
	delete(ctx context.Context, device string) error
}

// systemSimulator asks simctl and the kernel.
type systemSimulator struct{ env []string }

func newSimulatorHost(env []string) simulatorHost { return systemSimulator{env: env} }

const (
	// simctlTimeout bounds one simctl command.
	simctlTimeout = 2 * time.Minute
	// maxSimctlOutput bounds a listing; a real one is some tens of KiB.
	maxSimctlOutput = 8 << 20
)

func (s systemSimulator) devices(ctx context.Context) ([]simDevice, error) {
	out, err := s.simctl(ctx, "list", "-j", "devices")
	if err != nil {
		return nil, err
	}
	return parseDevices(out)
}

func (s systemSimulator) shutdown(ctx context.Context, device string) error {
	return s.onDevice(ctx, "shutdown", device)
}

func (s systemSimulator) delete(ctx context.Context, device string) error {
	return s.onDevice(ctx, "delete", device)
}

// onDevice runs one command on one device. simctl also takes words that name
// many devices ("all", "booted", "unavailable") and device names, so it
// refuses anything but an identifier.
func (s systemSimulator) onDevice(ctx context.Context, command, device string) error {
	if !deviceID.MatchString(device) {
		return fmt.Errorf("simctl %s: %q is no device identifier", command, device)
	}
	_, err := s.simctl(ctx, command, device)
	return err
}

// simctl runs one simctl command. xcrun looks simctl up afresh, since its
// lookup cache is a file the account can write.
func (s systemSimulator) simctl(ctx context.Context, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, simctlTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, xcrunPath, append([]string{"--no-cache", "simctl"}, args...)...) //nolint:gosec // G204: a fixed listing, or a command naming one device identifier (deviceID)
	cmd.Env = s.env
	var out boundedOutput
	stderr := procbound.NewTailBuffer(maxSaid)
	cmd.Stdout, cmd.Stderr = &out, stderr
	if err := procbound.Run(cmd, 0); err != nil {
		return nil, fmt.Errorf("simctl %s: %w: %s", args[0], err, bytes.TrimSpace(stderr.Bytes()))
	}
	if out.over {
		return nil, fmt.Errorf("simctl %s wrote more than %d bytes", args[0], maxSimctlOutput)
	}
	return out.buf.Bytes(), nil
}

// boundedOutput keeps at most maxSimctlOutput bytes and notes that there
// were more.
type boundedOutput struct {
	buf  bytes.Buffer
	over bool
}

func (b *boundedOutput) Write(p []byte) (int, error) {
	if b.over = b.over || b.buf.Len()+len(p) > maxSimctlOutput; !b.over {
		_, _ = b.buf.Write(p)
	}
	return len(p), nil
}

// deviceID matches a device identifier as simctl prints it. Only a string
// it matches ever reaches a simctl command.
var deviceID = regexp.MustCompile(`^[0-9A-F]{8}(-[0-9A-F]{4}){3}-[0-9A-F]{12}$`)

// parseDevices reads `simctl list -j devices`. It refuses a listing with no
// device map, and any device whose identifier is malformed or repeated or
// whose state is empty, because a device it dropped would read as gone.
func parseDevices(out []byte) ([]simDevice, error) {
	var list struct {
		Devices map[string][]struct {
			UDID  string `json:"udid"`
			Name  string `json:"name"`
			State string `json:"state"`
		} `json:"devices"`
	}
	if err := json.Unmarshal(out, &list); err != nil {
		return nil, fmt.Errorf("simctl list devices: %w", err)
	}
	if list.Devices == nil {
		return nil, errors.New("simctl list devices: the listing names no device map")
	}
	var devices []simDevice
	seen := map[string]bool{}
	for _, inRuntime := range list.Devices {
		for _, d := range inRuntime {
			if !deviceID.MatchString(d.UDID) || d.State == "" {
				return nil, fmt.Errorf("simctl list devices: a device has identifier %q and state %q", d.UDID, d.State)
			}
			if seen[d.UDID] {
				return nil, fmt.Errorf("simctl list devices: device %s is listed twice", d.UDID)
			}
			seen[d.UDID] = true
			devices = append(devices, simDevice{id: d.UDID, name: d.Name, running: d.State != "Shutdown"})
		}
	}
	slices.SortFunc(devices, func(a, b simDevice) int { return strings.Compare(a.id, b.id) })
	return devices, nil
}

// processTree is a device's launchd_sim and every descendant of it.
func processTree(procs []simProcess, device string) []claimedProcess {
	var tree []claimedProcess
	var pids []int
	for _, p := range procs {
		if p.name == launchdSim && p.device == device {
			tree, pids = append(tree, p.claimed()), append(pids, p.pid)
		}
	}
	for i := 0; i < len(pids); i++ {
		for _, p := range procs {
			if p.ppid == pids[i] && !slices.Contains(pids, p.pid) {
				tree, pids = append(tree, p.claimed()), append(pids, p.pid)
			}
		}
	}
	return tree
}

const baselineVersion = "freeside.cordon.simulator-baseline/v1"

// simBaseline is a Simulator run's baseline.json: what existed before its
// program started. The supervisor decides from the one it took; recovery
// reads this one.
type simBaseline struct {
	Version string `json:"version"`
	RunID   string `json:"run_id"`
	// Devices is every device in the account's default set.
	Devices []baselineDevice `json:"devices"`
	// Simulators is every launchd_sim that ran, in any set, and Helpers
	// every device helper.
	Simulators []baselineSimulator `json:"simulators"`
	Helpers    []claimedProcess    `json:"helpers"`
}

type baselineDevice struct {
	ID      string `json:"id"`
	Running bool   `json:"running"`
}

type baselineSimulator struct {
	claimedProcess
	// Device is null when the process's arguments named none.
	Device *string `json:"device"`
}

// simulatorRecords is the directory of a run's device records. It is beside
// the runs rather than in the run's own directory, so the records outlive
// it (ReleaseFinished), under the runs root, which no launch can read or
// write. A run ID starts with an alphanumeric, so no run's directory takes
// the name.
func simulatorRecords(runsRoot, runID string) string {
	return filepath.Join(runsRoot, ".simulator-devices", runID)
}

// maxSimulatorRecordBytes bounds a device record; a device takes about a
// hundred bytes.
const maxSimulatorRecordBytes = 1 << 20

// takeBaseline reads what runID's program will find.
func takeBaseline(ctx context.Context, sim simulatorHost, runID string) (simBaseline, error) {
	devices, err := sim.devices(ctx)
	if err != nil {
		return simBaseline{}, fmt.Errorf("cordon: read the devices before the run: %w", err)
	}
	procs, err := sim.processes()
	if err != nil {
		return simBaseline{}, fmt.Errorf("cordon: read the device processes before the run: %w", err)
	}
	base := simBaseline{
		Version: baselineVersion, RunID: runID,
		Devices: []baselineDevice{}, Simulators: []baselineSimulator{}, Helpers: []claimedProcess{},
	}
	for _, d := range devices {
		base.Devices = append(base.Devices, baselineDevice{ID: d.id, Running: d.running})
	}
	for _, p := range procs {
		switch {
		case p.name == launchdSim:
			s := baselineSimulator{claimedProcess: p.claimed()}
			if p.device != "" {
				s.Device = &p.device
			}
			base.Simulators = append(base.Simulators, s)
		case slices.Contains(deviceHelpers, p.name):
			base.Helpers = append(base.Helpers, p.claimed())
		}
	}
	return base, nil
}

// readBaseline reads runID's baseline record. A missing one's error matches
// os.ErrNotExist.
func readBaseline(path, runID string) (simBaseline, error) {
	var base simBaseline
	if err := readRecordUpTo(path, &base, maxSimulatorRecordBytes); err != nil {
		return simBaseline{}, err
	}
	if base.Version != baselineVersion || base.RunID != runID {
		return simBaseline{}, fmt.Errorf("cordon: the device baseline is not %s's", runID)
	}
	return base, nil
}
