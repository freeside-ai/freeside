package ward

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/execfixture"
)

func runtimeCLIClaimsArgvFixture(t *testing.T, stdout string) (*CLIRuntime, func() [][]string) {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, "container-fixture")
	log := filepath.Join(dir, "argv.log")
	script := "#!/bin/sh\n" +
		"for a in \"$@\"; do printf '%s\\n' \"$a\" >> '" + log + "'; done\n" +
		"printf '\\n' >> '" + log + "'\n" +
		"printf '%s' '" + stdout + "'\n"
	execfixture.Write(t, bin, []byte(script), 0o700)
	calls := func() [][]string {
		data, err := os.ReadFile(log) //nolint:gosec // test-owned fixture log
		if err != nil {
			t.Fatal(err)
		}
		var out [][]string
		for _, call := range strings.Split(strings.TrimSuffix(string(data), "\n\n"), "\n\n") {
			out = append(out, strings.Split(call, "\n"))
		}
		return out
	}
	return NewCLIRuntime(bin), calls
}

func TestCLIRuntimeCreatesOnlyInternalNetworksSoTheyStayHostOnly(t *testing.T) {
	t.Parallel()
	rt, calls := runtimeCLIClaimsArgvFixture(t, "")
	if err := rt.CreateNetwork(t.Context(), "freeside-net", nil); err != nil {
		t.Fatal(err)
	}
	got := calls()[0]
	if want := []string{"network", "create", "--internal", "freeside-net"}; !slices.Equal(got, want) {
		t.Fatalf("argv = %q, want %q", got, want)
	}
}

func TestCLIRuntimeListsStoppedContainersTooBecauseAbsenceProofsNeedThem(t *testing.T) {
	t.Parallel()
	rt, calls := runtimeCLIClaimsArgvFixture(t, "[]")
	if _, err := rt.ListContainers(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := calls()[0]; !slices.Contains(got, "--all") {
		t.Fatalf("argv = %q, want --all so stopped containers are listed", got)
	}
}

func TestCLIRuntimeCreateContainerCarriesTheReservationLabelBeforeTheImage(t *testing.T) {
	t.Parallel()
	rt, calls := runtimeCLIClaimsArgvFixture(t, "")
	spec := ContainerSpec{Name: "probe", Image: "img", NetworkDisabled: true, Size: testContainerSize}
	ctx := WithLaunchReservation(t.Context(), "reservation-1")
	if err := rt.CreateContainer(ctx, spec); err != nil {
		t.Fatal(err)
	}
	if err := rt.CreateContainer(t.Context(), spec); err != nil {
		t.Fatal(err)
	}
	reserved, plain := calls()[0], calls()[1]
	label := ReservationLabel + "=reservation-1"
	if !slices.Equal(reserved[:5], []string{"create", "--name", "probe", "--label", label}) {
		t.Fatalf("reserved argv = %q, want the reservation label right after create --name", reserved)
	}
	if slices.Index(reserved, label) > slices.Index(reserved, "--") {
		t.Fatalf("reserved argv = %q, want the label before the option terminator", reserved)
	}
	if slices.ContainsFunc(plain, func(a string) bool { return strings.HasPrefix(a, ReservationLabel+"=") }) {
		t.Fatalf("unreserved argv = %q carries a reservation label", plain)
	}
}

func TestCLIRuntimeCopyAndBootLogWithholdStderrBecauseItCanNameHostLayout(t *testing.T) {
	t.Parallel()
	bin := filepath.Join(t.TempDir(), "container-fixture")
	const leaked = "host-layout-SECRET"
	execfixture.Write(t, bin, []byte("#!/bin/sh\nprintf '"+leaked+"\\n' >&2\nexit 7\n"), 0o700)
	rt := NewCLIRuntime(bin)
	ctx := context.Background()
	for name, call := range map[string]func() error{
		"copy":     func() error { return rt.CopyIntoContainer(ctx, "seeder", "/seeds/checkout", "/seed") },
		"boot log": func() error { _, err := rt.BootLog(ctx, "writer"); return err },
	} {
		err := call()
		if err == nil {
			t.Fatalf("%s returned nil, want exit error", name)
		}
		if strings.Contains(err.Error(), leaked) {
			t.Errorf("%s error folded runtime stderr: %v", name, err)
		}
		if !strings.Contains(err.Error(), "exit status 7") {
			t.Errorf("%s error lost the safe exit status: %v", name, err)
		}
	}
}

func TestCopyArgsRefusalsNameTheArgumentButNeverItsValue(t *testing.T) {
	t.Parallel()
	const layout = "owner-private-layout"
	for _, tc := range []struct{ id, hostDir, targetDir string }{
		{"seeder", "/" + layout + ":x", "/seed"},
		{"seeder", "-" + layout, "/seed"},
		{"seeder", "/" + layout + "/../x", "/seed"},
		{"seeder", "/seeds", "/" + layout + "/../x"},
	} {
		_, err := copyArgs(tc.id, tc.hostDir, tc.targetDir)
		if err == nil {
			t.Fatalf("copyArgs(%q, %q, %q) accepted", tc.id, tc.hostDir, tc.targetDir)
		}
		if strings.Contains(err.Error(), layout) {
			t.Errorf("refusal echoes the argument's value: %v", err)
		}
		if !strings.Contains(err.Error(), "directory") {
			t.Errorf("refusal %v does not name which argument was wrong", err)
		}
	}
}

func TestRuntimeJSONDuplicateKeysFoldLikeEncodingJSONSoAKeyCannotHideBehindAUnicodeFold(t *testing.T) {
	t.Parallel()
	out := `[{"id":"c","configuration":{"id":"c","ssh":false,"ſsh":true}}]`
	if _, err := decodeInspect([]byte(out), "c"); err == nil {
		t.Fatal("decodeInspect accepted ssh and its simple-fold twin as distinct keys")
	}
}

func TestDecodeInspectRefusesTwoReportsForOneID(t *testing.T) {
	t.Parallel()
	one := `{"id":"c","configuration":{"id":"c"},"status":{"state":"stopped"}}`
	if _, err := decodeInspect([]byte("["+one+","+one+"]"), "c"); err == nil {
		t.Fatal("decodeInspect trusted two reports for one id")
	}
}

func TestExecReadPastItsCapFailsWithTheCapErrorNotAWriteError(t *testing.T) {
	t.Parallel()
	bin := filepath.Join(t.TempDir(), "container-fixture")
	execfixture.Write(t, bin, []byte("#!/bin/sh\nhead -c 65536 /dev/zero\nexit 0\n"), 0o700)
	_, err := NewCLIRuntime(bin).ExecRead(context.Background(), "writer", []string{"true"}, 16)
	if err == nil || err.Error() != "container exec: stdout exceeded the 16-byte cap" {
		t.Fatalf("ExecRead past its cap = %v, want only the cap refusal after the process ran to its end", err)
	}
}

func TestStartAttachedHandsStderrToTheCallerAndNeverFoldsItIntoTheError(t *testing.T) {
	t.Parallel()
	bin := filepath.Join(t.TempDir(), "container-fixture")
	const guest = "guest-stderr-SECRET"
	execfixture.Write(t, bin, []byte("#!/bin/sh\nprintf '"+guest+"' >&2\nkill -KILL $$\n"), 0o700)
	var stderr strings.Builder
	_, err := NewCLIRuntime(bin).StartAttached(t.Context(), "guest", nil, nil, &stderr)
	if err == nil {
		t.Fatal("StartAttached of a killed CLI returned a status")
	}
	if strings.Contains(err.Error(), guest) {
		t.Errorf("error folded the caller's stderr stream: %v", err)
	}
	if stderr.String() != guest {
		t.Errorf("caller's stderr = %q, want %q", stderr.String(), guest)
	}
}

func TestDecodeInspectKeepsAnUnknownStateVerbatimSoVerificationRejectsIt(t *testing.T) {
	t.Parallel()
	out := `[{"id":"c","configuration":{"id":"c"},"status":{"state":"paused"}}]`
	rep, err := decodeInspect([]byte(out), "c")
	if err != nil {
		t.Fatal(err)
	}
	if rep.State != ContainerState("paused") || rep.State.valid() {
		t.Fatalf("State = %q, want the unknown state carried verbatim and invalid", rep.State)
	}
}
