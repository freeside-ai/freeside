package projectimage

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/strayrequest"
	"github.com/freeside-ai/freeside/daemon/internal/verify"
	"github.com/freeside-ai/freeside/daemon/internal/ward"
)

type recordingRunner struct {
	specs []commandSpec
	run   func(commandSpec) (commandOutput, error)
	// builder answers the builder VM's inspection and the builder verbs
	// apart from specs, so a test of what a build runs reads only that.
	builder builderVM
}

// builderVM imitates Apple container's builder VM: absent until started.
type builderVM struct {
	state string
	calls [][]string
}

// answer handles a builder inspection or verb, and reports false for any
// other command.
func (b *builderVM) answer(args []string) (commandOutput, error, bool) {
	switch {
	case slices.Equal(args, []string{"inspect", builderContainerID}):
		b.calls = append(b.calls, args)
		if b.state == "" {
			return commandOutput{bytes: []byte("Error: container not found: " + builderContainerID)},
				errors.New("not found"), true
		}
		report := tidyContainer(builderContainerID, "")
		report.Status.State = b.state
		return containerInspectOutput(report), nil, true
	case len(args) >= 2 && args[0] == "builder":
		b.calls = append(b.calls, args)
		switch args[1] {
		case "start":
			b.state = "running"
		case "stop":
			b.state = "stopped"
		}
		return commandOutput{}, nil, true
	}
	return commandOutput{}, nil, false
}

func (r *recordingRunner) Run(_ context.Context, spec commandSpec) (commandOutput, error) {
	spec.Args = append([]string{}, spec.Args...)
	if output, err, ok := r.builder.answer(spec.Args); ok {
		return output, err
	}
	r.specs = append(r.specs, spec)
	if r.run == nil {
		return commandOutput{}, nil
	}
	return r.run(spec)
}

type managedRunner struct {
	specs      []commandSpec
	containers map[string]string
	deletes    int
	nextID     int
	next       func(context.Context, commandSpec) (commandOutput, error)
}

func (r *managedRunner) Run(ctx context.Context, spec commandSpec) (commandOutput, error) {
	spec.Args = append([]string{}, spec.Args...)
	r.specs = append(r.specs, spec)
	if r.containers == nil {
		r.containers = map[string]string{}
	}
	if len(spec.Args) == 2 && spec.Args[0] == "inspect" {
		token, exists := r.containers[spec.Args[1]]
		if !exists {
			return commandOutput{bytes: []byte("Error: container not found: " + spec.Args[1])},
				errors.New("not found")
		}
		return containerInspectOutput(tidyContainer(spec.Args[1], token)), nil
	}
	if len(spec.Args) >= 1 && (spec.Args[0] == "run" || spec.Args[0] == "create") {
		cidPath, token := managedIdentity(spec.Args)
		if cidPath != "" {
			r.nextID++
			id := fmt.Sprintf("runtime-id-%d", r.nextID)
			if err := os.WriteFile(cidPath, []byte(id+"\n"), 0o600); err != nil {
				return commandOutput{}, err
			}
			r.containers[id] = token
		}
	}
	if len(spec.Args) == 3 && spec.Args[0] == "delete" {
		delete(r.containers, spec.Args[2])
		r.deletes++
		return commandOutput{}, nil
	}
	if r.next == nil {
		return commandOutput{}, nil
	}
	return r.next(ctx, spec)
}

func managedIdentity(args []string) (string, string) {
	var cidPath, token string
	for index := 0; index+1 < len(args); index++ {
		switch args[index] {
		case "--cidfile":
			cidPath = args[index+1]
		case "--label":
			if strings.HasPrefix(args[index+1], ownershipLabel+"=") {
				token = strings.TrimPrefix(args[index+1], ownershipLabel+"=")
			}
		}
	}
	return cidPath, token
}

func tidyContainer(name, token string) containerInspect {
	var report containerInspect
	report.ID = name
	report.Configuration.ID = name
	report.Configuration.Labels = map[string]string{ownershipLabel: token}
	return report
}

func containerInspectOutput(report containerInspect) commandOutput {
	body, _ := json.Marshal([]containerInspect{report})
	return commandOutput{bytes: body}
}

func registryContainer(id, token string, port int) containerInspect {
	report := tidyContainer(id, token)
	report.Configuration.Labels[registryPortLabel] = fmt.Sprint(port)
	report.Configuration.Image.Descriptor.Digest = registryImageDigest
	report.Status.State = "running"
	return report
}

func inspectOutput(digest string) commandOutput {
	return inspectOutputFor("ref", digest)
}

func inspectOutputFor(ref, digest string) commandOutput {
	return commandOutput{bytes: []byte(`[{"configuration":{"name":"` + ref + `","descriptor":{"digest":"` + digest + `"}}}]`)}
}

func taggedRef(specs []commandSpec, localRef string) string {
	for _, spec := range specs {
		if len(spec.Args) == 4 &&
			slices.Equal(spec.Args[:3], []string{"image", "tag", localRef}) {
			return spec.Args[3]
		}
	}
	return ""
}

func TestAppleRunPreservesRecipeArgvWithRuntimeWorkingDirectory(t *testing.T) {
	t.Parallel()
	for _, masked := range []string{"", NPMCachePath, GoModuleCachePath} {
		for _, argv := range [][]string{
			{PreparationPath},
			{"tool", "argument with spaces", "$(opaque)", "*.literal"},
		} {
			t.Run(fmt.Sprintf("masked=%q/%s", masked, argv[0]), func(t *testing.T) {
				testAppleRunVerificationEnvironment(t, masked, argv)
			})
		}
	}
}

func testAppleRunVerificationEnvironment(t *testing.T, masked string, argv []string) {
	t.Helper()
	runner := &managedRunner{next: func(_ context.Context, spec commandSpec) (commandOutput, error) {
		if len(spec.Args) == 0 || spec.Args[0] != "run" {
			return commandOutput{}, nil
		}
		return commandOutput{exited: true}, nil
	}}
	backend := appleBackend{containerPath: "/usr/bin/container", runner: runner}
	if _, err := backend.Run(t.Context(), runSpec{
		ImageRef:  "example.test/image@sha256:" + strings.Repeat("a", 64),
		Workspace: "/host/workspace", Argv: argv, MaskedCache: masked,
	}); err != nil {
		t.Fatal(err)
	}
	if len(runner.specs) != 3 {
		t.Fatalf("runs = %d", len(runner.specs))
	}
	args := runner.specs[0].Args
	wantPrefix := []string{
		"run", "--rm", "--cidfile", args[3], "--label", args[5],
		"--network", "none", "--cpus", "4", "--memory", "2048M",
	}
	if masked != "" {
		wantPrefix = append(wantPrefix, "--tmpfs", masked)
	}
	wantPrefix = append(wantPrefix,
		"--volume", "/host/workspace:/workspace",
		"--workdir", "/workspace",
		"--env", "HOME=/tmp/freeside-home",
		"--env", "LC_ALL=C",
		"--", "example.test/image@sha256:"+strings.Repeat("a", 64),
	)
	if len(args) != len(wantPrefix)+len(argv) ||
		!slices.Equal(args[:len(wantPrefix)], wantPrefix) ||
		!slices.Equal(args[len(wantPrefix):], argv) {
		t.Fatalf("container argv = %q, want fixed wrapper plus exact %q", args, argv)
	}
}

// The size flags are literal, not derived from ward, so a change to the
// verification room's default fails here until the recipe bound documented
// in daemon/README.md is revisited.
func TestAppleRunBoundsAWorkspacelessProofAtTheVerificationRoomSize(t *testing.T) {
	t.Parallel()
	runner := &managedRunner{next: func(_ context.Context, spec commandSpec) (commandOutput, error) {
		if len(spec.Args) == 0 || spec.Args[0] != "run" {
			return commandOutput{}, nil
		}
		return commandOutput{exited: true}, nil
	}}
	backend := appleBackend{containerPath: "/usr/bin/container", runner: runner}
	image := "example.test/image@sha256:" + strings.Repeat("a", 64)
	if _, err := backend.Run(t.Context(), runSpec{ImageRef: image, Argv: []string{"true"}}); err != nil {
		t.Fatal(err)
	}
	args := runner.specs[0].Args
	want := []string{
		"run", "--rm", "--cidfile", args[3], "--label", args[5],
		"--network", "none", "--cpus", "4", "--memory", "2048M",
		"--", image, "true",
	}
	if !slices.Equal(args, want) {
		t.Fatalf("container argv = %q, want %q", args, want)
	}
}

// The builder hands each step's log writer to the backend; the backend must
// give it to the runner, or the step's full output and failing tests are lost.
func TestAppleBuildAndRunForwardTheStepOutputWriter(t *testing.T) {
	t.Parallel()
	build := &recordingRunner{}
	spec := testBuildSpec()
	spec.BuildProxy = "http://192.168.64.1:53536"
	spec.Output = &bytes.Buffer{}
	if err := (appleBackend{containerPath: "container", runner: build, registryLockDir: t.TempDir()}).Build(t.Context(), spec); err != nil {
		t.Fatal(err)
	}
	if len(build.specs) != 1 || build.specs[0].Output != spec.Output {
		t.Fatalf("build runner specs = %+v, want the step's writer", build.specs)
	}

	run := &managedRunner{next: func(_ context.Context, spec commandSpec) (commandOutput, error) {
		return commandOutput{exited: true}, nil
	}}
	output := &bytes.Buffer{}
	if _, err := (appleBackend{containerPath: "container", runner: run}).Run(t.Context(), runSpec{
		ImageRef: "example.test/image@sha256:" + strings.Repeat("a", 64), Argv: []string{"true"}, Output: output,
	}); err != nil {
		t.Fatal(err)
	}
	if run.specs[0].Args[0] != "run" || run.specs[0].Output != output {
		t.Fatalf("run runner spec = %+v, want the step's writer", run.specs[0])
	}
}

func testBuildSpec() buildSpec {
	return buildSpec{
		ContextDir: "/tmp/context", LocalRef: "project:local",
		BaseRef: "base:local", BaseDigest: testBaseDigest,
		Repository: "freeasinbird/gh-imgup", RepositoryID: 1278475858,
		CommitSHA: testCommit, RecipeDigest: domain.Digest("sha256:" + strings.Repeat("c", 64)),
	}
}

func defaultBuildNetwork() ward.NetworkReport {
	return ward.NetworkReport{
		NetworkSummary: ward.NetworkSummary{Name: "default", Mode: ward.NetworkNAT},
		IPv4Gateway:    "192.168.64.1", IPv4Subnet: "192.168.64.0/24",
	}
}

func TestAppleBuildPrefersAnOperatorProxyOverTheManagedOne(t *testing.T) {
	t.Parallel()
	runner := &recordingRunner{}
	backend := appleBackend{
		containerPath: "container", runner: runner, registryLockDir: t.TempDir(),
		inspectNetwork: func(context.Context, string) (ward.NetworkReport, error) {
			t.Error("an operator proxy must not start the managed proxy")
			return ward.NetworkReport{}, nil
		},
	}
	spec := testBuildSpec()
	spec.BuildProxy = "http://192.168.64.1:53536"
	if err := backend.Build(t.Context(), spec); err != nil {
		t.Fatal(err)
	}
	if len(runner.specs) != 1 ||
		!slices.Contains(runner.specs[0].Args, "HTTP_PROXY=http://192.168.64.1:53536") ||
		!slices.Contains(runner.specs[0].Args, "HTTPS_PROXY=http://192.168.64.1:53536") {
		t.Fatalf("build args = %q", runner.specs)
	}
}

//nolint:paralleltest // Serial: it probes whether the proxy's freed ephemeral port still listens; a parallel test's listener can take that port and fail the probe.
func TestAppleBuildRunsBehindAManagedProxyForExactlyTheBuild(t *testing.T) {
	listening := func(port string) bool {
		conn, err := net.Dial("tcp", net.JoinHostPort("127.0.0.1", port)) //nolint:noctx // test dial to a local listener
		if err != nil {
			return false
		}
		_ = conn.Close()
		return true
	}
	var inspected, port string
	runner := &recordingRunner{run: func(spec commandSpec) (commandOutput, error) {
		for _, arg := range spec.Args {
			if value, ok := strings.CutPrefix(arg, "HTTPS_PROXY=http://192.168.64.1:"); ok {
				port = value
			}
		}
		if port == "" || !slices.Contains(spec.Args, "HTTP_PROXY=http://192.168.64.1:"+port) {
			t.Errorf("build args carry no managed proxy on the gateway: %q", spec.Args)
		} else if !listening(port) {
			t.Errorf("managed proxy on port %s is not up while the build runs", port)
		}
		return commandOutput{}, nil
	}}
	backend := appleBackend{
		containerPath: "container", runner: runner, registryLockDir: t.TempDir(),
		inspectNetwork: func(_ context.Context, name string) (ward.NetworkReport, error) {
			inspected = name
			return defaultBuildNetwork(), nil
		},
	}
	if err := backend.Build(t.Context(), testBuildSpec()); err != nil {
		t.Fatal(err)
	}
	if inspected != "default" || len(runner.specs) != 1 {
		t.Fatalf("inspected network %q, ran %d commands", inspected, len(runner.specs))
	}
	if port != "" && listening(port) {
		t.Fatalf("managed proxy on port %s outlived the build", port)
	}
}

func TestAppleBuildFailsClosedWithoutATrustworthyBuildNetwork(t *testing.T) {
	t.Parallel()
	for name, inspect := range map[string]func(context.Context, string) (ward.NetworkReport, error){
		"inspection fails": func(context.Context, string) (ward.NetworkReport, error) {
			return ward.NetworkReport{}, errors.New("runtime unavailable")
		},
		"implausible subnet": func(context.Context, string) (ward.NetworkReport, error) {
			network := defaultBuildNetwork()
			network.IPv4Subnet = "0.0.0.0/0"
			return network, nil
		},
		"a host-only writer network": func(context.Context, string) (ward.NetworkReport, error) {
			network := defaultBuildNetwork()
			network.Name, network.Mode = "freeside-writer-1", ward.NetworkHostOnly
			return network, nil
		},
	} {
		t.Run(name, func(t *testing.T) {
			runner := &recordingRunner{}
			backend := appleBackend{containerPath: "container", runner: runner, registryLockDir: t.TempDir(), inspectNetwork: inspect}
			if err := backend.Build(t.Context(), testBuildSpec()); err == nil {
				t.Fatal("build succeeded without a managed proxy")
			}
			if len(runner.specs) != 0 {
				t.Fatalf("container build ran without a proxy: %q", runner.specs)
			}
		})
	}
}

func TestAppleCheckAllowlistUsesConfiguredContainerPath(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	runner := &managedRunner{}
	var inspectedID string
	backend := appleBackend{
		containerPath: "/opt/apple/bin/container",
		runner:        runner,
		inspectAllowlist: func(_ context.Context, id string) (ward.InspectReport, error) {
			inspectedID = id
			return compliantImageAllowlistReport(id), nil
		},
	}
	if err := backend.CheckAllowlist(t.Context(), "project:local"); err != nil {
		t.Fatal(err)
	}
	if inspectedID != "runtime-id-1" || runner.deletes != 1 {
		t.Fatalf("allowlist inspection/deletes = %q/%d", inspectedID, runner.deletes)
	}
	for _, spec := range runner.specs {
		if spec.Path != "/opt/apple/bin/container" {
			t.Fatalf("allowlist invoked ambient helper %q", spec.Path)
		}
	}
	if len(runner.specs[0].Args) != 10 || !slices.Equal(runner.specs[0].Args, []string{
		"create", "--cidfile", runner.specs[0].Args[2],
		"--label", runner.specs[0].Args[4],
		"--", "project:local", "sh", "-c", "true",
	}) {
		t.Fatalf("allowlist create args = %q", runner.specs[0].Args)
	}
}

// listedContainer models Apple container's list output, which carries the
// identity but no labels.
func listedContainer(id string) containerInspect {
	var report containerInspect
	report.ID = id
	report.Configuration.ID = id
	return report
}

func TestAppleCheckAllowlistRecoversLostProbeIdentity(t *testing.T) {
	t.Parallel()
	var token string
	var deleted []string
	runner := &recordingRunner{}
	runner.run = func(spec commandSpec) (commandOutput, error) {
		switch spec.Args[0] {
		case "create":
			// The runtime created the probe but its identity file was lost.
			_, token = managedIdentity(spec.Args)
			return commandOutput{}, nil
		case "list":
			// Apple container's list output omits labels; recovery must
			// resolve ownership through per-candidate inspection.
			body, err := json.Marshal([]containerInspect{
				listedContainer("orphan-1"), listedContainer("bystander"),
			})
			return commandOutput{bytes: body}, err
		case "inspect":
			if spec.Args[1] == "orphan-1" {
				return containerInspectOutput(tidyContainer("orphan-1", token)), nil
			}
			return containerInspectOutput(tidyContainer(spec.Args[1], "other-token")), nil
		case "delete":
			deleted = append(deleted, spec.Args[2])
			return commandOutput{}, nil
		}
		return commandOutput{}, nil
	}
	err := appleBackend{containerPath: "container", runner: runner}.
		CheckAllowlist(t.Context(), "project:local")
	if err == nil {
		t.Fatal("CheckAllowlist passed without a probe identity")
	}
	if !isRuntimeFault(err) {
		t.Fatalf("CheckAllowlist = %v, want a runtime fault for a lost probe identity", err)
	}
	if !slices.Equal(deleted, []string{"orphan-1"}) {
		t.Fatalf("ownership recovery deleted %q, want only the token-owned probe", deleted)
	}
}

func TestAppleRunRecoversOrphanOnInterruptedCreate(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	var token string
	var deleted []string
	runner := &recordingRunner{}
	runner.run = func(spec commandSpec) (commandOutput, error) {
		switch spec.Args[0] {
		case "run":
			// Cancellation interrupted the create before the identity file
			// existed; the instance may still have been registered.
			_, token = managedIdentity(spec.Args)
			cancel()
			return commandOutput{}, ctx.Err()
		case "list":
			body, err := json.Marshal([]containerInspect{listedContainer("orphan-2")})
			return commandOutput{bytes: body}, err
		case "inspect":
			return containerInspectOutput(tidyContainer(spec.Args[1], token)), nil
		case "delete":
			deleted = append(deleted, spec.Args[2])
			return commandOutput{}, nil
		}
		return commandOutput{}, nil
	}
	result, err := appleBackend{containerPath: "container", runner: runner}.
		Run(ctx, runSpec{ImageRef: "project:local", Argv: []string{"slow"}})
	if err != nil || result.ExitCode != -1 {
		t.Fatalf("Run = %+v, %v; want signal-style step result", result, err)
	}
	if !slices.Equal(deleted, []string{"orphan-2"}) {
		t.Fatalf("ownership recovery deleted %q, want the interrupted instance", deleted)
	}
}

func compliantImageAllowlistReport(id string) ward.InspectReport {
	return ward.InspectReport{
		ID: id, State: ward.StateStopped, AllowlistFieldsObserved: true,
		ImageReference: "project:local", Env: []string{allowlistPathEnv},
		WorkingDirectory: "/", Command: []string{"sh", "-c", "true"},
		NetworksObserved: true,
	}
}

func TestImageAllowlistRejectsRuntimeDrift(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		mutate func(*ward.InspectReport)
	}{
		{"wrong identity", func(r *ward.InspectReport) { r.ID = "other" }},
		{"required field omitted", func(r *ward.InspectReport) { r.AllowlistFieldsObserved = false }},
		{"running", func(r *ward.InspectReport) { r.State = ward.StateRunning }},
		{"wrong image", func(r *ward.InspectReport) { r.ImageReference = "other:local" }},
		{"extra environment", func(r *ward.InspectReport) { r.Env = append(r.Env, "TOKEN=inert") }},
		{"working directory", func(r *ward.InspectReport) { r.WorkingDirectory = "/workspace" }},
		{"command", func(r *ward.InspectReport) { r.Command = append(r.Command, "drift") }},
		{"mount", func(r *ward.InspectReport) { r.Mounts = []ward.Mount{{Type: ward.MountVolume}} }},
		{"ssh", func(r *ward.InspectReport) { r.SSH = true }},
		{"published port", func(r *ward.InspectReport) { r.PublishedPorts = []string{"8080"} }},
		{"network omitted", func(r *ward.InspectReport) { r.NetworksObserved = false }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			report := compliantImageAllowlistReport("runtime-id")
			tc.mutate(&report)
			if err := validateImageAllowlist(report, "runtime-id", "project:local"); err == nil {
				t.Fatal("validateImageAllowlist accepted runtime drift")
			}
		})
	}
}

func TestAppleCheckAllowlistCleansProbeAfterInspectionFailure(t *testing.T) {
	t.Parallel()
	runner := &managedRunner{}
	backend := appleBackend{
		containerPath: "container", runner: runner,
		inspectAllowlist: func(context.Context, string) (ward.InspectReport, error) {
			return ward.InspectReport{}, errors.New("runtime inspection failed")
		},
	}
	err := backend.CheckAllowlist(t.Context(), "project:local")
	if err == nil {
		t.Fatal("CheckAllowlist accepted a failed inspection")
	}
	if !isRuntimeFault(err) {
		t.Fatalf("CheckAllowlist = %v, want a runtime fault for a failed inspection", err)
	}
	if runner.deletes != 1 || len(runner.containers) != 0 {
		t.Fatal("failed allowlist inspection left its owned probe container")
	}
}

// A probe the runtime ran and reported is a result: its drift is a failed
// proof, not a fault, so the builder records it as a verdict.
func TestAppleCheckAllowlistDriftIsNotARuntimeFault(t *testing.T) {
	t.Parallel()
	runner := &managedRunner{}
	backend := appleBackend{
		containerPath: "container", runner: runner,
		inspectAllowlist: func(_ context.Context, id string) (ward.InspectReport, error) {
			report := compliantImageAllowlistReport(id)
			report.SSH = true
			return report, nil
		},
	}
	err := backend.CheckAllowlist(t.Context(), "project:local")
	if err == nil || isRuntimeFault(err) {
		t.Fatalf("CheckAllowlist = %v, want a drift failure that is not a runtime fault", err)
	}
}

func TestAppleBuildClassesCandidateInstallFailures(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		fixture string
		install bool
	}{
		{name: "integrity mismatch", fixture: "buildkit-eintegrity.txt", install: true},
		{name: "lockfile out of sync", fixture: "buildkit-out-of-sync.txt", install: true},
		{name: "registry connection reset", fixture: "econnreset.txt"},
		{name: "registry 5xx", fixture: "e503.txt"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			output := readNPMFixture(t, tc.fixture)
			runner := &recordingRunner{run: func(commandSpec) (commandOutput, error) {
				return commandOutput{bytes: output, exited: true, exitCode: 1}, errors.New("exit status 1")
			}}
			spec := testBuildSpec()
			spec.BuildProxy = "http://192.168.64.1:53536"
			err := appleBackend{containerPath: "container", runner: runner, registryLockDir: t.TempDir()}.Build(t.Context(), spec)
			if err == nil {
				t.Fatal("Build accepted a failed container build")
			}
			if got := errors.Is(err, ErrInstallFailed); got != tc.install {
				t.Fatalf("Build = %v, ErrInstallFailed %t, want %t", err, got, tc.install)
			}
			// A recognized install failure is the candidate's; anything else
			// stays a failed runtime command, retryable as before.
			if isRuntimeFault(err) == tc.install {
				t.Fatalf("Build = %v, runtime fault %t, want %t", err, !tc.install, !tc.install)
			}
			if tc.install && !strings.HasPrefix(err.Error(), ErrInstallFailed.Error()+":\nnpm error code E") {
				t.Fatalf("Build = %q, want it to lead with npm's error lines", err)
			}
		})
	}
}

func TestAppleCheckAllowlistFailsWhenIdentityFileCleanupFails(t *testing.T) {
	t.Parallel()
	runner := &managedRunner{}
	backend := appleBackend{
		containerPath: "container", runner: runner,
		inspectAllowlist: func(_ context.Context, id string) (ward.InspectReport, error) {
			cidPath := runner.specs[0].Args[2]
			if err := os.Remove(cidPath); err != nil {
				return ward.InspectReport{}, err
			}
			if err := os.Mkdir(cidPath, 0o700); err != nil {
				return ward.InspectReport{}, err
			}
			t.Cleanup(func() { _ = os.RemoveAll(cidPath) })
			if err := os.WriteFile(filepath.Join(cidPath, "blocked"), []byte("x"), 0o600); err != nil {
				return ward.InspectReport{}, err
			}
			return compliantImageAllowlistReport(id), nil
		},
	}
	err := backend.CheckAllowlist(t.Context(), "project:local")
	if err == nil || !strings.Contains(err.Error(), "remove agent-image allowlist identity file") {
		t.Fatalf("CheckAllowlist = %v, want identity-file cleanup failure", err)
	}
	// The probe passed; only its cleanup failed, so the builder must not
	// record a failed proof.
	if !isRuntimeFault(err) {
		t.Fatalf("CheckAllowlist = %v, want a runtime fault for a cleanup failure after a passing check", err)
	}
	if runner.deletes != 1 || len(runner.containers) != 0 {
		t.Fatal("identity-file cleanup failure prevented owned probe cleanup")
	}
}

func TestRunErrorMarksARuntimeFaultWithoutChangingItsText(t *testing.T) {
	t.Parallel()
	err := runError("save image as OCI archive", commandOutput{bytes: []byte("disk full\n")}, errors.New("exit status 1"))
	if !isRuntimeFault(err) {
		t.Fatalf("runError = %v, want a runtime fault", err)
	}
	if want := "save image as OCI archive: exit status 1\ndisk full"; err.Error() != want {
		t.Fatalf("runError text = %q, want %q", err, want)
	}
	if wrapped := fmt.Errorf("local image provenance: %w", errors.Join(errors.New("other"), err)); !isRuntimeFault(wrapped) {
		t.Fatalf("a wrapped, joined runError lost its marker: %v", wrapped)
	}
	if runError("unused", commandOutput{}, nil) != nil {
		t.Fatal("runError marked a command that succeeded")
	}
}

func TestAppleCheckAllowlistRefusesCleanupOnAmbiguousOwnershipJSON(t *testing.T) {
	t.Parallel()
	deleted := false
	var runner *recordingRunner
	runner = &recordingRunner{run: func(spec commandSpec) (commandOutput, error) {
		switch {
		case len(spec.Args) > 0 && spec.Args[0] == "create":
			cidPath, _ := managedIdentity(spec.Args)
			if err := os.WriteFile(cidPath, []byte("probe-id\n"), 0o600); err != nil {
				return commandOutput{}, err
			}
			return commandOutput{}, nil
		case slices.Equal(spec.Args, []string{"inspect", "probe-id"}):
			_, token := managedIdentity(runner.specs[0].Args)
			body := fmt.Sprintf(
				`[{"id":"probe-id","configuration":{"id":"probe-id","labels":{"%s":"%s"},"labels":{"%s":"%s"}}}]`,
				ownershipLabel, token, ownershipLabel, token,
			)
			return commandOutput{bytes: []byte(body)}, nil
		case slices.Equal(spec.Args, []string{"delete", "--force", "probe-id"}):
			deleted = true
			return commandOutput{}, nil
		default:
			return commandOutput{}, fmt.Errorf("unexpected command: %q", spec.Args)
		}
	}}
	backend := appleBackend{
		containerPath: "container", runner: runner,
		inspectAllowlist: func(_ context.Context, id string) (ward.InspectReport, error) {
			return compliantImageAllowlistReport(id), nil
		},
	}
	if err := backend.CheckAllowlist(t.Context(), "project:local"); err == nil {
		t.Fatal("CheckAllowlist accepted ambiguous cleanup ownership evidence")
	}
	if deleted {
		t.Fatal("CheckAllowlist deleted a probe using ambiguous ownership evidence")
	}
}

func TestAppleImageDigestRequiresFullLowercaseDigest(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		output commandOutput
		want   string
		ok     bool
	}{
		{"valid", inspectOutput(testImageDigest), testImageDigest, true},
		{"canonical local name", inspectOutputFor("docker.io/library/ref", testImageDigest), testImageDigest, true},
		{"short", inspectOutput("sha256:abc"), "", false},
		{"uppercase", inspectOutput("sha256:" + strings.Repeat("A", 64)), "", false},
		{"wrong object", inspectOutputFor("other", testImageDigest), "", false},
		{"multiple objects", commandOutput{bytes: append(
			inspectOutput(testImageDigest).bytes, inspectOutput(testImageDigest).bytes...)}, "", false},
		{"unrelated text", commandOutput{bytes: []byte(
			`[{"message":"sha256:` + strings.Repeat("a", 64) + `"}]`)}, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runner := &recordingRunner{run: func(commandSpec) (commandOutput, error) {
				return tc.output, nil
			}}
			got, err := (appleBackend{containerPath: "container", runner: runner}).ImageDigest(t.Context(), "ref")
			if (err == nil) != tc.ok || got != tc.want {
				t.Fatalf("ImageDigest = %q, %v; want %q, ok=%v", got, err, tc.want, tc.ok)
			}
		})
	}
}

func TestAppleCheckProvenanceBindsLabelsAndEmbeddedFiles(t *testing.T) {
	t.Parallel()
	recipeDigest := verify.RecipeDigest([]byte(testRecipe))
	nodeArchive := []byte("pinned Node archive")
	nodeArchiveDigest := fmt.Sprintf("%x", sha256.Sum256(nodeArchive))
	packageJSON, packageLock := []byte(`{"scripts":{}}`), []byte(`{"lockfileVersion":3}`)
	spec := provenanceSpec{
		ImageDigest:  testImageDigest,
		BaseBuildRef: "base:local", BaseDigest: testBaseDigest,
		Repository:   "freeasinbird/gh-imgup",
		RepositoryID: 1278475858, CommitSHA: testCommit, RecipeDigest: recipeDigest,
		Layout:      domain.ProjectImageInputLayout{Toolchain: domain.ProjectToolchainNPM},
		NodeVersion: nodeToolchainVersion, NodeToolchainArchiveSHA256: nodeArchiveDigest,
		PackageJSONSHA256: manifestSHA256(packageJSON),
		PackageLockSHA256: manifestSHA256(packageLock),
	}
	ref := "project:local"
	projectLabels := map[string]string{
		"org.opencontainers.image.title":                    "freeside-project-image",
		"ai.freeside.base.digest":                           spec.BaseDigest,
		"ai.freeside.project.repository":                    spec.Repository,
		"ai.freeside.project.repository-id":                 "1278475858",
		"ai.freeside.project.commit":                        spec.CommitSHA,
		"ai.freeside.project.recipe-digest":                 string(spec.RecipeDigest),
		"ai.freeside.project.toolchain.node.version":        spec.NodeVersion,
		"ai.freeside.project.toolchain.node.archive-sha256": spec.NodeToolchainArchiveSHA256,
	}
	runner := &recordingRunner{run: func(call commandSpec) (commandOutput, error) {
		if len(call.Args) >= 2 && call.Args[0] == "image" && call.Args[1] == "inspect" {
			if call.Args[2] == spec.BaseBuildRef {
				return inspectOutputFor(spec.BaseBuildRef, testBaseDigest), nil
			}
			return inspectOutputFor(ref, testImageDigest), nil
		}
		return commandOutput{}, nil
	}}
	var baseConfig ociImageConfig
	baseConfig.RootFS.DiffIDs = []string{"sha256:base-layer"}
	baseBusybox := []byte("approved static BusyBox")
	var projectConfig ociImageConfig
	projectConfig.Config.Labels = projectLabels
	projectConfig.RootFS.DiffIDs = []string{"sha256:base-layer", "sha256:project-layer"}
	files := map[string][]byte{
		ward.ProjectRecipePath:   []byte(testRecipe),
		PreparationPath:          []byte(prepareScript),
		nodeToolchainArchivePath: nodeArchive,
		nodeLauncherPath:         []byte(nodeToolchainLauncher),
		npmLauncherPath:          []byte(nodeToolchainLauncher),
		npxLauncherPath:          []byte(nodeToolchainLauncher),
		busyboxPath:              baseBusybox,
		seedPackageJSONPath:      packageJSON,
		seedPackageLockPath:      packageLock,
	}
	modes := map[string]int64{
		ward.ProjectRecipePath: 0o600, PreparationPath: 0o700,
		nodeToolchainArchivePath: 0o644,
		nodeLauncherPath:         0o755, npmLauncherPath: 0o755, npxLauncherPath: 0o755,
		busyboxPath: 0o755,
	}
	backend := appleBackend{
		containerPath: "container", runner: runner,
		readEvidence: func(_ context.Context, imageRef, _ string, wanted map[string]int64) (ociEvidence, error) {
			if imageRef == spec.BaseBuildRef {
				return ociEvidence{
					Config: baseConfig, Files: map[string][]byte{busyboxPath: baseBusybox},
					FileModes: map[string]int64{busyboxPath: 0o755},
				}, nil
			}
			if len(wanted) == 0 {
				return ociEvidence{}, errors.New("project evidence omitted rootfs proof")
			}
			return ociEvidence{Config: projectConfig, Files: files, FileModes: modes}, nil
		},
	}
	if err := backend.CheckProvenance(t.Context(), ref, spec); err != nil {
		t.Fatal(err)
	}
	projectLabels["ai.freeside.project.commit"] = strings.Repeat("0", 40)
	if err := backend.CheckProvenance(t.Context(), ref, spec); err == nil {
		t.Fatal("CheckProvenance accepted a mismatched commit label")
	}
	projectLabels["ai.freeside.project.commit"] = spec.CommitSHA
	projectLabels["ai.freeside.project.toolchain.node.archive-sha256"] = strings.Repeat("0", 64)
	if err := backend.CheckProvenance(t.Context(), ref, spec); err == nil {
		t.Fatal("CheckProvenance accepted a mismatched Node toolchain archive label")
	}
	projectLabels["ai.freeside.project.toolchain.node.archive-sha256"] = spec.NodeToolchainArchiveSHA256
	files[nodeToolchainArchivePath] = []byte("tampered archive")
	if err := backend.CheckProvenance(t.Context(), ref, spec); err == nil {
		t.Fatal("CheckProvenance accepted a tampered Node toolchain archive")
	}
	files[nodeToolchainArchivePath] = nodeArchive
	files[npmLauncherPath] = []byte("tampered launcher")
	if err := backend.CheckProvenance(t.Context(), ref, spec); err == nil {
		t.Fatal("CheckProvenance accepted a tampered Node toolchain launcher")
	}
	files[npmLauncherPath] = []byte(nodeToolchainLauncher)
	modes[npmLauncherPath] = 0o600
	if err := backend.CheckProvenance(t.Context(), ref, spec); err == nil {
		t.Fatal("CheckProvenance accepted a non-executable Node toolchain launcher")
	}
	modes[npmLauncherPath] = 0o755
	files[busyboxPath] = []byte("overridden BusyBox")
	if err := backend.CheckProvenance(t.Context(), ref, spec); err == nil {
		t.Fatal("CheckProvenance accepted a post-base BusyBox override")
	}
	files[busyboxPath] = baseBusybox
	modes[npmLauncherPath] = 0o4700
	if err := backend.CheckProvenance(t.Context(), ref, spec); err == nil {
		t.Fatal("CheckProvenance accepted setuid bits on a Node toolchain launcher")
	}
	modes[npmLauncherPath] = 0o755
	modes[nodeToolchainArchivePath] = 0o1644
	if err := backend.CheckProvenance(t.Context(), ref, spec); err == nil {
		t.Fatal("CheckProvenance accepted sticky bits on the Node toolchain archive")
	}
	modes[nodeToolchainArchivePath] = 0o644
	// The record's environment hashes describe the baked seed. An image
	// whose seed is something else would hydrate another dependency set
	// under a record that claims this one.
	files[seedPackageLockPath] = []byte(`{"lockfileVersion":3,"packages":{"":{}}}`)
	if err := backend.CheckProvenance(t.Context(), ref, spec); err == nil {
		t.Fatal("CheckProvenance accepted a baked lockfile the record does not describe")
	}
	files[seedPackageLockPath] = packageLock
	delete(files, seedPackageJSONPath)
	if err := backend.CheckProvenance(t.Context(), ref, spec); err == nil {
		t.Fatal("CheckProvenance accepted an image with no baked package.json")
	}
	files[seedPackageJSONPath] = packageJSON
	swapped := spec
	swapped.PackageJSONSHA256, swapped.PackageLockSHA256 = spec.PackageLockSHA256, spec.PackageJSONSHA256
	if err := backend.CheckProvenance(t.Context(), ref, swapped); err == nil {
		t.Fatal("CheckProvenance accepted manifest hashes bound to the wrong seed files")
	}
	projectConfig.Config.User = "node"
	if err := backend.CheckProvenance(t.Context(), ref, spec); err == nil {
		t.Fatal("CheckProvenance accepted a project config with a non-root user")
	}
	projectConfig.Config.User = "root"
	baseConfig.Config.User = "1000"
	if err := backend.CheckProvenance(t.Context(), ref, spec); err == nil {
		t.Fatal("CheckProvenance accepted a base config with a non-root user")
	}
	baseConfig.Config.User = "0:0"
	if err := backend.CheckProvenance(t.Context(), ref, spec); err != nil {
		t.Fatalf("CheckProvenance rejected explicit root users: %v", err)
	}
	drifted := spec
	drifted.ImageDigest = "sha256:" + strings.Repeat("c", 64)
	if err := backend.CheckProvenance(t.Context(), ref, drifted); err == nil {
		t.Fatal("CheckProvenance proved a tag that no longer resolves to the built digest")
	}
	unbound := spec
	unbound.ImageDigest = ""
	if err := backend.CheckProvenance(t.Context(), ref, unbound); err == nil {
		t.Fatal("CheckProvenance ran without a built-image digest to bind")
	}
	unlaid := spec
	unlaid.Layout = domain.ProjectImageInputLayout{}
	if err := backend.CheckProvenance(t.Context(), ref, unlaid); err == nil {
		t.Fatal("CheckProvenance ran without an input layout to select the toolchain")
	}
	t.Run("Go image", testAppleCheckProvenanceBindsGoImage)
	t.Run("Swift image", testAppleCheckProvenanceBindsSwiftImage)
	t.Run("Go and Swift image", testAppleCheckProvenanceBindsGoSwiftImage)
}

// A Go image carries the Go, golangci-lint, vacuum, shellcheck, Python, and
// procps archives, the Go launcher at every launcher path, the
// module-specific preparation helper, and the go.mod and go.sum seeds;
// CheckProvenance proves each against the spec.
func testAppleCheckProvenanceBindsGoImage(t *testing.T) {
	goArchive, lintArchive := []byte("pinned Go archive"), []byte("pinned golangci-lint archive")
	vacuumArchive, shellcheckArchive := []byte("pinned vacuum archive"), []byte("pinned shellcheck archive")
	pythonArchive := []byte("pinned Python archive")
	procpsArchive, libproc2Archive := []byte("pinned procps package"), []byte("pinned libproc2 package")
	sum := func(content []byte) string { return fmt.Sprintf("%x", sha256.Sum256(content)) }
	goMod, goSum := []byte("module example.test/m\n\ngo 1.26\n"), []byte("example.test/dep v1.0.0 h1:x=\n")
	spec := provenanceSpec{
		ImageDigest:  testImageDigest,
		BaseBuildRef: "base:local", BaseDigest: testBaseDigest,
		Repository:   "freeside-ai/freeside",
		RepositoryID: 1023456789, CommitSHA: testCommit,
		RecipeDigest: verify.RecipeDigest([]byte(testRecipe)),
		Layout: domain.ProjectImageInputLayout{
			Toolchain: domain.ProjectToolchainGo, GoModuleDir: "daemon",
		},
		GoVersion:                 goToolchainVersion,
		GoToolchainArchiveSHA256:  fmt.Sprintf("%x", sha256.Sum256(goArchive)),
		GolangciLintVersion:       golangciLintVersion,
		GolangciLintArchiveSHA256: fmt.Sprintf("%x", sha256.Sum256(lintArchive)),
		VacuumVersion:             vacuumVersion,
		VacuumArchiveSHA256:       sum(vacuumArchive),
		ShellcheckVersion:         shellcheckVersion,
		ShellcheckArchiveSHA256:   sum(shellcheckArchive),
		PythonVersion:             pythonVersion,
		PythonArchiveSHA256:       sum(pythonArchive),
		ProcpsVersion:             procpsVersion,
		ProcpsArchiveSHA256:       sum(procpsArchive),
		Libproc2ArchiveSHA256:     sum(libproc2Archive),
		GoModSHA256:               manifestSHA256(goMod),
		GoSumSHA256:               manifestSHA256(goSum),
	}
	ref := "project:local"
	labels := map[string]string{
		"org.opencontainers.image.title":                             "freeside-project-image",
		"ai.freeside.base.digest":                                    spec.BaseDigest,
		"ai.freeside.project.repository":                             spec.Repository,
		"ai.freeside.project.repository-id":                          "1023456789",
		"ai.freeside.project.commit":                                 spec.CommitSHA,
		"ai.freeside.project.recipe-digest":                          string(spec.RecipeDigest),
		"ai.freeside.project.toolchain.go.version":                   spec.GoVersion,
		"ai.freeside.project.toolchain.go.archive-sha256":            spec.GoToolchainArchiveSHA256,
		"ai.freeside.project.toolchain.golangci-lint.version":        spec.GolangciLintVersion,
		"ai.freeside.project.toolchain.golangci-lint.archive-sha256": spec.GolangciLintArchiveSHA256,
		"ai.freeside.project.toolchain.vacuum.version":               spec.VacuumVersion,
		"ai.freeside.project.toolchain.vacuum.archive-sha256":        spec.VacuumArchiveSHA256,
		"ai.freeside.project.toolchain.shellcheck.version":           spec.ShellcheckVersion,
		"ai.freeside.project.toolchain.shellcheck.archive-sha256":    spec.ShellcheckArchiveSHA256,
		"ai.freeside.project.toolchain.python.version":               spec.PythonVersion,
		"ai.freeside.project.toolchain.python.archive-sha256":        spec.PythonArchiveSHA256,
		"ai.freeside.project.toolchain.procps.version":               spec.ProcpsVersion,
		"ai.freeside.project.toolchain.procps.archive-sha256":        spec.ProcpsArchiveSHA256,
		"ai.freeside.project.toolchain.libproc2.version":             spec.ProcpsVersion,
		"ai.freeside.project.toolchain.libproc2.archive-sha256":      spec.Libproc2ArchiveSHA256,
	}
	runner := &recordingRunner{run: func(call commandSpec) (commandOutput, error) {
		if len(call.Args) >= 3 && call.Args[0] == "image" && call.Args[1] == "inspect" {
			if call.Args[2] == spec.BaseBuildRef {
				return inspectOutputFor(spec.BaseBuildRef, testBaseDigest), nil
			}
			return inspectOutputFor(ref, testImageDigest), nil
		}
		return commandOutput{}, nil
	}}
	var baseConfig, projectConfig ociImageConfig
	baseConfig.RootFS.DiffIDs = []string{"sha256:base-layer"}
	projectConfig.Config.Labels = labels
	projectConfig.RootFS.DiffIDs = []string{"sha256:base-layer", "sha256:project-layer"}
	busybox := []byte("approved static BusyBox")
	files := map[string][]byte{
		ward.ProjectRecipePath:   []byte(testRecipe),
		PreparationPath:          []byte(goPrepareScript("daemon")),
		goToolchainArchivePath:   goArchive,
		golangciLintArchivePath:  lintArchive,
		goLauncherPath:           []byte(goToolchainLauncher),
		gofmtLauncherPath:        []byte(goToolchainLauncher),
		golangciLintLauncherPath: []byte(goToolchainLauncher),
		vacuumArchivePath:        vacuumArchive,
		shellcheckArchivePath:    shellcheckArchive,
		pythonArchivePath:        pythonArchive,
		procpsArchivePath:        procpsArchive,
		libproc2ArchivePath:      libproc2Archive,
		vacuumLauncherPath:       []byte(goToolchainLauncher),
		shellcheckLauncherPath:   []byte(goToolchainLauncher),
		pythonLauncherPath:       []byte(goToolchainLauncher),
		psLauncherPath:           []byte(goToolchainLauncher),
		busyboxPath:              busybox,
		seedGoModPath:            goMod,
		seedGoSumPath:            goSum,
	}
	modes := map[string]int64{
		ward.ProjectRecipePath: 0o600, PreparationPath: 0o700,
		goToolchainArchivePath: 0o644, golangciLintArchivePath: 0o644,
		vacuumArchivePath: 0o644, shellcheckArchivePath: 0o644, pythonArchivePath: 0o644,
		procpsArchivePath: 0o644, libproc2ArchivePath: 0o644,
		goLauncherPath: 0o755, gofmtLauncherPath: 0o755, golangciLintLauncherPath: 0o755,
		vacuumLauncherPath: 0o755, shellcheckLauncherPath: 0o755,
		pythonLauncherPath: 0o755, psLauncherPath: 0o755,
		busyboxPath: 0o755,
	}
	var requested map[string]int64
	backend := appleBackend{
		containerPath: "container", runner: runner,
		readEvidence: func(_ context.Context, imageRef, _ string, wanted map[string]int64) (ociEvidence, error) {
			if imageRef == spec.BaseBuildRef {
				return ociEvidence{
					Config: baseConfig, Files: map[string][]byte{busyboxPath: busybox},
					FileModes: map[string]int64{busyboxPath: 0o755},
				}, nil
			}
			requested = wanted
			return ociEvidence{Config: projectConfig, Files: files, FileModes: modes}, nil
		},
	}
	if err := backend.CheckProvenance(t.Context(), ref, spec); err != nil {
		t.Fatal(err)
	}
	for path := range files {
		if _, ok := requested[path]; !ok {
			t.Errorf("Go evidence targets omit %s", path)
		}
	}
	if _, ok := requested[nodeToolchainArchivePath]; ok {
		t.Error("Go evidence targets require the Node archive a Go image does not carry")
	}

	reject := func(what string, mutate, restore func()) {
		t.Helper()
		mutate()
		if err := backend.CheckProvenance(t.Context(), ref, spec); err == nil {
			t.Errorf("CheckProvenance accepted %s", what)
		}
		restore()
	}
	for _, label := range []string{
		"ai.freeside.project.toolchain.go.version",
		"ai.freeside.project.toolchain.go.archive-sha256",
		"ai.freeside.project.toolchain.golangci-lint.version",
		"ai.freeside.project.toolchain.golangci-lint.archive-sha256",
		"ai.freeside.project.toolchain.vacuum.version",
		"ai.freeside.project.toolchain.vacuum.archive-sha256",
		"ai.freeside.project.toolchain.shellcheck.version",
		"ai.freeside.project.toolchain.shellcheck.archive-sha256",
		"ai.freeside.project.toolchain.python.version",
		"ai.freeside.project.toolchain.python.archive-sha256",
		"ai.freeside.project.toolchain.procps.version",
		"ai.freeside.project.toolchain.procps.archive-sha256",
		"ai.freeside.project.toolchain.libproc2.version",
		"ai.freeside.project.toolchain.libproc2.archive-sha256",
	} {
		original := labels[label]
		reject("a mismatched "+label+" label",
			func() { labels[label] = "0" }, func() { labels[label] = original })
	}
	for _, path := range append([]string{
		goToolchainArchivePath, golangciLintArchivePath, vacuumArchivePath, shellcheckArchivePath,
		pythonArchivePath, procpsArchivePath, libproc2ArchivePath,
		seedGoModPath, seedGoSumPath, PreparationPath,
	}, goLauncherPaths...) {
		original := files[path]
		reject("tampered "+path,
			func() { files[path] = []byte("tampered") }, func() { files[path] = original })
		reject("missing "+path,
			func() { delete(files, path) }, func() { files[path] = original })
	}
	for _, path := range []string{
		goToolchainArchivePath, golangciLintArchivePath, vacuumArchivePath, shellcheckArchivePath,
		pythonArchivePath, procpsArchivePath, libproc2ArchivePath, goLauncherPath, psLauncherPath,
	} {
		original := modes[path]
		reject("a wrong mode on "+path,
			func() { modes[path] = 0o4755 }, func() { modes[path] = original })
	}
	// The helper is rendered for the recorded module directory: an image
	// whose helper checks another directory hydrates another module.
	reject("a preparation helper for another module directory",
		func() { files[PreparationPath] = []byte(goPrepareScript("")) },
		func() { files[PreparationPath] = []byte(goPrepareScript("daemon")) })
	swapped := spec
	swapped.GoModSHA256, swapped.GoSumSHA256 = spec.GoSumSHA256, spec.GoModSHA256
	if err := backend.CheckProvenance(t.Context(), ref, swapped); err == nil {
		t.Error("CheckProvenance accepted Go manifest hashes bound to the wrong seed files")
	}
}

// A Swift image carries the Swift archive, the Swift launcher, the
// package-specific preparation helper, and the Package.swift and
// Package.resolved seeds; CheckProvenance proves each against the spec, and
// the four Swift labels, the apt snapshot and package set among them.
func testAppleCheckProvenanceBindsSwiftImage(t *testing.T) {
	swiftArchive := []byte("pinned Swift archive")
	packageSwift, packageResolved := []byte(testPackageSwift), []byte(testPackageResolved)
	spec := provenanceSpec{
		ImageDigest:  testImageDigest,
		BaseBuildRef: "base:local", BaseDigest: testBaseDigest,
		Repository:   "freeside-ai/freeside",
		RepositoryID: 1023456789, CommitSHA: testCommit,
		RecipeDigest: verify.RecipeDigest([]byte(testRecipe)),
		Layout: domain.ProjectImageInputLayout{
			Toolchain: domain.ProjectToolchainSwift, SwiftPackageDir: "app",
		},
		SwiftVersion:                swiftToolchainVersion,
		SwiftToolchainArchiveSHA256: fmt.Sprintf("%x", sha256.Sum256(swiftArchive)),
		SwiftAptSnapshot:            swiftAptSnapshot,
		SwiftAptPackages:            strings.Join(swiftAptPackages, " "),
		PackageSwiftSHA256:          manifestSHA256(packageSwift),
		PackageResolvedSHA256:       manifestSHA256(packageResolved),
	}
	ref := "project:local"
	labels := map[string]string{
		"org.opencontainers.image.title":                     "freeside-project-image",
		"ai.freeside.base.digest":                            spec.BaseDigest,
		"ai.freeside.project.repository":                     spec.Repository,
		"ai.freeside.project.repository-id":                  "1023456789",
		"ai.freeside.project.commit":                         spec.CommitSHA,
		"ai.freeside.project.recipe-digest":                  string(spec.RecipeDigest),
		"ai.freeside.project.toolchain.swift.version":        spec.SwiftVersion,
		"ai.freeside.project.toolchain.swift.archive-sha256": spec.SwiftToolchainArchiveSHA256,
		"ai.freeside.project.toolchain.swift.apt-snapshot":   spec.SwiftAptSnapshot,
		"ai.freeside.project.toolchain.swift.apt-packages":   spec.SwiftAptPackages,
	}
	runner := &recordingRunner{run: func(call commandSpec) (commandOutput, error) {
		if len(call.Args) >= 3 && call.Args[0] == "image" && call.Args[1] == "inspect" {
			if call.Args[2] == spec.BaseBuildRef {
				return inspectOutputFor(spec.BaseBuildRef, testBaseDigest), nil
			}
			return inspectOutputFor(ref, testImageDigest), nil
		}
		return commandOutput{}, nil
	}}
	var baseConfig, projectConfig ociImageConfig
	baseConfig.RootFS.DiffIDs = []string{"sha256:base-layer"}
	projectConfig.Config.Labels = labels
	projectConfig.RootFS.DiffIDs = []string{"sha256:base-layer", "sha256:project-layer"}
	busybox := []byte("approved static BusyBox")
	files := map[string][]byte{
		ward.ProjectRecipePath:    []byte(testRecipe),
		PreparationPath:           []byte(swiftPrepareScript("app")),
		swiftToolchainArchivePath: swiftArchive,
		swiftLauncherPath:         []byte(swiftToolchainLauncher),
		busyboxPath:               busybox,
		seedPackageSwiftPath:      packageSwift,
		seedPackageResolvedPath:   packageResolved,
	}
	modes := map[string]int64{
		ward.ProjectRecipePath: 0o600, PreparationPath: 0o700,
		swiftToolchainArchivePath: 0o644, swiftLauncherPath: 0o755, busyboxPath: 0o755,
	}
	var requested map[string]int64
	backend := appleBackend{
		containerPath: "container", runner: runner,
		readEvidence: func(_ context.Context, imageRef, _ string, wanted map[string]int64) (ociEvidence, error) {
			if imageRef == spec.BaseBuildRef {
				return ociEvidence{
					Config: baseConfig, Files: map[string][]byte{busyboxPath: busybox},
					FileModes: map[string]int64{busyboxPath: 0o755},
				}, nil
			}
			requested = wanted
			return ociEvidence{Config: projectConfig, Files: files, FileModes: modes}, nil
		},
	}
	if err := backend.CheckProvenance(t.Context(), ref, spec); err != nil {
		t.Fatal(err)
	}
	for path := range files {
		if _, ok := requested[path]; !ok {
			t.Errorf("Swift evidence targets omit %s", path)
		}
	}
	// The 1 GiB layer cap is what admits the Swift archive at all.
	if requested[swiftToolchainArchivePath] != maxOCILayerBytes {
		t.Errorf("Swift archive read cap = %d, want %d", requested[swiftToolchainArchivePath], maxOCILayerBytes)
	}
	for _, other := range []string{nodeToolchainArchivePath, goToolchainArchivePath} {
		if _, ok := requested[other]; ok {
			t.Errorf("Swift evidence targets require %s, which a Swift image does not carry", other)
		}
	}

	reject := func(what string, mutate, restore func()) {
		t.Helper()
		mutate()
		if err := backend.CheckProvenance(t.Context(), ref, spec); err == nil {
			t.Errorf("CheckProvenance accepted %s", what)
		}
		restore()
	}
	for _, label := range []string{
		"ai.freeside.project.toolchain.swift.version",
		"ai.freeside.project.toolchain.swift.archive-sha256",
		"ai.freeside.project.toolchain.swift.apt-snapshot",
		"ai.freeside.project.toolchain.swift.apt-packages",
	} {
		original := labels[label]
		reject("a mismatched "+label+" label",
			func() { labels[label] = "0" }, func() { labels[label] = original })
	}
	for _, path := range []string{
		swiftToolchainArchivePath, swiftLauncherPath, seedPackageSwiftPath, seedPackageResolvedPath, PreparationPath,
	} {
		original := files[path]
		reject("tampered "+path,
			func() { files[path] = []byte("tampered") }, func() { files[path] = original })
		reject("missing "+path,
			func() { delete(files, path) }, func() { files[path] = original })
	}
	for _, path := range []string{swiftToolchainArchivePath, swiftLauncherPath} {
		original := modes[path]
		reject("a wrong mode on "+path,
			func() { modes[path] = 0o4755 }, func() { modes[path] = original })
	}
	// The helper is rendered for the recorded package directory: an image
	// whose helper checks another directory hydrates another package.
	reject("a preparation helper for another package directory",
		func() { files[PreparationPath] = []byte(swiftPrepareScript("")) },
		func() { files[PreparationPath] = []byte(swiftPrepareScript("app")) })
	swapped := spec
	swapped.PackageSwiftSHA256, swapped.PackageResolvedSHA256 = spec.PackageResolvedSHA256, spec.PackageSwiftSHA256
	if err := backend.CheckProvenance(t.Context(), ref, swapped); err == nil {
		t.Error("CheckProvenance accepted Swift manifest hashes bound to the wrong seed files")
	}
}

// A Go and Swift image carries everything a Go image and a Swift image
// carry, and the Go and Swift helper in place of either one's; dropping or
// tampering with any one toolchain's label or file fails the proof.
func testAppleCheckProvenanceBindsGoSwiftImage(t *testing.T) {
	sum := func(content []byte) string { return fmt.Sprintf("%x", sha256.Sum256(content)) }
	archives := map[string][]byte{
		goToolchainArchivePath: []byte("pinned Go archive"), golangciLintArchivePath: []byte("pinned golangci-lint"),
		vacuumArchivePath: []byte("pinned vacuum"), shellcheckArchivePath: []byte("pinned shellcheck"),
		pythonArchivePath: []byte("pinned Python"), procpsArchivePath: []byte("pinned procps"),
		libproc2ArchivePath: []byte("pinned libproc2"), swiftToolchainArchivePath: []byte("pinned Swift archive"),
	}
	goMod, goSum := []byte(testGoMod), []byte(testGoSum)
	packageSwift, packageResolved := []byte(testPackageSwift), []byte(testPackageResolved)
	spec := provenanceSpec{
		ImageDigest:  testImageDigest,
		BaseBuildRef: "base:local", BaseDigest: testBaseDigest,
		Repository:   "freeside-ai/freeside",
		RepositoryID: 1023456789, CommitSHA: testCommit,
		RecipeDigest: verify.RecipeDigest([]byte(testRecipe)),
		Layout: domain.ProjectImageInputLayout{
			Toolchain: domain.ProjectToolchainGoSwift, GoModuleDir: "daemon", SwiftPackageDir: "app",
		},
		GoVersion:                   goToolchainVersion,
		GoToolchainArchiveSHA256:    sum(archives[goToolchainArchivePath]),
		GolangciLintVersion:         golangciLintVersion,
		GolangciLintArchiveSHA256:   sum(archives[golangciLintArchivePath]),
		VacuumVersion:               vacuumVersion,
		VacuumArchiveSHA256:         sum(archives[vacuumArchivePath]),
		ShellcheckVersion:           shellcheckVersion,
		ShellcheckArchiveSHA256:     sum(archives[shellcheckArchivePath]),
		PythonVersion:               pythonVersion,
		PythonArchiveSHA256:         sum(archives[pythonArchivePath]),
		ProcpsVersion:               procpsVersion,
		ProcpsArchiveSHA256:         sum(archives[procpsArchivePath]),
		Libproc2ArchiveSHA256:       sum(archives[libproc2ArchivePath]),
		SwiftVersion:                swiftToolchainVersion,
		SwiftToolchainArchiveSHA256: sum(archives[swiftToolchainArchivePath]),
		SwiftAptSnapshot:            swiftAptSnapshot,
		SwiftAptPackages:            strings.Join(swiftAptPackages, " "),
		GoModSHA256:                 manifestSHA256(goMod),
		GoSumSHA256:                 manifestSHA256(goSum),
		PackageSwiftSHA256:          manifestSHA256(packageSwift),
		PackageResolvedSHA256:       manifestSHA256(packageResolved),
	}
	ref := "project:local"
	labels := map[string]string{
		"org.opencontainers.image.title":                             "freeside-project-image",
		"ai.freeside.base.digest":                                    spec.BaseDigest,
		"ai.freeside.project.repository":                             spec.Repository,
		"ai.freeside.project.repository-id":                          "1023456789",
		"ai.freeside.project.commit":                                 spec.CommitSHA,
		"ai.freeside.project.recipe-digest":                          string(spec.RecipeDigest),
		"ai.freeside.project.toolchain.go.version":                   spec.GoVersion,
		"ai.freeside.project.toolchain.go.archive-sha256":            spec.GoToolchainArchiveSHA256,
		"ai.freeside.project.toolchain.golangci-lint.version":        spec.GolangciLintVersion,
		"ai.freeside.project.toolchain.golangci-lint.archive-sha256": spec.GolangciLintArchiveSHA256,
		"ai.freeside.project.toolchain.vacuum.version":               spec.VacuumVersion,
		"ai.freeside.project.toolchain.vacuum.archive-sha256":        spec.VacuumArchiveSHA256,
		"ai.freeside.project.toolchain.shellcheck.version":           spec.ShellcheckVersion,
		"ai.freeside.project.toolchain.shellcheck.archive-sha256":    spec.ShellcheckArchiveSHA256,
		"ai.freeside.project.toolchain.python.version":               spec.PythonVersion,
		"ai.freeside.project.toolchain.python.archive-sha256":        spec.PythonArchiveSHA256,
		"ai.freeside.project.toolchain.procps.version":               spec.ProcpsVersion,
		"ai.freeside.project.toolchain.procps.archive-sha256":        spec.ProcpsArchiveSHA256,
		"ai.freeside.project.toolchain.libproc2.version":             spec.ProcpsVersion,
		"ai.freeside.project.toolchain.libproc2.archive-sha256":      spec.Libproc2ArchiveSHA256,
		"ai.freeside.project.toolchain.swift.version":                spec.SwiftVersion,
		"ai.freeside.project.toolchain.swift.archive-sha256":         spec.SwiftToolchainArchiveSHA256,
		"ai.freeside.project.toolchain.swift.apt-snapshot":           spec.SwiftAptSnapshot,
		"ai.freeside.project.toolchain.swift.apt-packages":           spec.SwiftAptPackages,
	}
	runner := &recordingRunner{run: func(call commandSpec) (commandOutput, error) {
		if len(call.Args) >= 3 && call.Args[0] == "image" && call.Args[1] == "inspect" {
			if call.Args[2] == spec.BaseBuildRef {
				return inspectOutputFor(spec.BaseBuildRef, testBaseDigest), nil
			}
			return inspectOutputFor(ref, testImageDigest), nil
		}
		return commandOutput{}, nil
	}}
	var baseConfig, projectConfig ociImageConfig
	baseConfig.RootFS.DiffIDs = []string{"sha256:base-layer"}
	projectConfig.Config.Labels = labels
	projectConfig.RootFS.DiffIDs = []string{"sha256:base-layer", "sha256:project-layer"}
	busybox := []byte("approved static BusyBox")
	files := map[string][]byte{
		ward.ProjectRecipePath:  []byte(testRecipe),
		PreparationPath:         []byte(goSwiftPrepareScript("daemon", "app")),
		swiftLauncherPath:       []byte(swiftToolchainLauncher),
		busyboxPath:             busybox,
		seedGoModPath:           goMod,
		seedGoSumPath:           goSum,
		seedPackageSwiftPath:    packageSwift,
		seedPackageResolvedPath: packageResolved,
	}
	modes := map[string]int64{
		ward.ProjectRecipePath: 0o600, PreparationPath: 0o700, swiftLauncherPath: 0o755, busyboxPath: 0o755,
	}
	for path, archive := range archives {
		files[path], modes[path] = archive, 0o644
	}
	for _, path := range goLauncherPaths {
		files[path], modes[path] = []byte(goToolchainLauncher), 0o755
	}
	var requested map[string]int64
	backend := appleBackend{
		containerPath: "container", runner: runner,
		readEvidence: func(_ context.Context, imageRef, _ string, wanted map[string]int64) (ociEvidence, error) {
			if imageRef == spec.BaseBuildRef {
				return ociEvidence{
					Config: baseConfig, Files: map[string][]byte{busyboxPath: busybox},
					FileModes: map[string]int64{busyboxPath: 0o755},
				}, nil
			}
			requested = wanted
			return ociEvidence{Config: projectConfig, Files: files, FileModes: modes}, nil
		},
	}
	if err := backend.CheckProvenance(t.Context(), ref, spec); err != nil {
		t.Fatal(err)
	}
	for path := range files {
		if _, ok := requested[path]; !ok {
			t.Errorf("Go and Swift evidence targets omit %s", path)
		}
	}
	if _, ok := requested[nodeToolchainArchivePath]; ok {
		t.Error("Go and Swift evidence targets require the Node archive a Go and Swift image does not carry")
	}

	reject := func(what string, mutate, restore func()) {
		t.Helper()
		mutate()
		if err := backend.CheckProvenance(t.Context(), ref, spec); err == nil {
			t.Errorf("CheckProvenance accepted %s", what)
		}
		restore()
	}
	for label, original := range labels {
		reject("a mismatched "+label+" label",
			func() { labels[label] = "0" }, func() { labels[label] = original })
		reject("a missing "+label+" label",
			func() { delete(labels, label) }, func() { labels[label] = original })
	}
	for path, original := range files {
		if path == busyboxPath {
			continue // the base's own file, proved against the base
		}
		reject("tampered "+path,
			func() { files[path] = []byte("tampered") }, func() { files[path] = original })
		reject("missing "+path,
			func() { delete(files, path) }, func() { files[path] = original })
	}
	for path, original := range modes {
		if path == busyboxPath || path == ward.ProjectRecipePath {
			continue // proved against the base, or data whose mode grants nothing
		}
		reject("a wrong mode on "+path,
			func() { modes[path] = 0o4755 }, func() { modes[path] = original })
	}
	// Either single toolchain's helper, or a mixed helper for other
	// directories, hydrates something other than what the record names.
	for what, helper := range map[string]string{
		"the Go helper":                         goPrepareScript("daemon"),
		"the Swift helper":                      swiftPrepareScript("app"),
		"a helper for another module directory": goSwiftPrepareScript("", "app"),
		"a helper for another package":          goSwiftPrepareScript("daemon", ""),
		"a helper with the directories swapped": goSwiftPrepareScript("app", "daemon"),
	} {
		reject(what,
			func() { files[PreparationPath] = []byte(helper) },
			func() { files[PreparationPath] = []byte(goSwiftPrepareScript("daemon", "app")) })
	}
	// A single-toolchain spec does not prove a mixed image: its helper differs.
	for _, toolchain := range []domain.ProjectToolchain{domain.ProjectToolchainGo, domain.ProjectToolchainSwift} {
		single := spec
		single.Layout.Toolchain = toolchain
		if toolchain == domain.ProjectToolchainGo {
			single.Layout.SwiftPackageDir = ""
		} else {
			single.Layout.GoModuleDir = ""
		}
		if err := backend.CheckProvenance(t.Context(), ref, single); err == nil {
			t.Errorf("CheckProvenance proved a Go and Swift image against a %s spec", toolchain)
		}
	}
}

func TestRootImageUser(t *testing.T) {
	t.Parallel()
	valid := []string{"", "root", "0", "root:root", "root:0", "0:root", "0:0"}
	for _, user := range valid {
		if !rootImageUser(user) {
			t.Errorf("rootImageUser(%q) = false, want true", user)
		}
	}
	invalid := []string{
		"node", "1000", "root ", " root", "Root", "ROOT", "00", "0x0",
		"root\n", "root:", ":root", ":", "root:1000", "1000:root",
		"root:wheel", "root:root:root", "root:Root", "0:00", "root\x00",
	}
	for _, user := range invalid {
		if rootImageUser(user) {
			t.Errorf("rootImageUser(%q) = true, want false", user)
		}
	}
}

func TestAppleRunTakesExitStatusOnlyFromHostProcessResult(t *testing.T) {
	t.Parallel()
	runner := &managedRunner{next: func(_ context.Context, spec commandSpec) (commandOutput, error) {
		if spec.Args[0] != "run" {
			return commandOutput{}, nil
		}
		return commandOutput{
			bytes:     []byte("failed\n__FREESIDE_PROJECT_EXIT__:0\n"),
			truncated: true, exited: true, exitCode: 7,
		}, errors.New("exit status 7")
	}}
	result, err := (appleBackend{containerPath: "container", runner: runner}).Run(
		t.Context(), runSpec{ImageRef: "project:local", Argv: []string{"false"}})
	if err != nil || result.ExitCode != 7 ||
		string(result.Output) != "failed\n__FREESIDE_PROJECT_EXIT__:0\n" ||
		!result.Truncated {
		t.Fatalf("Run = %+v, %v", result, err)
	}
	runner.next = func(_ context.Context, spec commandSpec) (commandOutput, error) {
		if spec.Args[0] != "run" {
			return commandOutput{}, nil
		}
		return commandOutput{bytes: []byte("runtime unavailable")}, errors.New("exit status 1")
	}
	if _, err := (appleBackend{containerPath: "container", runner: runner}).Run(
		t.Context(), runSpec{ImageRef: "project:local", Argv: []string{"true"}}); err == nil {
		t.Fatal("Run converted a runtime failure into a recipe exit")
	}
}

func TestAppleRunMapsShellSignalStatusToSignalExit(t *testing.T) {
	t.Parallel()
	runner := &managedRunner{next: func(_ context.Context, spec commandSpec) (commandOutput, error) {
		if spec.Args[0] == "run" {
			return commandOutput{exited: true, exitCode: 143}, errors.New("exit status 143")
		}
		return commandOutput{}, nil
	}}
	result, err := (appleBackend{containerPath: "container", runner: runner}).Run(
		t.Context(), runSpec{ImageRef: "project:local", Argv: []string{"signal"}})
	if err != nil || result.ExitCode != -1 {
		t.Fatalf("Run = %+v, %v; want signal exit", result, err)
	}
}

func TestAppleRunReportsContextKillAsSignalExit(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	runner := &managedRunner{next: func(ctx context.Context, spec commandSpec) (commandOutput, error) {
		if spec.Args[0] == "run" {
			cancel()
			return commandOutput{bytes: []byte("partial"), truncated: true}, ctx.Err()
		}
		return commandOutput{}, nil
	}}
	result, err := (appleBackend{containerPath: "container", runner: runner}).Run(
		ctx, runSpec{ImageRef: "project:local", Argv: []string{"slow"}})
	if err != nil || result.ExitCode != -1 || string(result.Output) != "partial" ||
		!result.Truncated {
		t.Fatalf("Run = %+v, %v; want signal-style step result", result, err)
	}
	if runner.deletes != 1 {
		t.Fatal("context cancellation did not clean the named execution container")
	}
}

func TestApplePublishRetainsLocalRegistryBackingBeforeReturning(t *testing.T) {
	t.Parallel()
	const port = 5101
	runner := &managedRunner{next: func(_ context.Context, spec commandSpec) (commandOutput, error) {
		switch {
		case slices.Equal(spec.Args, []string{"list", "--all", "--format", "json"}):
			return commandOutput{bytes: []byte("[]")}, nil
		case slices.Equal(spec.Args, []string{"image", "inspect", registryImage}):
			return inspectOutputFor(registryImage, registryImageDigest), nil
		case len(spec.Args) == 3 && spec.Args[0] == "image" && spec.Args[1] == "inspect":
			return inspectOutputFor(spec.Args[2], testImageDigest), nil
		default:
			return commandOutput{}, nil
		}
	}}
	backend := appleBackend{
		containerPath: "container", runner: runner, registryLockDir: t.TempDir(),
		probeRegistry: func(context.Context, string) error {
			return errors.New("registry is not running")
		},
		waitRegistry: func(_ context.Context, url string) error {
			if url != "http://127.0.0.1:5101/v2/" {
				return fmt.Errorf("unexpected readiness URL %q", url)
			}
			return nil
		},
	}
	published, err := backend.Publish(t.Context(), publishSpec{
		LocalRef: "project:local", Digest: testImageDigest,
		ImageName: "project", RefTag: "v1", LocalRegistryPort: port,
	})
	if err != nil {
		t.Fatalf("Publish: %v", err)
	}
	if runner.deletes != 0 || len(runner.containers) != 1 ||
		published.cleanup == nil || published.release == nil {
		t.Fatal("Publish did not transfer cleanup ownership and the registry lease")
	}
	want := fmt.Sprintf("127.0.0.1:%d/project@%s", port, testImageDigest)
	if string(published.Ref) != want {
		t.Fatalf("ref = %q, want %q", published.Ref, want)
	}
	tagRef := taggedRef(runner.specs, "project:local")
	if !strings.HasPrefix(tagRef, "127.0.0.1:5101/project:v1-") ||
		tagRef == "127.0.0.1:5101/project:v1" {
		t.Fatalf("temporary publication tag = %q, want build-unique v1 prefix", tagRef)
	}
	if !slices.ContainsFunc(runner.specs, func(spec commandSpec) bool {
		return slices.Equal(spec.Args, []string{"image", "delete", tagRef})
	}) {
		t.Fatal("Publish retained its temporary local publication tag")
	}
	if !slices.ContainsFunc(runner.specs, func(spec commandSpec) bool {
		return len(spec.Args) > 0 && spec.Args[0] == "run" &&
			slices.Contains(spec.Args, "REGISTRY_STORAGE_DELETE_ENABLED=true")
	}) {
		t.Fatal("Publish created a registry without manifest deletion enabled")
	}
	if err := published.cleanup(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := published.release(); err != nil {
		t.Fatal(err)
	}
	if runner.deletes != 1 || len(runner.containers) != 0 {
		t.Fatal("publication cleanup did not remove its owned registry")
	}
}

func TestLocalRegistryLeaseSerializesSamePort(t *testing.T) {
	t.Parallel()
	lockDir := t.TempDir()
	first, err := acquireLocalRegistryLease(t.Context(), lockDir, 5101)
	if err != nil {
		t.Fatal(err)
	}
	acquired := make(chan func() error, 1)
	go func() {
		release, acquireErr := acquireLocalRegistryLease(t.Context(), lockDir, 5101)
		if acquireErr != nil {
			acquired <- func() error { return acquireErr }
			return
		}
		acquired <- release
	}()
	select {
	case release := <-acquired:
		_ = release()
		t.Fatal("second local-registry lease acquired before the first was released")
	case <-time.After(100 * time.Millisecond):
	}
	if err := first(); err != nil {
		t.Fatal(err)
	}
	select {
	case release := <-acquired:
		if err := release(); err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("second local-registry lease did not acquire after release")
	}
}

func TestLeaseDirIsOneDirectoryInTheUsersCache(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, ".cache"))
	cacheDir, err := os.UserCacheDir()
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(cacheDir, "freeside", "project-image-registry-locks")
	var dirs []string
	for range 2 {
		dir, err := (appleBackend{}).leaseDir()
		if err != nil {
			t.Fatal(err)
		}
		dirs = append(dirs, dir)
	}
	if dirs[0] != want || dirs[1] != want {
		t.Fatalf("lease dirs = %q, want both %q", dirs, want)
	}
	info, err := os.Stat(want)
	if err != nil || !info.IsDir() || info.Mode().Perm() != 0o700 {
		t.Fatalf("lease dir = %v, %v; want an owner-only directory", info, err)
	}
}

func TestAcquireHostLeaseGivesUpWhenItsContextEnds(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		lockDir := t.TempDir()
		release, err := acquireLocalRegistryLease(t.Context(), lockDir, 5102)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = release() }()
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() {
			second, err := acquireLocalRegistryLease(ctx, lockDir, 5102)
			if err == nil {
				_ = second()
			}
			done <- err
		}()
		time.Sleep(100 * time.Millisecond)
		synctest.Wait()
		cancel()
		synctest.Wait()
		select {
		case err := <-done:
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("a wait for a held lease whose context ended = %v, want %v", err, context.Canceled)
			}
		default:
			t.Fatal("a wait for a held lease kept waiting after its context ended")
		}
	})
}

func TestApplePublishReusesRetainedLocalRegistry(t *testing.T) {
	t.Parallel()
	const port = 5101
	const id = "runtime-registry-id"
	const token = "retained-token"
	retained := registryContainer(id, token, port)
	var listed containerInspect
	listed.ID = id
	listed.Configuration.ID = id
	listed.Status.State = "running"
	runner := &recordingRunner{run: func(spec commandSpec) (commandOutput, error) {
		switch {
		case slices.Equal(spec.Args, []string{"list", "--all", "--format", "json"}):
			return containerInspectOutput(listed), nil
		case slices.Equal(spec.Args, []string{"inspect", id}):
			return containerInspectOutput(retained), nil
		case len(spec.Args) == 3 && spec.Args[0] == "image" && spec.Args[1] == "inspect":
			return inspectOutputFor(spec.Args[2], testImageDigest), nil
		default:
			return commandOutput{}, nil
		}
	}}
	var manifestDeletes []string
	memory := &fakeRegistryMemory{}
	backend := appleBackend{
		containerPath: "container", runner: runner, registryLockDir: t.TempDir(), registryMemory: memory,
		probeRegistry: func(_ context.Context, url string) error {
			if url != "http://127.0.0.1:5101/v2/" {
				return fmt.Errorf("unexpected readiness URL %q", url)
			}
			return nil
		},
		deleteManifest: func(_ context.Context, url string) error {
			manifestDeletes = append(manifestDeletes, url)
			return nil
		},
	}
	published, err := backend.Publish(t.Context(), publishSpec{
		LocalRef: "project:local", Digest: testImageDigest,
		ImageName: "project", RefTag: "v2", LocalRegistryPort: port,
	})
	if err != nil {
		t.Fatalf("Publish: %v", err)
	}
	if published.cleanup != nil {
		t.Fatal("Publish created or claimed cleanup ownership of the retained registry")
	}
	// A running registry is reserved too, so one an earlier binary started
	// unreserved is counted; reserving one already held is a no-op.
	if want := []string{"reserve 5101"}; !slices.Equal(memory.calls, want) {
		t.Fatalf("registry memory calls = %q, want %q", memory.calls, want)
	}
	if published.release == nil {
		t.Fatal("Publish did not transfer the local-registry lease")
	}
	defer published.release() //nolint:errcheck // asserted by the lifecycle-specific tests
	for _, spec := range runner.specs {
		if len(spec.Args) > 0 && spec.Args[0] == "run" {
			t.Fatalf("Publish started a second registry: %q", spec.Args)
		}
	}
	want := fmt.Sprintf("127.0.0.1:%d/project@%s", port, testImageDigest)
	if string(published.Ref) != want {
		t.Fatalf("ref = %q, want %q", published.Ref, want)
	}
	if published.discard == nil {
		t.Fatal("Publish did not transfer residue discard")
	}
	if len(manifestDeletes) != 0 {
		t.Fatalf("manifest deletes before discard = %v, want none", manifestDeletes)
	}
	if err := published.discard(t.Context()); err != nil {
		t.Fatal(err)
	}
	wantURL := fmt.Sprintf("http://127.0.0.1:%d/v2/project/manifests/%s", port, testImageDigest)
	if !slices.Equal(manifestDeletes, []string{wantURL}) {
		t.Fatalf("manifest deletes = %v, want exactly %q", manifestDeletes, wantURL)
	}
	if !slices.ContainsFunc(runner.specs, func(spec commandSpec) bool {
		return slices.Equal(spec.Args, []string{"image", "delete", want})
	}) {
		t.Fatal("discard did not remove the seeded digest reference")
	}
}

func TestApplePublishRestartsStoppedRetainedLocalRegistry(t *testing.T) {
	t.Parallel()
	const port = 5101
	const stoppedID = "stopped-registry-id"
	const token = "retained-token"
	stopped := registryContainer(stoppedID, token, port)
	stopped.Status.State = "stopped"
	var listed containerInspect
	listed.ID = stoppedID
	listed.Configuration.ID = stoppedID
	started := false
	runner := &recordingRunner{run: func(spec commandSpec) (commandOutput, error) {
		switch {
		case slices.Equal(spec.Args, []string{"list", "--all", "--format", "json"}):
			return containerInspectOutput(listed), nil
		case slices.Equal(spec.Args, []string{"inspect", stoppedID}):
			return containerInspectOutput(stopped), nil
		case slices.Equal(spec.Args, []string{"start", stoppedID}):
			stopped.Status.State = "running"
			started = true
			return commandOutput{}, nil
		case slices.Equal(spec.Args, []string{"image", "inspect", registryImage}):
			return inspectOutputFor(registryImage, registryImageDigest), nil
		case len(spec.Args) == 3 && spec.Args[0] == "image" && spec.Args[1] == "inspect":
			return inspectOutputFor(spec.Args[2], testImageDigest), nil
		default:
			return commandOutput{}, nil
		}
	}}
	backend := appleBackend{
		containerPath: "container", runner: runner, registryLockDir: t.TempDir(),
		probeRegistry: func(context.Context, string) error {
			return errors.New("registry is not running")
		},
		waitRegistry: func(context.Context, string) error { return nil },
	}
	published, err := backend.Publish(t.Context(), publishSpec{
		LocalRef: "project:local", Digest: testImageDigest,
		ImageName: "project", RefTag: "v2", LocalRegistryPort: port,
	})
	if err != nil {
		t.Fatalf("Publish: %v", err)
	}
	if !started {
		t.Fatal("Publish did not restart the stopped retained registry")
	}
	if published.cleanup != nil {
		t.Fatal("Publish claimed cleanup ownership of the restarted retained registry")
	}
	if published.release == nil {
		t.Fatal("Publish did not transfer the local-registry lease")
	}
	defer published.release() //nolint:errcheck // asserted by the lifecycle-specific tests
	for _, call := range runner.specs {
		if len(call.Args) > 0 && (call.Args[0] == "delete" || call.Args[0] == "run") {
			t.Fatalf("Publish replaced retained registry storage: %q", call.Args)
		}
	}
}

func TestApplePublishPreservesStoppedRegistryWhenRestartFails(t *testing.T) {
	t.Parallel()
	const port = 5101
	const id = "stopped-registry-id"
	stopped := registryContainer(id, "retained-token", port)
	stopped.Status.State = "stopped"
	var listed containerInspect
	listed.ID = id
	listed.Configuration.ID = id
	deleted := false
	runner := &recordingRunner{run: func(spec commandSpec) (commandOutput, error) {
		switch {
		case slices.Equal(spec.Args, []string{"list", "--all", "--format", "json"}):
			return containerInspectOutput(listed), nil
		case slices.Equal(spec.Args, []string{"inspect", id}):
			return containerInspectOutput(stopped), nil
		case slices.Equal(spec.Args, []string{"start", id}):
			return commandOutput{bytes: []byte("restart failed")}, errors.New("exit status 1")
		case len(spec.Args) > 0 && spec.Args[0] == "delete":
			deleted = true
			return commandOutput{}, nil
		default:
			return commandOutput{}, nil
		}
	}}
	published, err := (appleBackend{
		containerPath: "container", runner: runner, registryLockDir: t.TempDir(),
	}).Publish(
		t.Context(), publishSpec{
			LocalRef: "project:local", Digest: testImageDigest,
			ImageName: "project", RefTag: "v2", LocalRegistryPort: port,
		},
	)
	if err == nil || published.Ref != "" || deleted {
		t.Fatalf("Publish = %q, %v; deleted=%v, want preserved restart failure",
			published.Ref, err, deleted)
	}
}

// A build only reuses a retained registry: when the registry doesn't
// answer in time, or the build is canceled while it waits, the registry and
// its memory reservation stay for every recorded reference on the port.
func TestApplePublishKeepsRetainedRegistryWhenWaitFails(t *testing.T) {
	t.Parallel()
	const port = 5101
	const id = "stopped-registry-id"
	for _, tc := range []struct {
		name string
		wait func(ctx context.Context, cancel context.CancelFunc) error
	}{
		{name: "wait fails", wait: func(context.Context, context.CancelFunc) error {
			return errors.New("registry did not answer")
		}},
		{name: "wait canceled", wait: func(ctx context.Context, cancel context.CancelFunc) error {
			cancel()
			return ctx.Err()
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			stopped := registryContainer(id, "retained-token", port)
			stopped.Status.State = "stopped"
			var listed containerInspect
			listed.ID = id
			listed.Configuration.ID = id
			runner := &recordingRunner{run: func(spec commandSpec) (commandOutput, error) {
				switch {
				case slices.Equal(spec.Args, []string{"list", "--all", "--format", "json"}):
					return containerInspectOutput(listed), nil
				case slices.Equal(spec.Args, []string{"inspect", id}):
					return containerInspectOutput(stopped), nil
				case slices.Equal(spec.Args, []string{"start", id}):
					stopped.Status.State = "running"
					return commandOutput{}, nil
				default:
					return commandOutput{}, nil
				}
			}}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			lockDir := t.TempDir()
			memory := &fakeRegistryMemory{}
			published, err := (appleBackend{
				containerPath: "container", runner: runner,
				registryLockDir: lockDir, registryMemory: memory,
				probeRegistry: func(context.Context, string) error {
					return errors.New("registry is not running")
				},
				waitRegistry: func(waitCtx context.Context, _ string) error {
					return tc.wait(waitCtx, cancel)
				},
			}).Publish(ctx, publishSpec{
				LocalRef: "project:local", Digest: testImageDigest,
				ImageName: "project", RefTag: "v2", LocalRegistryPort: port,
			})
			if err == nil || !strings.Contains(err.Error(), "is not ready") || published.Ref != "" {
				t.Fatalf("Publish = %q, %v; want a not-ready refusal", published.Ref, err)
			}
			for _, call := range runner.specs {
				if call.Args[0] == "delete" {
					t.Fatalf("Publish deleted the retained registry: %q", call.Args)
				}
			}
			if want := []string{fmt.Sprintf("reserve %d", port)}; !slices.Equal(memory.calls, want) {
				t.Fatalf("registry memory calls = %q, want %q", memory.calls, want)
			}
			// Refuse at once rather than wait, so a held lease fails the test
			// instead of hanging it.
			release, err := acquireHostLease(t.Context(),
				filepath.Join(lockDir, fmt.Sprintf("%d.lock", port)), "local registry port",
				func() (func(), error) { return nil, errors.New("lease busy") })
			if err != nil {
				t.Fatalf("port lease still held after Publish: %v", err)
			}
			if err := release(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestApplePublishRejectsForeignLocalRegistry(t *testing.T) {
	t.Parallel()
	runner := &recordingRunner{run: func(spec commandSpec) (commandOutput, error) {
		if slices.Equal(spec.Args, []string{"list", "--all", "--format", "json"}) {
			return commandOutput{bytes: []byte("[]")}, nil
		}
		return commandOutput{}, nil
	}}
	published, err := (appleBackend{
		containerPath: "container", runner: runner, registryLockDir: t.TempDir(),
		probeRegistry: func(context.Context, string) error { return nil },
	}).Publish(t.Context(), publishSpec{
		LocalRef: "project:local", Digest: testImageDigest,
		ImageName: "project", RefTag: "v1", LocalRegistryPort: 5101,
	})
	if err == nil || !strings.Contains(err.Error(), "unmanaged service") ||
		published.Ref != "" {
		t.Fatalf("Publish = %q, %v; want unmanaged-registry rejection", published.Ref, err)
	}
	for _, spec := range runner.specs {
		if len(spec.Args) > 0 && (spec.Args[0] == "run" || spec.Args[0] == "image") {
			t.Fatalf("Publish used a foreign registry: %q", spec.Args)
		}
	}
}

func TestApplePublishCleansRegistryWhenPushFails(t *testing.T) {
	t.Parallel()
	const port = 5102
	runner := &managedRunner{next: func(_ context.Context, spec commandSpec) (commandOutput, error) {
		switch {
		case slices.Equal(spec.Args, []string{"list", "--all", "--format", "json"}):
			return commandOutput{bytes: []byte("[]")}, nil
		case slices.Equal(spec.Args, []string{"image", "inspect", registryImage}):
			return inspectOutputFor(registryImage, registryImageDigest), nil
		case len(spec.Args) >= 2 && spec.Args[0] == "image" && spec.Args[1] == "push":
			return commandOutput{bytes: []byte("push failed")}, errors.New("exit status 1")
		default:
			return commandOutput{}, nil
		}
	}}
	backend := appleBackend{
		containerPath: "container", runner: runner, registryLockDir: t.TempDir(),
		probeRegistry: func(context.Context, string) error {
			return errors.New("registry is not running")
		},
		waitRegistry: func(context.Context, string) error {
			return nil
		},
	}
	published, err := backend.Publish(t.Context(), publishSpec{
		LocalRef: "project:local", Digest: testImageDigest,
		ImageName: "project", RefTag: "v1", LocalRegistryPort: port,
	})
	if err == nil || published.Ref != "" {
		t.Fatalf("Publish = %q, %v; want failure and no consumable ref", published.Ref, err)
	}
	if runner.deletes != 1 {
		t.Fatal("push failure left the temporary registry running")
	}
	tagRef := taggedRef(runner.specs, "project:local")
	if !slices.ContainsFunc(runner.specs, func(spec commandSpec) bool {
		return slices.Equal(spec.Args, []string{"image", "delete", tagRef})
	}) {
		t.Fatal("push failure retained its temporary local publication tag")
	}
}

func TestApplePublishRemovesSeededImageWhenDigestProofFails(t *testing.T) {
	t.Parallel()
	const port = 5103
	digestRef := fmt.Sprintf("127.0.0.1:%d/project@%s", port, testImageDigest)
	wrongDigest := "sha256:" + strings.Repeat("c", 64)
	runner := &managedRunner{next: func(_ context.Context, spec commandSpec) (commandOutput, error) {
		switch {
		case slices.Equal(spec.Args, []string{"list", "--all", "--format", "json"}):
			return commandOutput{bytes: []byte("[]")}, nil
		case slices.Equal(spec.Args, []string{"image", "inspect", registryImage}):
			return inspectOutputFor(registryImage, registryImageDigest), nil
		case slices.Equal(spec.Args, []string{"image", "inspect", digestRef}):
			return inspectOutputFor(digestRef, wrongDigest), nil
		case len(spec.Args) == 3 && spec.Args[0] == "image" && spec.Args[1] == "inspect":
			return inspectOutputFor(spec.Args[2], testImageDigest), nil
		default:
			return commandOutput{}, nil
		}
	}}
	var manifestDeletes []string
	backend := appleBackend{
		containerPath: "container", runner: runner, registryLockDir: t.TempDir(),
		probeRegistry: func(context.Context, string) error {
			return errors.New("registry is not running")
		},
		waitRegistry: func(context.Context, string) error { return nil },
		deleteManifest: func(_ context.Context, url string) error {
			manifestDeletes = append(manifestDeletes, url)
			return nil
		},
	}
	published, err := backend.Publish(t.Context(), publishSpec{
		LocalRef: "project:local", Digest: testImageDigest,
		ImageName: "project", RefTag: "v1", LocalRegistryPort: port,
	})
	if err == nil || published.Ref != "" ||
		!strings.Contains(err.Error(), "does not match built digest") {
		t.Fatalf("Publish = %q, %v; want seeded-digest mismatch", published.Ref, err)
	}
	imageDeleteIndex := slices.IndexFunc(runner.specs, func(spec commandSpec) bool {
		return slices.Equal(spec.Args, []string{"image", "delete", digestRef})
	})
	if imageDeleteIndex == -1 {
		t.Fatal("digest-proof failure retained the seeded exact-digest image")
	}
	containerDeleteIndex := slices.IndexFunc(runner.specs, func(spec commandSpec) bool {
		return len(spec.Args) == 3 && spec.Args[0] == "delete"
	})
	if containerDeleteIndex != -1 && imageDeleteIndex > containerDeleteIndex {
		t.Fatal("residue discard ran after the owned registry was deleted")
	}
	if runner.deletes != 1 {
		t.Fatal("digest-proof failure left the owned temporary registry running")
	}
	if len(manifestDeletes) != 0 {
		t.Fatalf("manifest deletes = %v, want none for an owned registry", manifestDeletes)
	}
}

func TestApplePublishDeletesReusedRegistryManifestOnAmbiguousPushFailure(t *testing.T) {
	t.Parallel()
	const port = 5101
	const id = "runtime-registry-id"
	retained := registryContainer(id, "retained-token", port)
	var listed containerInspect
	listed.ID = id
	listed.Configuration.ID = id
	listed.Status.State = "running"
	runner := &recordingRunner{run: func(spec commandSpec) (commandOutput, error) {
		switch {
		case slices.Equal(spec.Args, []string{"list", "--all", "--format", "json"}):
			return containerInspectOutput(listed), nil
		case slices.Equal(spec.Args, []string{"inspect", id}):
			return containerInspectOutput(retained), nil
		case len(spec.Args) >= 2 && spec.Args[0] == "image" && spec.Args[1] == "push":
			return commandOutput{bytes: []byte("connection reset mid-push")}, errors.New("exit status 1")
		case len(spec.Args) == 3 && spec.Args[0] == "image" && spec.Args[1] == "inspect":
			return inspectOutputFor(spec.Args[2], testImageDigest), nil
		default:
			return commandOutput{}, nil
		}
	}}
	var manifestDeletes []string
	backend := appleBackend{
		containerPath: "container", runner: runner, registryLockDir: t.TempDir(),
		probeRegistry: func(context.Context, string) error { return nil },
		deleteManifest: func(_ context.Context, url string) error {
			manifestDeletes = append(manifestDeletes, url)
			return nil
		},
	}
	published, err := backend.Publish(t.Context(), publishSpec{
		LocalRef: "project:local", Digest: testImageDigest,
		ImageName: "project", RefTag: "v1", LocalRegistryPort: port,
	})
	if err == nil || published.Ref != "" {
		t.Fatalf("Publish = %q, %v; want push failure", published.Ref, err)
	}
	// A failed push may still have committed the manifest (the error can be
	// the response connection, not the upload), so the guarded delete runs;
	// 404 makes the never-committed case a no-op.
	wantURL := fmt.Sprintf("http://127.0.0.1:%d/v2/project/manifests/%s", port, testImageDigest)
	if !slices.Equal(manifestDeletes, []string{wantURL}) {
		t.Fatalf("manifest deletes = %v, want exactly %q", manifestDeletes, wantURL)
	}
	digestRef := fmt.Sprintf("127.0.0.1:%d/project@%s", port, testImageDigest)
	if slices.ContainsFunc(runner.specs, func(spec commandSpec) bool {
		return slices.Equal(spec.Args, []string{"image", "delete", digestRef})
	}) {
		t.Fatal("push failure deleted a digest image it never seeded")
	}
}

func TestApplePublishDiscardsResidueUnderTheLeaseWhenAPushPanics(t *testing.T) {
	t.Parallel()
	const port = 5105
	const id = "runtime-registry-id"
	retained := registryContainer(id, "retained-token", port)
	var listed containerInspect
	listed.ID = id
	listed.Configuration.ID = id
	listed.Status.State = "running"
	runner := &recordingRunner{run: func(spec commandSpec) (commandOutput, error) {
		switch {
		case slices.Equal(spec.Args, []string{"list", "--all", "--format", "json"}):
			return containerInspectOutput(listed), nil
		case slices.Equal(spec.Args, []string{"inspect", id}):
			return containerInspectOutput(retained), nil
		case len(spec.Args) >= 2 && spec.Args[0] == "image" && spec.Args[1] == "push":
			panic("push panicked")
		case len(spec.Args) == 3 && spec.Args[0] == "image" && spec.Args[1] == "inspect":
			return inspectOutputFor(spec.Args[2], testImageDigest), nil
		default:
			return commandOutput{}, nil
		}
	}}
	lockDir := t.TempDir()
	var manifestDeletes []string
	var leaseHeldAtDelete bool
	backend := appleBackend{
		containerPath: "container", runner: runner, registryLockDir: lockDir,
		probeRegistry: func(context.Context, string) error { return nil },
		deleteManifest: func(ctx context.Context, url string) error {
			manifestDeletes = append(manifestDeletes, url)
			release, err := acquireHostLease(ctx, filepath.Join(lockDir, fmt.Sprintf("%d.lock", port)), "local registry port",
				func() (func(), error) { return nil, errors.New("lease busy") })
			leaseHeldAtDelete = err != nil
			if err == nil {
				_ = release()
			}
			return nil
		},
	}
	func() {
		defer func() {
			if recover() == nil {
				t.Fatal("Publish returned past a panicking push")
			}
		}()
		_, _ = backend.Publish(t.Context(), publishSpec{
			LocalRef: "project:local", Digest: testImageDigest,
			ImageName: "project", RefTag: "v1", LocalRegistryPort: port,
		})
	}()
	wantURL := fmt.Sprintf("http://127.0.0.1:%d/v2/project/manifests/%s", port, testImageDigest)
	if !slices.Equal(manifestDeletes, []string{wantURL}) {
		t.Fatalf("manifest deletes after a panic = %v, want exactly %q", manifestDeletes, wantURL)
	}
	if !leaseHeldAtDelete {
		t.Fatal("the residue was discarded after the port lease was released")
	}
}

func TestApplePublishSkipsManifestDeleteWhenTagFails(t *testing.T) {
	t.Parallel()
	const port = 5101
	const id = "runtime-registry-id"
	retained := registryContainer(id, "retained-token", port)
	var listed containerInspect
	listed.ID = id
	listed.Configuration.ID = id
	listed.Status.State = "running"
	runner := &recordingRunner{run: func(spec commandSpec) (commandOutput, error) {
		switch {
		case slices.Equal(spec.Args, []string{"list", "--all", "--format", "json"}):
			return containerInspectOutput(listed), nil
		case slices.Equal(spec.Args, []string{"inspect", id}):
			return containerInspectOutput(retained), nil
		case len(spec.Args) >= 2 && spec.Args[0] == "image" && spec.Args[1] == "tag":
			return commandOutput{bytes: []byte("tag failed")}, errors.New("exit status 1")
		case len(spec.Args) == 3 && spec.Args[0] == "image" && spec.Args[1] == "inspect":
			return inspectOutputFor(spec.Args[2], testImageDigest), nil
		default:
			return commandOutput{}, nil
		}
	}}
	var manifestDeletes []string
	backend := appleBackend{
		containerPath: "container", runner: runner, registryLockDir: t.TempDir(),
		probeRegistry: func(context.Context, string) error { return nil },
		deleteManifest: func(_ context.Context, url string) error {
			manifestDeletes = append(manifestDeletes, url)
			return nil
		},
	}
	published, err := backend.Publish(t.Context(), publishSpec{
		LocalRef: "project:local", Digest: testImageDigest,
		ImageName: "project", RefTag: "v1", LocalRegistryPort: port,
	})
	if err == nil || published.Ref != "" {
		t.Fatalf("Publish = %q, %v; want tag failure", published.Ref, err)
	}
	if len(manifestDeletes) != 0 {
		t.Fatalf("manifest deletes = %v, want none before any push attempt", manifestDeletes)
	}
	digestRef := fmt.Sprintf("127.0.0.1:%d/project@%s", port, testImageDigest)
	if slices.ContainsFunc(runner.specs, func(spec commandSpec) bool {
		return slices.Equal(spec.Args, []string{"image", "delete", digestRef})
	}) {
		t.Fatal("tag failure deleted a digest image it never seeded")
	}
}

func TestApplePublishDeletesReusedRegistryManifestOnPostPushFailure(t *testing.T) {
	t.Parallel()
	const port = 5101
	const id = "runtime-registry-id"
	retained := registryContainer(id, "retained-token", port)
	var listed containerInspect
	listed.ID = id
	listed.Configuration.ID = id
	listed.Status.State = "running"
	runner := &recordingRunner{run: func(spec commandSpec) (commandOutput, error) {
		switch {
		case slices.Equal(spec.Args, []string{"list", "--all", "--format", "json"}):
			return containerInspectOutput(listed), nil
		case slices.Equal(spec.Args, []string{"inspect", id}):
			return containerInspectOutput(retained), nil
		case len(spec.Args) >= 2 && spec.Args[0] == "image" && spec.Args[1] == "pull":
			return commandOutput{bytes: []byte("pull refused")}, errors.New("exit status 1")
		case len(spec.Args) == 3 && spec.Args[0] == "image" && spec.Args[1] == "inspect":
			return inspectOutputFor(spec.Args[2], testImageDigest), nil
		default:
			return commandOutput{}, nil
		}
	}}
	var manifestDeletes []string
	backend := appleBackend{
		containerPath: "container", runner: runner, registryLockDir: t.TempDir(),
		probeRegistry: func(context.Context, string) error { return nil },
		deleteManifest: func(_ context.Context, url string) error {
			manifestDeletes = append(manifestDeletes, url)
			return nil
		},
	}
	published, err := backend.Publish(t.Context(), publishSpec{
		LocalRef: "project:local", Digest: testImageDigest,
		ImageName: "project", RefTag: "v1", LocalRegistryPort: port,
	})
	if err == nil || published.Ref != "" {
		t.Fatalf("Publish = %q, %v; want pull failure", published.Ref, err)
	}
	wantURL := fmt.Sprintf("http://127.0.0.1:%d/v2/project/manifests/%s", port, testImageDigest)
	if !slices.Equal(manifestDeletes, []string{wantURL}) {
		t.Fatalf("manifest deletes = %v, want exactly %q", manifestDeletes, wantURL)
	}
	digestRef := fmt.Sprintf("127.0.0.1:%d/project@%s", port, testImageDigest)
	for _, spec := range runner.specs {
		if slices.Equal(spec.Args, []string{"image", "delete", digestRef}) {
			t.Fatal("pull failure deleted a digest image it never seeded")
		}
		if len(spec.Args) > 0 && spec.Args[0] == "delete" {
			t.Fatalf("pull failure deleted the reused retained registry: %q", spec.Args)
		}
	}
}

func TestApplePublishRetainsResidueWhenReferenceRecordedOrLookupFails(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name        string
		recorded    bool
		lookupErr   error
		wantErrPart string
	}{
		{"recorded reference", true, nil, "does not match built digest"},
		{
			"lookup failure", false, errors.New("store closed"),
			"check recorded project-image reference",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			const port = 5101
			const id = "runtime-registry-id"
			digestRef := fmt.Sprintf("127.0.0.1:%d/project@%s", port, testImageDigest)
			wrongDigest := "sha256:" + strings.Repeat("c", 64)
			retained := registryContainer(id, "retained-token", port)
			var listed containerInspect
			listed.ID = id
			listed.Configuration.ID = id
			listed.Status.State = "running"
			runner := &recordingRunner{run: func(spec commandSpec) (commandOutput, error) {
				switch {
				case slices.Equal(spec.Args, []string{"list", "--all", "--format", "json"}):
					return containerInspectOutput(listed), nil
				case slices.Equal(spec.Args, []string{"inspect", id}):
					return containerInspectOutput(retained), nil
				case slices.Equal(spec.Args, []string{"image", "inspect", digestRef}):
					return inspectOutputFor(digestRef, wrongDigest), nil
				case len(spec.Args) == 3 && spec.Args[0] == "image" && spec.Args[1] == "inspect":
					return inspectOutputFor(spec.Args[2], testImageDigest), nil
				default:
					return commandOutput{}, nil
				}
			}}
			var manifestDeletes []string
			var lookups []string
			backend := appleBackend{
				containerPath: "container", runner: runner, registryLockDir: t.TempDir(),
				probeRegistry: func(context.Context, string) error { return nil },
				deleteManifest: func(_ context.Context, url string) error {
					manifestDeletes = append(manifestDeletes, url)
					return nil
				},
			}
			published, err := backend.Publish(t.Context(), publishSpec{
				LocalRef: "project:local", Digest: testImageDigest,
				ImageName: "project", RefTag: "v1", LocalRegistryPort: port,
				RefRecorded: func(_ context.Context, ref string) (bool, error) {
					lookups = append(lookups, ref)
					return tc.recorded, tc.lookupErr
				},
			})
			if err == nil || published.Ref != "" ||
				!strings.Contains(err.Error(), tc.wantErrPart) {
				t.Fatalf("Publish = %q, %v; want %q", published.Ref, err, tc.wantErrPart)
			}
			if !slices.Equal(lookups, []string{digestRef}) {
				t.Fatalf("recorded-reference lookups = %v, want exactly the published ref", lookups)
			}
			if len(manifestDeletes) != 0 {
				t.Fatalf("manifest deletes = %v, want retention", manifestDeletes)
			}
			for _, spec := range runner.specs {
				if slices.Equal(spec.Args, []string{"image", "delete", digestRef}) {
					t.Fatal("guard did not retain the possibly recorded digest image")
				}
			}
		})
	}
}

func TestApplePublishTransfersSeededImageDiscardBeforeReturning(t *testing.T) {
	t.Parallel()
	const port = 5104
	digestRef := fmt.Sprintf("127.0.0.1:%d/project@%s", port, testImageDigest)
	runner := &managedRunner{next: func(_ context.Context, spec commandSpec) (commandOutput, error) {
		switch {
		case slices.Equal(spec.Args, []string{"list", "--all", "--format", "json"}):
			return commandOutput{bytes: []byte("[]")}, nil
		case slices.Equal(spec.Args, []string{"image", "inspect", registryImage}):
			return inspectOutputFor(registryImage, registryImageDigest), nil
		case len(spec.Args) == 3 && spec.Args[0] == "image" && spec.Args[1] == "inspect":
			return inspectOutputFor(spec.Args[2], testImageDigest), nil
		default:
			return commandOutput{}, nil
		}
	}}
	var manifestDeletes []string
	backend := appleBackend{
		containerPath: "container", runner: runner, registryLockDir: t.TempDir(),
		probeRegistry: func(context.Context, string) error {
			return errors.New("registry is not running")
		},
		waitRegistry: func(context.Context, string) error { return nil },
		deleteManifest: func(_ context.Context, url string) error {
			manifestDeletes = append(manifestDeletes, url)
			return nil
		},
	}
	published, err := backend.Publish(t.Context(), publishSpec{
		LocalRef: "project:local", Digest: testImageDigest,
		ImageName: "project", RefTag: "v1", LocalRegistryPort: port,
	})
	if err != nil {
		t.Fatalf("Publish: %v", err)
	}
	if published.discard == nil {
		t.Fatal("Publish did not transfer residue discard")
	}
	if slices.ContainsFunc(runner.specs, func(spec commandSpec) bool {
		return slices.Equal(spec.Args, []string{"image", "delete", digestRef})
	}) {
		t.Fatal("Publish removed the seeded digest reference on success")
	}
	if err := published.discard(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(runner.specs, func(spec commandSpec) bool {
		return slices.Equal(spec.Args, []string{"image", "delete", digestRef})
	}) {
		t.Fatal("discard did not remove the seeded digest reference")
	}
	if len(manifestDeletes) != 0 {
		t.Fatalf("manifest deletes = %v, want none while the owned registry dies whole",
			manifestDeletes)
	}
}

func TestDeleteRegistryManifestAcceptsDisabledDeleteAsRetention(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		status  int
		wantErr bool
	}{
		{http.StatusAccepted, false},
		{http.StatusNotFound, false},
		{http.StatusMethodNotAllowed, false},
		{http.StatusInternalServerError, true},
	} {
		var method, path string
		server := httptest.NewServer(strayrequest.Ignore(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			method, path = r.Method, r.URL.Path
			w.WriteHeader(tc.status)
		})))
		err := deleteRegistryManifest(t.Context(), server.URL+"/v2/project/manifests/"+testImageDigest)
		server.Close()
		if (err != nil) != tc.wantErr {
			t.Fatalf("status %d: err = %v, wantErr %v", tc.status, err, tc.wantErr)
		}
		if method != http.MethodDelete || path != "/v2/project/manifests/"+testImageDigest {
			t.Fatalf("request = %s %s, want DELETE of the manifest path", method, path)
		}
	}
}

func TestTemporaryPublicationTagIsBuildUniqueAndBounded(t *testing.T) {
	t.Parallel()
	prefix := strings.Repeat("a", 128)
	first := temporaryPublicationTag(prefix, strings.Repeat("1", 32))
	second := temporaryPublicationTag(prefix, strings.Repeat("2", 32))
	if first == second || len(first) != 128 || len(second) != 128 ||
		!refTagPattern.MatchString(first) || !refTagPattern.MatchString(second) {
		t.Fatalf("temporary tags = %q/%q, want distinct valid bounded tags", first, second)
	}
}

func TestDeleteOwnedContainerRefusesForeignRuntimeInstance(t *testing.T) {
	t.Parallel()
	deleted := false
	runner := &recordingRunner{run: func(spec commandSpec) (commandOutput, error) {
		switch {
		case len(spec.Args) == 2 && spec.Args[0] == "inspect":
			return containerInspectOutput(tidyContainer(spec.Args[1], "foreign")), nil
		case len(spec.Args) == 3 && spec.Args[0] == "delete":
			deleted = true
			return commandOutput{}, nil
		default:
			return commandOutput{}, nil
		}
	}}
	err := (appleBackend{containerPath: "container", runner: runner}).
		deleteOwnedContainer(t.Context(), "runtime-generated-id", "ours")
	if err == nil || !strings.Contains(err.Error(), "refuse to delete unowned") {
		t.Fatalf("deleteOwnedContainer = %v, want ownership refusal", err)
	}
	if deleted {
		t.Fatal("ownership mismatch deleted a foreign runtime instance")
	}
}

func TestDeleteOwnedContainerAcceptsAutoRemovalAfterOwnershipCheck(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		output  string
		wantErr bool
	}{
		{
			name: "runtime reports exact id absent",
			output: `Error: internalError: "failed to delete container" (` +
				`cause: "notFound: \"container with ID runtime-generated-id not found\"")`,
		},
		{
			name:    "unrelated delete failure remains visible",
			output:  "Error: internalError: storage not found",
			wantErr: true,
		},
		{
			name: "different container id remains visible",
			output: `Error: internalError: "failed to delete container" (` +
				`cause: "notFound: \"container with ID other-id not found\"")`,
			wantErr: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runner := &recordingRunner{run: func(spec commandSpec) (commandOutput, error) {
				switch {
				case len(spec.Args) == 2 && spec.Args[0] == "inspect":
					return containerInspectOutput(
						tidyContainer(spec.Args[1], "ours"),
					), nil
				case len(spec.Args) == 3 && spec.Args[0] == "delete":
					return commandOutput{bytes: []byte(tc.output)}, errors.New("delete failed")
				default:
					return commandOutput{}, nil
				}
			}}
			err := (appleBackend{containerPath: "container", runner: runner}).
				deleteOwnedContainer(t.Context(), "runtime-generated-id", "ours")
			if (err != nil) != tc.wantErr {
				t.Fatalf("deleteOwnedContainer error = %v, wantErr %v", err, tc.wantErr)
			}
		})
	}
}

func TestApplePublishBuildRecordHook(t *testing.T) {
	t.Parallel()
	const port = 5109
	lockDir := t.TempDir()
	db1 := filepath.Join(lockDir, "db1.db")
	db2 := filepath.Join(lockDir, "db2.db")

	// Starting build produces a hook that writes the new registry's owner and db1.
	runner := &managedRunner{next: func(_ context.Context, spec commandSpec) (commandOutput, error) {
		switch {
		case slices.Equal(spec.Args, []string{"list", "--all", "--format", "json"}):
			return commandOutput{bytes: []byte("[]")}, nil
		case slices.Equal(spec.Args, []string{"image", "inspect", registryImage}):
			return inspectOutputFor(registryImage, registryImageDigest), nil
		case len(spec.Args) == 3 && spec.Args[0] == "image" && spec.Args[1] == "inspect":
			return inspectOutputFor(spec.Args[2], testImageDigest), nil
		default:
			return commandOutput{}, nil
		}
	}}
	backend := appleBackend{
		containerPath: "container", runner: runner, registryLockDir: lockDir,
		probeRegistry: func(context.Context, string) error { return errors.New("not running") },
		waitRegistry:  func(context.Context, string) error { return nil },
	}
	published, err := backend.Publish(t.Context(), publishSpec{
		LocalRef: "project:local", Digest: testImageDigest,
		ImageName: "project", RefTag: "v1", LocalRegistryPort: port,
	})
	if err != nil {
		t.Fatalf("starting Publish: %v", err)
	}
	if published.recordBuild == nil {
		t.Fatal("starting Publish returned nil recordBuild hook")
	}
	if err := published.recordBuild(db1); err != nil {
		t.Fatalf("recordBuild(db1): %v", err)
	}
	if err := published.release(); err != nil {
		t.Fatal(err)
	}
	var startedID, startedToken string
	for id, tok := range runner.containers {
		startedID, startedToken = id, tok
	}
	rec, err := readRegistryBuildRecord(lockDir, port)
	if err != nil {
		t.Fatalf("readRegistryBuildRecord: %v", err)
	}
	if rec.Owner != startedToken || !slices.Equal(rec.Databases, []string{db1}) {
		t.Fatalf("record after start = %+v, want owner %q and [%s]", rec, startedToken, db1)
	}

	// Reuse build appends db2 and keeps the single registry.
	retained := registryContainer(startedID, startedToken, port)
	var listed containerInspect
	listed.ID = startedID
	listed.Configuration.ID = startedID
	listed.Status.State = "running"
	reuseRunner := &recordingRunner{run: func(spec commandSpec) (commandOutput, error) {
		switch {
		case slices.Equal(spec.Args, []string{"list", "--all", "--format", "json"}):
			return containerInspectOutput(listed), nil
		case slices.Equal(spec.Args, []string{"inspect", startedID}):
			return containerInspectOutput(retained), nil
		case len(spec.Args) == 3 && spec.Args[0] == "image" && spec.Args[1] == "inspect":
			return inspectOutputFor(spec.Args[2], testImageDigest), nil
		default:
			return commandOutput{}, nil
		}
	}}
	reuseBackend := appleBackend{
		containerPath: "container", runner: reuseRunner, registryLockDir: lockDir,
		probeRegistry: func(context.Context, string) error { return nil },
	}
	reused, err := reuseBackend.Publish(t.Context(), publishSpec{
		LocalRef: "project:local", Digest: testImageDigest,
		ImageName: "project", RefTag: "v2", LocalRegistryPort: port,
	})
	if err != nil {
		t.Fatalf("reuse Publish: %v", err)
	}
	if err := reused.recordBuild(db2); err != nil {
		t.Fatalf("recordBuild(db2): %v", err)
	}
	if err := reused.release(); err != nil {
		t.Fatal(err)
	}
	rec, err = readRegistryBuildRecord(lockDir, port)
	if err != nil {
		t.Fatal(err)
	}
	if rec.Owner != startedToken || !slices.Equal(rec.Databases, []string{db1, db2}) {
		t.Fatalf("record after reuse = %+v, want owner %q and [%s %s]", rec, startedToken, db1, db2)
	}

	// Shared registry Publish sets no build-record hook.
	shared, err := reuseBackend.Publish(t.Context(), publishSpec{
		LocalRef: "project:local", Digest: testImageDigest,
		ImageName: "project", RefTag: "v3", Registry: "ghcr.io/acme",
	})
	if err != nil {
		t.Fatalf("shared Publish: %v", err)
	}
	if shared.recordBuild != nil {
		t.Fatal("shared registry Publish set a recordBuild hook")
	}
}

func TestAppleBuildGivesAnAgentBaseOnlyTheProxyArguments(t *testing.T) {
	t.Parallel()
	for _, agentBase := range []bool{false, true} {
		runner := &recordingRunner{}
		spec := testBuildSpec()
		spec.BuildProxy = "http://192.168.64.1:53536"
		spec.AgentBase = agentBase
		if err := (appleBackend{containerPath: "container", runner: runner, registryLockDir: t.TempDir()}).Build(t.Context(), spec); err != nil {
			t.Fatal(err)
		}
		var buildArgs []string
		for _, command := range runner.specs {
			if len(command.Args) > 0 && command.Args[0] == "build" {
				for index, arg := range command.Args {
					if arg == "--build-arg" && index+1 < len(command.Args) {
						name, _, _ := strings.Cut(command.Args[index+1], "=")
						buildArgs = append(buildArgs, name)
					}
				}
			}
		}
		want := []string{"HTTP_PROXY", "HTTPS_PROXY"}
		if !agentBase {
			want = append(want, "BASE_IMAGE", "BASE_DIGEST", "PROJECT_REPOSITORY",
				"PROJECT_REPOSITORY_ID", "PROJECT_COMMIT", "PROJECT_RECIPE_DIGEST")
		}
		if !slices.Equal(buildArgs, want) {
			t.Fatalf("agent base %t: build arguments = %q, want %q", agentBase, buildArgs, want)
		}
	}
}
