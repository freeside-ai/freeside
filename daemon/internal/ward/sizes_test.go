package ward

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
)

var testContainerSize = DefaultLaunchSize(LaunchConformance)

func TestCreateContainerArgsDeclareTheSize(t *testing.T) {
	t.Parallel()
	for _, class := range AllLaunchClasses {
		spec := ContainerSpec{
			Name: "freeside-size", Image: "example.test/img@sha256:" + strings.Repeat("a", 64),
			NetworkDisabled: true, Size: DefaultLaunchSize(class),
		}
		args, err := createContainerArgs(spec)
		if err != nil {
			t.Fatalf("%s: %v", class, err)
		}
		want := SizeArgs(spec.Size)
		at := slices.Index(args, "--cpus")
		if at < 0 || !slices.Equal(args[at:at+len(want)], want) {
			t.Fatalf("%s: args %q do not declare %q", class, args, want)
		}
		if end := slices.Index(args, "--"); at > end {
			t.Fatalf("%s: size flags follow the positional terminator: %q", class, args)
		}
	}
	if got := SizeArgs(ContainerSize{CPUs: 6, MemoryMiB: 3072}); !slices.Equal(got,
		[]string{"--cpus", "6", "--memory", "3072M"}) {
		t.Fatalf("SizeArgs = %q", got)
	}
}

func TestCreateContainerArgsRefuseAnUnsizedSpec(t *testing.T) {
	t.Parallel()
	for name, size := range map[string]ContainerSize{
		"zero":                    {},
		"no cpus":                 {MemoryMiB: 1024},
		"no memory":               {CPUs: 4},
		"negative":                {CPUs: -1, MemoryMiB: 1024},
		"below the runtime floor": {CPUs: 1, MemoryMiB: minContainerMemoryMiB - 1},
	} {
		spec := ContainerSpec{
			Name: "freeside-unsized", Image: "example.test/img@sha256:" + strings.Repeat("a", 64),
			NetworkDisabled: true, Size: size,
		}
		if _, err := createContainerArgs(spec); !errors.Is(err, ErrInvalidContainerSize) {
			t.Fatalf("%s: err = %v, want ErrInvalidContainerSize", name, err)
		}
	}
}

func TestDecodeInspectReportsRealizedResources(t *testing.T) {
	t.Parallel()
	withResources := cliContainer{Configuration: cliConfiguration{
		Resources: &cliResources{CPUs: new(4), MemoryInBytes: new(int64(2048 << 20))},
	}}
	rep := withResources.toReport()
	if !rep.ResourcesObserved || !realizedSize(rep, ContainerSize{CPUs: 4, MemoryMiB: 2048}) {
		t.Fatalf("report = %+v, want 4 CPUs and 2048 MiB observed", rep)
	}
	if realizedSize(rep, ContainerSize{CPUs: 4, MemoryMiB: 1024}) {
		t.Fatal("a different memory size matched")
	}
	omitted := cliContainer{Configuration: cliConfiguration{
		Resources: &cliResources{CPUs: new(4)},
	}}
	if rep := omitted.toReport(); rep.ResourcesObserved || realizedSize(rep, ContainerSize{}) {
		t.Fatalf("an omitted memory field was observed: %+v", rep)
	}
}

func TestParseRuntimeVersion(t *testing.T) {
	t.Parallel()
	got, err := ParseRuntimeVersion([]byte("container CLI version 1.1.0 (build: release, commit: 5973b9c)\n"))
	if err != nil || got != "apple-container 1.1.0" {
		t.Fatalf("version = %q, %v", got, err)
	}
	if _, ok := VMOverheadMiB(got); !ok {
		t.Fatalf("the reference runtime %q has no recorded overhead", got)
	}
	for _, out := range []string{"", "container CLI version", "1.1.0", "podman version 5.0.0"} {
		if v, err := ParseRuntimeVersion([]byte(out)); err == nil {
			t.Errorf("%q parsed as %q", out, v)
		}
	}
}

func TestSuiteFullAndPreJobCreateEveryContainerAtTheConformanceSize(t *testing.T) {
	t.Parallel()
	s, rt := newSuiteTest(t)
	scriptHappyProbes(s, rt)
	created := sizesClaimsCapture(rt)
	if err := s.Full(context.Background()); err != nil {
		t.Fatalf("Full = %v, want nil", err)
	}
	preJob, preJobRuntime := newSuiteTest(t)
	preJobCreated := sizesClaimsCapture(preJobRuntime)
	if err := preJob.PreJob(context.Background()); err != nil {
		t.Fatalf("PreJob = %v, want nil", err)
	}
	if len(*preJobCreated) == 0 {
		t.Fatal("PreJob created no container")
	}
	*created = append(*created, *preJobCreated...)
	if len(*created) == 0 {
		t.Fatal("the suite created no container")
	}
	for _, spec := range *created {
		if spec.Size != DefaultLaunchSize(LaunchConformance) {
			t.Errorf("%s created at %s, want the conformance size %s",
				spec.Name, spec.Size, DefaultLaunchSize(LaunchConformance))
		}
	}
}

func TestCredentialManifestProbeRunsAtTheConformanceSize(t *testing.T) {
	t.Parallel()
	rt := newFakeRuntime(t)
	created := sizesClaimsCapture(rt)
	_ = InspectCredentialVolumeManifest(
		context.Background(), rt, "registry.test/exporter", preflightCredentialVolume,
		CredentialManifestSetupToken, func(context.Context, RuntimeResourceNames) error { return nil },
	)
	if len(*created) != 1 {
		t.Fatalf("created %d containers, want the one probe", len(*created))
	}
	if got := (*created)[0].Size; got != DefaultLaunchSize(LaunchConformance) {
		t.Fatalf("probe created at %s, want the conformance size %s", got, DefaultLaunchSize(LaunchConformance))
	}
}

func sizesClaimsCapture(rt *fakeRuntime) *[]ContainerSpec {
	var created []ContainerSpec
	rt.onCreateContainer = func(spec ContainerSpec) error {
		created = append(created, spec)
		return nil
	}
	return &created
}
