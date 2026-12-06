package cordon

import (
	"encoding/binary"
	"os"
	"os/exec"
	"slices"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// TestProcessesReadsThisProcess reads the kernel's real list.
func TestProcessesReadsThisProcess(t *testing.T) {
	t.Parallel()
	procs, err := systemSimulator{}.processes()
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(procs, func(p simProcess) bool {
		return p.pid == os.Getpid() && p.ppid == os.Getppid() && p.start > 0 && p.name != "" && p.device == ""
	}) {
		t.Fatalf("the list of %d processes doesn't hold this one", len(procs))
	}
	args, err := processArgs(os.Getpid())
	if err != nil || !slices.Equal(args, os.Args) {
		t.Fatalf("processArgs = %q, %v; want %q", args, err, os.Args)
	}
}

func TestProcessesLeavesOutAZombie(t *testing.T) {
	t.Parallel()
	cmd := exec.Command("/usr/bin/true")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Wait() }()
	pid := cmd.Process.Pid
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		k, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
		if err == nil && int(k.Proc.P_pid) == pid && k.Proc.P_stat == zombieState {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("process %d never became a zombie: %v", pid, err)
		}
	}
	procs, err := systemSimulator{}.processes()
	if err != nil {
		t.Fatal(err)
	}
	if slices.ContainsFunc(procs, func(p simProcess) bool { return p.pid == pid }) {
		t.Fatalf("processes() lists the zombie %d", pid)
	}
}

func TestParseProcessArgs(t *testing.T) {
	t.Parallel()
	area := func(argc uint32, rest string) []byte {
		return append(binary.NativeEndian.AppendUint32(nil, argc), rest...)
	}
	got, err := parseProcessArgs(area(2, "/sbin/launchd_sim\x00\x00\x00launchd_sim\x00/plist\x00HOME=/x\x00"))
	if err != nil || !slices.Equal(got, []string{"launchd_sim", "/plist"}) {
		t.Fatalf("parseProcessArgs = %q, %v", got, err)
	}
	for name, buf := range map[string][]byte{
		"short":        {1, 0},
		"no path":      area(1, "abc"),
		"cut argument": area(2, "/x\x00a\x00b"),
	} {
		if got, err := parseProcessArgs(buf); err == nil {
			t.Errorf("%s: parseProcessArgs = %q, want it refused", name, got)
		}
	}
}

func TestSimulatorDevice(t *testing.T) {
	t.Parallel()
	plist := func(set, id string) string {
		return "/Users/x/Library/Developer/" + set + "/" + id + "/data/var/run/launchd_bootstrap.plist"
	}
	for _, row := range []struct {
		name string
		args []string
		want string
	}{
		{"the default set", []string{"launchd_sim", plist("CoreSimulator/Devices", madeOne)}, madeOne},
		{"XCTest's clones", []string{"launchd_sim", plist("XCTestDevices", madeTwo)}, madeTwo},
		{"lower case", []string{"launchd_sim", plist("CoreSimulator/Devices", "0000000a-0000-0000-0000-00000000000b")}, "0000000A-0000-0000-0000-00000000000B"},
		{"no device", []string{"launchd_sim"}, ""},
		{"two devices", []string{plist("a", madeOne), plist("a", madeTwo)}, ""},
	} {
		if got := simulatorDevice(row.args); got != row.want {
			t.Errorf("%s: simulatorDevice = %q, want %q", row.name, got, row.want)
		}
	}
}
