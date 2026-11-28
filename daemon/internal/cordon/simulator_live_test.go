//go:build darwin && cgo

package cordon

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

// simulatorLiveScript is what the launch runs: it builds an app, boots a
// device with the run's prefix, and takes a screenshot of the app in it.
// Its arguments are a device type and a runtime.
const simulatorLiveScript = `set -eu
echo building
app="$TMPDIR/Live.app"
mkdir "$app"
cat > "$TMPDIR/main.swift" <<'SWIFT'
import UIKit
final class Delegate: UIResponder, UIApplicationDelegate {
    var window: UIWindow?
    func application(_ app: UIApplication,
                     didFinishLaunchingWithOptions options: [UIApplication.LaunchOptionsKey: Any]?) -> Bool {
        let window = UIWindow(frame: UIScreen.main.bounds)
        window.rootViewController = UIViewController()
        window.rootViewController?.view.backgroundColor = .systemTeal
        window.makeKeyAndVisible()
        self.window = window
        return true
    }
}
UIApplicationMain(CommandLine.argc, CommandLine.unsafeArgv, nil, NSStringFromClass(Delegate.self))
SWIFT
xcrun --sdk iphonesimulator swiftc -module-cache-path "$TMPDIR/modules" \
  -target "$(uname -m)-apple-ios17.0-simulator" -o "$app/Live" "$TMPDIR/main.swift"
cat > "$app/Info.plist" <<'PLIST'
<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0"><dict>
<key>CFBundleIdentifier</key><string>ai.freeside.simulator-live</string>
<key>CFBundleExecutable</key><string>Live</string>
<key>CFBundlePackageType</key><string>APPL</string>
<key>CFBundleVersion</key><string>1</string>
<key>CFBundleShortVersionString</key><string>1</string>
<key>LSRequiresIPhoneOS</key><true/>
</dict></plist>
PLIST
echo creating
device=$(xcrun simctl create "${FREESIDE_SIMULATOR_DEVICE_PREFIX}live" "$1" "$2")
echo booting "$device"
xcrun simctl bootstatus "$device" -b
echo installing
xcrun simctl install "$device" "$app"
xcrun simctl launch "$device" ai.freeside.simulator-live
xcrun simctl io "$device" screenshot "$TMPDIR/screen.png"
test -s "$TMPDIR/screen.png"
echo captured
`

// TestLiveSimulatorRun runs a whole Simulator launch on a real device: the
// launch leaves its device booted with an app open, and its end deletes that
// device, records it, and leaves every other one as it was. It is for the
// owner to run on an extra host (daemon/README.md). What it removes itself,
// when the launch didn't, is the one device it named.
func TestLiveSimulatorRun(t *testing.T) {
	t.Parallel()
	if os.Getenv("FREESIDE_CORDON_SIMULATOR_LIVE_TEST") != "1" {
		t.Skip("set FREESIDE_CORDON_SIMULATOR_LIVE_TEST=1 to boot a Simulator device in a real launch")
	}
	f := liveFixture(t)
	f.cfg.StallLimit = 15 * time.Minute
	b, err := NewForClass(f.cfg, domain.BackendUncordonedSimulatorHostProcess, moduleSeeder{})
	if err != nil {
		t.Fatal(err)
	}
	id := fmt.Sprintf("simulator-live-%d-%d", os.Getpid(), time.Now().Unix())
	sim := newSimulatorHost(simctlEnv(f.cfg))
	before, err := sim.devices(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { removeLiveDevice(t, sim, simulatorPrefix(id)+"live", before) })

	// Which arguments a launchd_sim has was never measured, so each new one
	// is logged with what the process rule reads from it.
	seen := make(map[int]string)
	stop, watched := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(watched)
		for {
			procs, _ := sim.processes()
			for _, p := range procs {
				if args, err := processArgs(p.pid); p.name == launchdSim && err == nil {
					seen[p.pid] = fmt.Sprintf("device %q, arguments %q", p.device, args)
				}
			}
			select {
			case <-stop:
				return
			case <-time.After(time.Second):
			}
		}
	}()
	device, runtime := liveDeviceType(t, f.cfg)
	req := hostRequest(id, "", "exec", "/bin/sh", "-c", simulatorLiveScript, "live", device, runtime)
	req.Class = domain.BackendUncordonedSimulatorHostProcess
	got, launchErr := b.Launch(t.Context(), req)
	close(stop)
	<-watched
	for pid, what := range seen {
		t.Logf("launchd_sim %d: %s", pid, what)
	}
	if launchErr != nil {
		t.Fatalf("Launch: %v", launchErr)
	}
	transcript, _ := os.ReadFile(got.TranscriptPath)
	if got.ExitCode != 0 || got.EndedBy != EndedByExited || !strings.Contains(string(transcript), "captured") {
		stderr, _ := os.ReadFile(got.StderrPath)
		t.Fatalf("the run ended %s, exit %d:\n%s\n%s", got.EndedBy, got.ExitCode, transcript, stderr)
	}

	after, err := sim.devices(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range after {
		if strings.HasPrefix(d.name, simulatorPrefix(id)) {
			t.Errorf("the run's device %s is still there", d.id)
		}
	}
	for _, d := range before {
		if !slices.ContainsFunc(after, func(a simDevice) bool { return a.id == d.id && a.name == d.name }) {
			t.Errorf("device %s, from before the run, is gone or renamed", d.id)
		}
	}
	var end simulatorEnd
	if err := readRecordUpTo(layoutFor(f.cfg.RunsRoot, id).simulatorEnd, &end, maxSimulatorRecordBytes); err != nil {
		t.Fatal(err)
	}
	if len(end.Deleted) != 1 || !strings.Contains(string(transcript), end.Deleted[0]) {
		t.Errorf("the run's record names %q as deleted, want the one device it made", end.Deleted)
	}
}

// liveDeviceType is an iPhone type the newest usable iOS runtime supports,
// and that runtime.
func liveDeviceType(t *testing.T, cfg Config) (device, runtime string) {
	t.Helper()
	cmd := exec.Command(xcrunPath, "simctl", "list", "-j", "runtimes", "available")
	cmd.Env = simctlEnv(cfg)
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	var list struct {
		Runtimes []struct {
			Identifier           string `json:"identifier"`
			SupportedDeviceTypes []struct {
				Identifier string `json:"identifier"`
			} `json:"supportedDeviceTypes"`
		} `json:"runtimes"`
	}
	if err := json.Unmarshal(out, &list); err != nil {
		t.Fatal(err)
	}
	for _, r := range slices.Backward(list.Runtimes) {
		for _, d := range slices.Backward(r.SupportedDeviceTypes) {
			if strings.Contains(r.Identifier, ".iOS-") && strings.Contains(d.Identifier, ".iPhone-") {
				return d.Identifier, r.Identifier
			}
		}
	}
	t.Fatal("no usable iOS runtime with an iPhone device type is installed")
	return "", ""
}

// removeLiveDevice deletes the device the test named, when its launch's end
// didn't: the one with that exact name that wasn't there before, by its
// identifier.
func removeLiveDevice(t *testing.T, sim simulatorHost, name string, before []simDevice) {
	t.Helper()
	ctx := context.Background()
	devices, err := sim.devices(ctx)
	if err != nil {
		t.Errorf("the live device may remain: %v", err)
		return
	}
	for _, d := range devices {
		if d.name != name || slices.ContainsFunc(before, func(b simDevice) bool { return b.id == d.id }) {
			continue
		}
		t.Errorf("the launch left its device %s; deleting it", d.id)
		_ = sim.shutdown(ctx, d.id)
		if err := sim.delete(ctx, d.id); err != nil {
			t.Errorf("delete %s by hand: %v", d.id, err)
		}
	}
}
