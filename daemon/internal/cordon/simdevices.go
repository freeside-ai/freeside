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

func simulatorPrefix(runID string) string {
	sum := sha256.Sum256([]byte(runID))
	return "freeside-" + hex.EncodeToString(sum[:8]) + "-"
}

type simulatorRequest struct {
	Prefix string   `json:"prefix"`
	Env    []string `json:"env"`
}

func simctlEnv(cfg Config) []string {
	return []string{"HOME=" + cfg.Home, "PATH=/usr/bin:/bin:/usr/sbin:/sbin"}
}

type simDevice struct {
	id, name string
	running  bool
}

type simProcess struct {
	pid, ppid int
	start     int64
	name      string
	device    string
}

func (p simProcess) claimed() claimedProcess { return claimedProcess{PID: p.pid, Start: p.start} }

const launchdSim = "launchd_sim"

var deviceHelpers = []string{"CoreSimulatorBri", "SimRenderServer", "SimMetalHost"}

type simulatorHost interface {
	devices(ctx context.Context) ([]simDevice, error)
	processes() ([]simProcess, error)
	shutdown(ctx context.Context, device string) error
	delete(ctx context.Context, device string) error
}

type systemSimulator struct{ env []string }

func newSimulatorHost(env []string) simulatorHost { return systemSimulator{env: env} }

const (
	simctlTimeout   = 2 * time.Minute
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

func (s systemSimulator) onDevice(ctx context.Context, command, device string) error {
	if !deviceID.MatchString(device) {
		return fmt.Errorf("simctl %s: %q is no device identifier", command, device)
	}
	_, err := s.simctl(ctx, command, device)
	return err
}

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

var deviceID = regexp.MustCompile(`^[0-9A-F]{8}(-[0-9A-F]{4}){3}-[0-9A-F]{12}$`)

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

type simBaseline struct {
	Version    string              `json:"version"`
	RunID      string              `json:"run_id"`
	Devices    []baselineDevice    `json:"devices"`
	Simulators []baselineSimulator `json:"simulators"`
	Helpers    []claimedProcess    `json:"helpers"`
}

type baselineDevice struct {
	ID      string `json:"id"`
	Running bool   `json:"running"`
}

type baselineSimulator struct {
	claimedProcess
	Device *string `json:"device"`
}

func simulatorRecords(runsRoot, runID string) string {
	return filepath.Join(runsRoot, ".simulator-devices", runID)
}

const maxSimulatorRecordBytes = 1 << 20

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

func readBaseline(path, runID string) (simBaseline, error) {
	var base simBaseline
	if err := readRecordUpTo(path, &base, maxSimulatorRecordBytes); err != nil {
		return simBaseline{}, err
	}
	if _, ok := acceptsRecordVersion(simulatorBaselineFormatName, base.Version); !ok || base.RunID != runID {
		return simBaseline{}, fmt.Errorf("cordon: the device baseline is not %s's", runID)
	}
	return base, nil
}
