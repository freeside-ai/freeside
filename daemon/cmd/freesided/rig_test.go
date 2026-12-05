package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/daemoncompose"
	"github.com/freeside-ai/freeside/daemon/internal/daemonlock"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec/claude"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/strayrequest"
	"github.com/freeside-ai/freeside/daemon/internal/ward"
	"github.com/freeside-ai/freeside/daemon/internal/wardname"
	"github.com/freeside-ai/freeside/daemon/migrations"
)

type fakeRigHost struct {
	prodMode       executionMode
	prodRunning    bool
	prodErr        error
	prodProbed     []string
	live           bool
	liveByAddr     map[string]bool // when set, overrides live per probed address
	description    string
	containers     map[string]bool
	volumes        map[string]bool
	networks       map[string]bool
	runtimeCLI     bool
	inspected      []string
	deleted        []string
	probed         []string
	migrates       []bool // the migrate argument of each review-journal recovery
	recoverReviews func(context.Context, string, daemonlock.RigManifest) error
	reapedProbes   []string
	reapErr        error
}

// ReapLineupProbeNetworks deletes each present network of the lineup probe
// shape, as the real reap does for one whose labels bind it to its name.
func (h *fakeRigHost) ReapLineupProbeNetworks(_ context.Context, _ string, networks []string) error {
	if h.reapErr != nil {
		return h.reapErr
	}
	for _, name := range networks {
		if _, ok := wardname.LineupProbeNetworkSlice(name); ok && h.networks[name] {
			h.reapedProbes = append(h.reapedProbes, name)
			delete(h.networks, name)
		}
	}
	return nil
}

func (h *fakeRigHost) RecoverReviewResources(
	ctx context.Context, executable string, manifest daemonlock.RigManifest, migrate bool,
) error {
	h.migrates = append(h.migrates, migrate)
	if h.recoverReviews != nil {
		return h.recoverReviews(ctx, executable, manifest)
	}
	return nil
}

func (h *fakeRigHost) ProbeDaemon(
	_ context.Context, address string,
) (string, bool, error) {
	h.probed = append(h.probed, address)
	if h.liveByAddr != nil {
		return h.description, h.liveByAddr[address], nil
	}
	return h.description, h.live, nil
}

func (h *fakeRigHost) ProdExecution(_ context.Context, dbPath string) (executionMode, bool, error) {
	h.prodProbed = append(h.prodProbed, dbPath)
	return h.prodMode, h.prodRunning, h.prodErr
}

func (h *fakeRigHost) PresentContainers(
	_ context.Context, _ string, names []string,
) ([]string, error) {
	h.inspected = append(h.inspected, names...)
	var present []string
	for _, name := range names {
		if h.containers[name] {
			present = append(present, name)
		}
	}
	return present, nil
}

func (h *fakeRigHost) DeleteContainers(
	_ context.Context, _ string, names []string,
) error {
	h.inspected = append(h.inspected, names...)
	for _, name := range names {
		if !h.containers[name] {
			continue
		}
		h.deleted = append(h.deleted, name)
		delete(h.containers, name)
	}
	return nil
}

func (h *fakeRigHost) PresentPersistentResources(
	_ context.Context, _ string, volumes, networks []string,
) ([]string, []string, error) {
	var presentVolumes, presentNetworks []string
	for _, name := range volumes {
		if h.volumes[name] {
			presentVolumes = append(presentVolumes, name)
		}
	}
	for _, name := range networks {
		if h.networks[name] {
			presentNetworks = append(presentNetworks, name)
		}
	}
	return presentVolumes, presentNetworks, nil
}

func (h *fakeRigHost) RuntimeCLIActive(context.Context, string) (bool, error) {
	return h.runtimeCLI, nil
}

func rigCommandRoots(t *testing.T) (stateRoot, seedRoot, databasePath string) {
	t.Helper()
	root := t.TempDir()
	t.Setenv("HOME", filepath.Join(root, "home"))
	stateRoot = filepath.Join(root, "state")
	seedRoot = filepath.Join(root, "seed")
	databasePath = filepath.Join(stateRoot, "freeside.db")
	return stateRoot, seedRoot, databasePath
}

func rigHoldArgs(stateRoot, seedRoot, databasePath string) []string {
	return []string{
		"-state-root", stateRoot, "-db", databasePath,
		"-listen", "127.0.0.1:8677", "-seed-root", seedRoot,
	}
}

//nolint:paralleltest // Serial: rigCommandRoots sets HOME with t.Setenv.
func TestRigHoldRefusesListeningDaemonsBeforeReturningLease(t *testing.T) {
	tests := []struct {
		name string
		host *fakeRigHost
		want string
	}{
		{name: "listener", host: &fakeRigHost{live: true, description: "freesided version=test"}, want: `listen address "127.0.0.1:8677" is already occupied`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			stateRoot, seedRoot, databasePath := rigCommandRoots(t)
			var stdout, stderr bytes.Buffer
			err := runRigHoldWithLeaseRoot(
				context.Background(), rigHoldArgs(stateRoot, seedRoot, databasePath),
				&stdout, &stderr, tt.host, filepath.Join(filepath.Dir(stateRoot), "rig-locks"),
			)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("hold error = %v, want %q", err, tt.want)
			}
			if _, err := daemonlock.ReadRigManifest(stateRoot); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("refused hold left manifest: %v", err)
			}
		})
	}
}

// TestRigHoldLeavesALoadedProdAlone pins #2080: prod serves its own database
// and listener, so a loaded prod, even one with a driver, is no conflict for
// the lease. The deputy's composition preflight checks prod's driver.
//
//nolint:paralleltest // Serial: rigCommandRoots sets HOME with t.Setenv.
func TestRigHoldLeavesALoadedProdAlone(t *testing.T) {
	stateRoot, seedRoot, databasePath := rigCommandRoots(t)
	host := &fakeRigHost{prodRunning: true, prodMode: executionClaude}
	ctx, cancel := context.WithCancelCause(context.Background())
	cancel(errRigCleanRelease)
	var stdout bytes.Buffer
	if err := runRigHoldWithLeaseRoot(
		ctx, rigHoldArgs(stateRoot, seedRoot, databasePath),
		&stdout, ioDiscard{}, host, filepath.Join(filepath.Dir(stateRoot), "rig-locks"),
	); err != nil {
		t.Fatalf("hold with a loaded prod: %v", err)
	}
	var output daemoncompose.RigHoldOutput
	if err := json.Unmarshal(stdout.Bytes(), &output); err != nil || output.Token == "" {
		t.Fatalf("hold with a loaded prod published %q (%v), want an acquisition", stdout.String(), err)
	}
	if len(host.prodProbed) != 0 {
		t.Fatalf("rig hold probed prod's execution at %v", host.prodProbed)
	}
}

//nolint:paralleltest // Serial: rigCommandRoots sets HOME with t.Setenv.
func TestRigHoldProbesCanonicalListener(t *testing.T) {
	stateRoot, seedRoot, databasePath := rigCommandRoots(t)
	host := &fakeRigHost{live: true, description: "listener"}
	args := rigHoldArgs(stateRoot, seedRoot, databasePath)
	args[5] = "localhost:8677"
	var stdout, stderr bytes.Buffer
	err := runRigHoldWithLeaseRoot(
		context.Background(), args, &stdout, &stderr, host,
		filepath.Join(filepath.Dir(stateRoot), "rig-locks"),
	)
	if err == nil {
		t.Fatal("hold accepted a live listener")
	}
	if len(host.probed) != 1 || host.probed[0] == "localhost:8677" {
		t.Fatalf("probed addresses = %v, want one resolved listener", host.probed)
	}
}

//nolint:paralleltest // Serial: rigCommandRoots sets HOME with t.Setenv.
func TestRigHoldProbesLoopbackTwinForTailscaleListener(t *testing.T) {
	tailscaleArgs := func(stateRoot, seedRoot, databasePath string) []string {
		return []string{
			"-state-root", stateRoot, "-db", databasePath,
			"-listen", "100.64.0.1:8677", "-seed-root", seedRoot,
		}
	}

	t.Run("occupied twin refuses the lease", func(t *testing.T) {
		stateRoot, seedRoot, databasePath := rigCommandRoots(t)
		host := &fakeRigHost{
			description: "listener",
			liveByAddr:  map[string]bool{"127.0.0.1:8677": true},
		}
		var stdout, stderr bytes.Buffer
		err := runRigHoldWithLeaseRoot(
			context.Background(), tailscaleArgs(stateRoot, seedRoot, databasePath),
			&stdout, &stderr, host, filepath.Join(filepath.Dir(stateRoot), "rig-locks"),
		)
		if err == nil || !strings.Contains(err.Error(), `loopback listen address "127.0.0.1:8677" is already occupied`) {
			t.Fatalf("hold error = %v, want an occupied loopback twin", err)
		}
		if !slices.Equal(host.probed, []string{"100.64.0.1:8677", "127.0.0.1:8677"}) {
			t.Fatalf("probed = %v, want the primary then the loopback twin", host.probed)
		}
		if _, err := daemonlock.ReadRigManifest(stateRoot); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("refused hold left manifest: %v", err)
		}
	})

	t.Run("idle twin probes both then holds", func(t *testing.T) {
		stateRoot, seedRoot, databasePath := rigCommandRoots(t)
		host := &fakeRigHost{}
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		t.Cleanup(func() {
			recovery, err := daemonlock.AcquireStaleRig(stateRoot)
			if errors.Is(err, os.ErrNotExist) {
				return
			}
			if err != nil {
				t.Errorf("acquire interrupted rig for cleanup: %v", err)
				return
			}
			if err := recovery.Close(); err != nil {
				t.Errorf("close interrupted rig for cleanup: %v", err)
			}
		})
		var stdout, stderr bytes.Buffer
		if err := runRigHoldWithLeaseRoot(
			ctx, tailscaleArgs(stateRoot, seedRoot, databasePath),
			&stdout, &stderr, host, filepath.Join(filepath.Dir(stateRoot), "rig-locks"),
		); err != nil {
			t.Fatalf("hold with idle twin: %v", err)
		}
		if !slices.Equal(host.probed, []string{"100.64.0.1:8677", "127.0.0.1:8677"}) {
			t.Fatalf("probed = %v, want the primary then the loopback twin", host.probed)
		}
	})

	t.Run("loopback lease probes once", func(t *testing.T) {
		stateRoot, seedRoot, databasePath := rigCommandRoots(t)
		host := &fakeRigHost{}
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		t.Cleanup(func() {
			recovery, err := daemonlock.AcquireStaleRig(stateRoot)
			if errors.Is(err, os.ErrNotExist) {
				return
			}
			if err != nil {
				t.Errorf("acquire interrupted rig for cleanup: %v", err)
				return
			}
			if err := recovery.Close(); err != nil {
				t.Errorf("close interrupted rig for cleanup: %v", err)
			}
		})
		var stdout, stderr bytes.Buffer
		if err := runRigHoldWithLeaseRoot(
			ctx, rigHoldArgs(stateRoot, seedRoot, databasePath),
			&stdout, &stderr, host, filepath.Join(filepath.Dir(stateRoot), "rig-locks"),
		); err != nil {
			t.Fatalf("hold with loopback lease: %v", err)
		}
		if !slices.Equal(host.probed, []string{"127.0.0.1:8677"}) {
			t.Fatalf("probed = %v, want only the loopback listener", host.probed)
		}
	})
}

//nolint:paralleltest // Serial: rigCommandRoots sets HOME with t.Setenv.
func TestRigHoldWritesAcquisitionBeforeWaitingAndPreservesManifestOnInterrupt(t *testing.T) {
	stateRoot, seedRoot, databasePath := rigCommandRoots(t)
	t.Cleanup(func() {
		recovery, err := daemonlock.AcquireStaleRig(stateRoot)
		if errors.Is(err, os.ErrNotExist) {
			return
		}
		if err != nil {
			t.Errorf("acquire interrupted rig for test cleanup: %v", err)
			return
		}
		if err := recovery.Close(); err != nil {
			t.Errorf("close interrupted rig during test cleanup: %v", err)
		}
	})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var stdout, stderr bytes.Buffer
	if err := runRigHoldWithLeaseRoot(
		ctx, rigHoldArgs(stateRoot, seedRoot, databasePath),
		&stdout, &stderr, &fakeRigHost{}, filepath.Join(filepath.Dir(stateRoot), "rig-locks"),
	); err != nil {
		t.Fatal(err)
	}
	var output daemoncompose.RigHoldOutput
	if err := json.Unmarshal(stdout.Bytes(), &output); err != nil {
		t.Fatalf("decode acquisition: %v", err)
	}
	if output.Token == "" || output.Manifest.Resources.StateRoot == "" {
		t.Fatalf("acquisition = %#v, want token and manifest", output)
	}
	if _, err := daemonlock.ReadRigManifest(stateRoot); err != nil {
		t.Fatalf("interrupted hold did not preserve a stale manifest: %v", err)
	}
}

//nolint:paralleltest // Serial: rigCommandRoots sets HOME with t.Setenv.
func TestRigHoldCleanReleaseRemovesManifest(t *testing.T) {
	stateRoot, seedRoot, databasePath := rigCommandRoots(t)
	ctx, cancel := context.WithCancelCause(context.Background())
	cancel(errRigCleanRelease)
	var stdout, stderr bytes.Buffer
	if err := runRigHoldWithLeaseRoot(
		ctx, rigHoldArgs(stateRoot, seedRoot, databasePath),
		&stdout, &stderr, &fakeRigHost{}, filepath.Join(filepath.Dir(stateRoot), "rig-locks"),
	); err != nil {
		t.Fatal(err)
	}
	if _, err := daemonlock.ReadRigManifest(stateRoot); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("clean release left manifest: %v", err)
	}
}

//nolint:paralleltest // Serial: rigCommandRoots sets HOME with t.Setenv.
func TestRigHoldRefusesAProcessHoldingTheDatabase(t *testing.T) {
	stateRoot, seedRoot, databasePath := rigCommandRoots(t)
	if err := os.MkdirAll(stateRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	databaseLock, err := daemonlock.Acquire(databasePath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = databaseLock.Close() })
	var stdout, stderr bytes.Buffer
	err = runRigHoldWithLeaseRoot(
		context.Background(), rigHoldArgs(stateRoot, seedRoot, databasePath),
		&stdout, &stderr, &fakeRigHost{}, filepath.Join(filepath.Dir(stateRoot), "rig-locks"),
	)
	if !errors.Is(err, daemonlock.ErrAlreadyRunning) {
		t.Fatalf("database-holder refusal = %v, want ErrAlreadyRunning", err)
	}
	if _, err := daemonlock.ReadRigManifest(stateRoot); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("database-holder refusal left manifest: %v", err)
	}
}

func acquireBoundRig(
	t *testing.T, invocations ...domain.InvocationID,
) (stateRoot string, lease *daemonlock.RigLease, tokenFile string, names []string) {
	t.Helper()
	stateRoot, seedRoot, databasePath := rigCommandRoots(t)
	lease, err := daemonlock.AcquireRig(daemonlock.RigAcquireConfig{
		Owner:     daemonlock.RigOwner{User: "operator", Host: "host", PID: os.Getpid()},
		StateRoot: stateRoot, DatabasePath: databasePath,
		ListenAddress: "127.0.0.1:8677", SeedRoot: seedRoot,
		LeaseRoot: filepath.Join(filepath.Dir(stateRoot), "rig-locks"),
	})
	if err != nil {
		t.Fatal(err)
	}
	var volumes, networks []string
	for _, invocation := range invocations {
		resources := ward.RuntimeResourceNamesFor(claude.RunIDFor(invocation))
		names = append(names, resources.Containers...)
		names = append(names, ward.PreJobContainerNameForInvocation(invocation))
		volumes = append(volumes, resources.Volumes...)
		networks = append(networks, resources.Networks...)
	}
	manifest, err := daemonlock.BindRigRuntimeResources(
		stateRoot, lease.Token(), names, volumes, networks,
	)
	if err != nil {
		t.Fatal(err)
	}
	names = manifest.Resources.Containers
	tokenFile = filepath.Join(t.TempDir(), "rig.json")
	body, err := json.Marshal(daemoncompose.RigHoldOutput{Token: lease.Token(), Manifest: lease.Manifest()})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tokenFile, body, 0o600); err != nil {
		t.Fatal(err)
	}
	return stateRoot, lease, tokenFile, names
}

//nolint:paralleltest // Serial: rigCommandRoots sets HOME with t.Setenv.
func TestRunRigBindRecordsPreJobContainer(t *testing.T) {
	stateRoot, seedRoot, databasePath := rigCommandRoots(t)
	lease, err := daemonlock.AcquireRig(daemonlock.RigAcquireConfig{
		Owner:     daemonlock.RigOwner{User: "operator", Host: "host", PID: os.Getpid()},
		StateRoot: stateRoot, DatabasePath: databasePath,
		ListenAddress: "127.0.0.1:8677", SeedRoot: seedRoot,
		LeaseRoot: filepath.Join(filepath.Dir(stateRoot), "rig-locks"),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = lease.Close() })
	tokenFile := filepath.Join(t.TempDir(), "rig.json")
	body, err := json.Marshal(daemoncompose.RigHoldOutput{Token: lease.Token(), Manifest: lease.Manifest()})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tokenFile, body, 0o600); err != nil {
		t.Fatal(err)
	}
	invocationID := domain.InvocationID("inv-implement")
	var output bytes.Buffer
	if err := runRigBind([]string{
		"-state-root", stateRoot, "-token-file", tokenFile,
		"-invocation", string(invocationID),
	}, &output, ioDiscard{}); err != nil {
		t.Fatal(err)
	}
	var manifest daemonlock.RigManifest
	if err := json.Unmarshal(output.Bytes(), &manifest); err != nil {
		t.Fatal(err)
	}
	want := ward.PreJobContainerNameForInvocation(invocationID)
	if !slices.Contains(manifest.Resources.Containers, want) {
		t.Fatalf("bound containers = %v, want pre-job probe %q", manifest.Resources.Containers, want)
	}
}

func assertVolumeResiduePreservesGlobalGate(
	t *testing.T, resources ward.RuntimeResourceNames, residualVolume string,
) {
	t.Helper()
	stateRoot, seedRoot, databasePath := rigCommandRoots(t)
	root := filepath.Dir(stateRoot)
	leaseRoot := filepath.Join(root, "rig-locks")
	lease, err := daemonlock.AcquireRig(daemonlock.RigAcquireConfig{
		Owner:     daemonlock.RigOwner{User: "operator", Host: "host", PID: os.Getpid()},
		StateRoot: stateRoot, DatabasePath: databasePath,
		ListenAddress: "127.0.0.1:8677", SeedRoot: seedRoot, LeaseRoot: leaseRoot,
	})
	if err != nil {
		t.Fatal(err)
	}
	tokenFile := filepath.Join(t.TempDir(), "rig.json")
	body, err := json.Marshal(daemoncompose.RigHoldOutput{Token: lease.Token(), Manifest: lease.Manifest()})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tokenFile, body, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := daemoncompose.BindRigRuntimeResources(stateRoot, tokenFile, resources); err != nil {
		t.Fatal(err)
	}
	if err := lease.Abandon(); err != nil {
		t.Fatal(err)
	}

	secondCfg := daemonlock.RigAcquireConfig{
		Owner:         daemonlock.RigOwner{User: "operator", Host: "host", PID: os.Getpid()},
		StateRoot:     filepath.Join(root, "state-second"),
		DatabasePath:  filepath.Join(root, "state-second", "freeside.db"),
		ListenAddress: "127.0.0.1:8678", SeedRoot: filepath.Join(root, "seed-second"),
		LeaseRoot: leaseRoot,
	}
	if _, err := daemonlock.AcquireRig(secondCfg); !errors.Is(err, daemonlock.ErrRigStale) {
		t.Fatalf("disjoint campaign over crashed runtime namespace = %v, want ErrRigStale", err)
	}

	host := &fakeRigHost{volumes: map[string]bool{residualVolume: true}}
	err = runRigRecover(t.Context(), []string{
		"-state-root", stateRoot, "-container-bin", "container-test", "-confirm",
	}, ioDiscard{}, ioDiscard{}, host)
	if err == nil || !strings.Contains(err.Error(), "`container-test volume delete "+residualVolume+"`") {
		t.Fatalf("recovery over persistent runtime residue = %v", err)
	}
	if _, err := daemonlock.ReadRigManifest(stateRoot); err != nil {
		t.Fatalf("persistent runtime residue cleared global authority: %v", err)
	}
	if _, err := daemonlock.AcquireRig(secondCfg); !errors.Is(err, daemonlock.ErrRigStale) {
		t.Fatalf("second campaign after refused recovery = %v, want ErrRigStale", err)
	}

	delete(host.volumes, residualVolume)
	if err := runRigRecover(t.Context(), []string{
		"-state-root", stateRoot, "-container-bin", "container-test", "-confirm",
	}, ioDiscard{}, ioDiscard{}, host); err != nil {
		t.Fatal(err)
	}
	second, err := daemonlock.AcquireRig(secondCfg)
	if err != nil {
		t.Fatalf("campaign after runtime-resource convergence: %v", err)
	}
	if err := second.Close(); err != nil {
		t.Fatal(err)
	}
}

//nolint:paralleltest // Serial: assertVolumeResiduePreservesGlobalGate sets HOME with t.Setenv through rigCommandRoots.
func TestCodexReviewResiduePreservesGlobalGateAcrossCrash(t *testing.T) {
	reviewID := "review-" + strings.Repeat("d", 24)
	assertVolumeResiduePreservesGlobalGate(
		t,
		ward.CodexReviewRuntimeResourceNamesFor(reviewID),
		"freeside-review-"+reviewID+"-agents",
	)
}

//nolint:paralleltest // Serial: assertVolumeResiduePreservesGlobalGate sets HOME with t.Setenv through rigCommandRoots.
func TestFullConformanceResiduePreservesGlobalGateAcrossCrash(t *testing.T) {
	runID := "conf-" + strings.Repeat("e", 16)
	assertVolumeResiduePreservesGlobalGate(
		t,
		ward.FullConformanceRuntimeResourceNamesFor(runID, "conf-"+strings.Repeat("f", 16)),
		"freeside-ward-conf-"+runID+"-cred",
	)
}

//nolint:paralleltest // Serial: acquireBoundRig sets HOME with t.Setenv through rigCommandRoots.
func TestRigCleanupTouchesOnlyManifestContainers(t *testing.T) {
	stateRoot, lease, tokenFile, names := acquireBoundRig(t, "inv-specify", "inv-implement")
	t.Cleanup(func() { _ = lease.Close() })
	foreign := "freeside-handoff-c" + strings.Repeat("f", 31) + "-agent"
	host := &fakeRigHost{containers: map[string]bool{
		names[0]: true, names[len(names)-1]: true, foreign: true,
	}}
	databaseLock, err := daemonlock.Acquire(lease.Manifest().Resources.DatabasePath)
	if err != nil {
		t.Fatal(err)
	}
	err = runRigCleanup(context.Background(), []string{
		"-state-root", stateRoot, "-token-file", tokenFile, "-container-bin", "container-test",
	}, ioDiscard{}, ioDiscard{}, host)
	if !errors.Is(err, daemonlock.ErrAlreadyRunning) {
		t.Fatalf("live-database cleanup error = %v, want ErrAlreadyRunning", err)
	}
	if len(host.deleted) != 0 {
		t.Fatalf("live-database cleanup deleted %v", host.deleted)
	}
	if err := databaseLock.Close(); err != nil {
		t.Fatal(err)
	}
	if err := runRigCleanup(context.Background(), []string{
		"-state-root", stateRoot, "-token-file", tokenFile, "-container-bin", "container-test",
	}, ioDiscard{}, ioDiscard{}, host); err != nil {
		t.Fatal(err)
	}
	wantInspected := append(slices.Clone(names), names...)
	if !slices.Equal(host.inspected, wantInspected) {
		t.Fatalf("inspected = %v, want cleanup plus absence proof %v", host.inspected, wantInspected)
	}
	wantDeleted := []string{names[0], names[len(names)-1]}
	if !slices.Equal(host.deleted, wantDeleted) {
		t.Fatalf("deleted = %v, want %v", host.deleted, wantDeleted)
	}
	if !host.containers[foreign] {
		t.Fatal("cleanup deleted the unrecorded container")
	}
}

// TestRigCleanupReapsPreflightCredentialObserver is acceptance 1 for #832: once
// the preflight binds its credential-observer name into the held rig manifest,
// rig cleanup enumerates and deletes it and the absence proof reports it while
// present, so a preflight interrupted after creating the observer strands
// nothing rig cleanup cannot see.
//
//nolint:paralleltest // Serial: rigCommandRoots sets HOME with t.Setenv.
func TestRigCleanupReapsPreflightCredentialObserver(t *testing.T) {
	stateRoot, seedRoot, databasePath := rigCommandRoots(t)
	lease, err := daemonlock.AcquireRig(daemonlock.RigAcquireConfig{
		Owner:     daemonlock.RigOwner{User: "operator", Host: "host", PID: os.Getpid()},
		StateRoot: stateRoot, DatabasePath: databasePath,
		ListenAddress: "127.0.0.1:8677", SeedRoot: seedRoot,
		LeaseRoot: filepath.Join(filepath.Dir(stateRoot), "rig-locks"),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = lease.Close() })

	observer := "freeside-preflight-credential-" + strings.Repeat("a", 12)
	manifest, err := daemonlock.BindRigRuntimeResources(
		stateRoot, lease.Token(), []string{observer}, nil, nil,
	)
	if err != nil {
		t.Fatalf("bind preflight credential observer: %v", err)
	}
	tokenFile := filepath.Join(t.TempDir(), "rig.json")
	body, err := json.Marshal(daemoncompose.RigHoldOutput{Token: lease.Token(), Manifest: lease.Manifest()})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tokenFile, body, 0o600); err != nil {
		t.Fatal(err)
	}

	host := &fakeRigHost{containers: map[string]bool{observer: true}}
	if err := runRigCleanup(context.Background(), []string{
		"-state-root", stateRoot, "-token-file", tokenFile, "-container-bin", "container-test",
	}, ioDiscard{}, ioDiscard{}, host); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(host.deleted, []string{observer}) {
		t.Fatalf("deleted = %v, want the preflight credential observer %q", host.deleted, observer)
	}

	stranded := &fakeRigHost{containers: map[string]bool{observer: true}}
	if err := requireRigResourcesAbsent(
		context.Background(), stranded, "container-test", manifest.Resources, clearByHand("container-test"),
	); err == nil || !strings.Contains(err.Error(), observer) {
		t.Fatalf("absence proof error = %v, want it to name the stranded observer %q", err, observer)
	}
}

//nolint:paralleltest // Serial: acquireBoundRig sets HOME with t.Setenv through rigCommandRoots.
func TestRigRecoverRequiresDeadListenerAndExplicitConfirmation(t *testing.T) {
	stateRoot, lease, _, names := acquireBoundRig(t, "inv-implement")
	if err := lease.Abandon(); err != nil {
		t.Fatal(err)
	}
	// A loaded prod, even one with a driver, does not block recovery (#2080):
	// prod never holds the run's database or listener.
	host := &fakeRigHost{containers: map[string]bool{names[0]: true}, prodRunning: true, prodMode: executionClaude}
	var inspection bytes.Buffer
	err := runRigRecover(context.Background(), []string{
		"-state-root", stateRoot, "-container-bin", "container-test",
	}, &inspection, ioDiscard{}, host)
	if !errors.Is(err, daemonlock.ErrRigRecoveryConfirmation) {
		t.Fatalf("unconfirmed recovery error = %v, want confirmation", err)
	}
	if len(host.deleted) != 0 {
		t.Fatalf("unconfirmed recovery deleted %v", host.deleted)
	}
	if !strings.Contains(inspection.String(), names[0]) {
		t.Fatalf("inspection = %q, want recorded live container", inspection.String())
	}
	databaseLock, err := daemonlock.Acquire(lease.Manifest().Resources.DatabasePath)
	if err != nil {
		t.Fatal(err)
	}
	err = runRigRecover(context.Background(), []string{
		"-state-root", stateRoot, "-container-bin", "container-test", "-confirm",
	}, ioDiscard{}, ioDiscard{}, host)
	if !errors.Is(err, daemonlock.ErrAlreadyRunning) {
		t.Fatalf("live-database recovery error = %v, want ErrAlreadyRunning", err)
	}
	if len(host.deleted) != 0 {
		t.Fatalf("live-database recovery deleted %v", host.deleted)
	}
	if err := databaseLock.Close(); err != nil {
		t.Fatal(err)
	}

	host.live = true
	host.description = "freesided version=test"
	err = runRigRecover(context.Background(), []string{
		"-state-root", stateRoot, "-container-bin", "container-test", "-confirm",
	}, ioDiscard{}, ioDiscard{}, host)
	if err == nil || !strings.Contains(err.Error(), "is still live") {
		t.Fatalf("live-daemon recovery error = %v", err)
	}
	if len(host.deleted) != 0 {
		t.Fatalf("live-daemon recovery deleted %v", host.deleted)
	}

	host.live = false
	host.runtimeCLI = true
	err = runRigRecover(context.Background(), []string{
		"-state-root", stateRoot, "-container-bin", "container-test", "-confirm",
	}, ioDiscard{}, ioDiscard{}, host)
	if err == nil || !strings.Contains(err.Error(), "runtime CLI process is still active") {
		t.Fatalf("orphan-runtime recovery error = %v", err)
	}
	if _, err := daemonlock.ReadRigManifest(stateRoot); err != nil {
		t.Fatalf("active runtime CLI cleared stale gate: %v", err)
	}
	host.runtimeCLI = false
	staleManifest, err := daemonlock.ReadRigManifest(stateRoot)
	if err != nil {
		t.Fatal(err)
	}
	recordedVolume := staleManifest.Resources.Volumes[0]
	host.volumes = map[string]bool{recordedVolume: true}
	err = runRigRecover(context.Background(), []string{
		"-state-root", stateRoot, "-container-bin", "container-test", "-confirm",
	}, ioDiscard{}, ioDiscard{}, host)
	if err == nil || !strings.Contains(err.Error(), "`container-test volume delete "+recordedVolume+"`") {
		t.Fatalf("persistent-volume recovery error = %v", err)
	}
	if _, err := daemonlock.ReadRigManifest(stateRoot); err != nil {
		t.Fatalf("persistent volume cleared stale gate: %v", err)
	}
	delete(host.volumes, recordedVolume)
	if err := runRigRecover(context.Background(), []string{
		"-state-root", stateRoot, "-container-bin", "container-test", "-confirm",
	}, ioDiscard{}, ioDiscard{}, host); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(host.deleted, []string{names[0]}) {
		t.Fatalf("confirmed recovery deleted %v, want %q", host.deleted, names[0])
	}
	if _, err := daemonlock.ReadRigManifest(stateRoot); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("confirmed recovery left manifest: %v", err)
	}
	if len(host.prodProbed) != 0 {
		t.Fatalf("rig recover probed prod's execution at %v", host.prodProbed)
	}
}

// TestRigRecoverProbesOnlyTheRecordedListener pins that recovery never probes
// the loopback twin, even for a Tailscale lease: a live daemon always holds the
// recorded address, so a stray process on the loopback port must not block
// recovery (#1449).
//
//nolint:paralleltest // Serial: rigCommandRoots sets HOME with t.Setenv.
func TestRigRecoverProbesOnlyTheRecordedListener(t *testing.T) {
	stateRoot, seedRoot, databasePath := rigCommandRoots(t)
	lease, err := daemonlock.AcquireRig(daemonlock.RigAcquireConfig{
		Owner:     daemonlock.RigOwner{User: "operator", Host: "host", PID: os.Getpid()},
		StateRoot: stateRoot, DatabasePath: databasePath,
		ListenAddress: "100.64.0.1:8677", SeedRoot: seedRoot,
		LeaseRoot: filepath.Join(filepath.Dir(stateRoot), "rig-locks"),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := daemonlock.BindRigRuntimeResources(stateRoot, lease.Token(), nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := lease.Abandon(); err != nil {
		t.Fatal(err)
	}
	host := &fakeRigHost{}
	err = runRigRecover(context.Background(), []string{
		"-state-root", stateRoot, "-container-bin", "container-test",
	}, ioDiscard{}, ioDiscard{}, host)
	if !errors.Is(err, daemonlock.ErrRigRecoveryConfirmation) {
		t.Fatalf("recover error = %v, want confirmation stop after probing", err)
	}
	if !slices.Equal(host.probed, []string{"100.64.0.1:8677"}) {
		t.Fatalf("probed = %v, want only the recorded listener", host.probed)
	}
}

//nolint:paralleltest // Serial: acquireBoundRig sets HOME with t.Setenv through rigCommandRoots.
func TestRigRecoverJournalsAfterContainersAndBeforeRelease(t *testing.T) {
	stateRoot, lease, _, names := acquireBoundRig(t, "review-interrupted")
	manifest, err := daemonlock.ReadRigManifest(stateRoot)
	if err != nil {
		t.Fatal(err)
	}
	if err := lease.Abandon(); err != nil {
		t.Fatal(err)
	}
	volume := manifest.Resources.Volumes[0]
	host := &fakeRigHost{
		containers: map[string]bool{names[0]: true},
		volumes:    map[string]bool{volume: true},
	}
	journalFailure := errors.New("journal unavailable")
	host.recoverReviews = func(ctx context.Context, executable string, got daemonlock.RigManifest) error {
		if len(host.containers) != 0 {
			t.Fatal("journal teardown ran with a surviving recorded container")
		}
		if executable != "container-test" || got.Resources.DatabasePath != manifest.Resources.DatabasePath {
			t.Fatal("wrong recovery composition")
		}
		lock, err := daemonlock.Acquire(got.Resources.DatabasePath)
		if err == nil {
			_ = lock.Close()
			t.Fatal("database exclusion was not held during journal recovery")
		}
		if !errors.Is(err, daemonlock.ErrAlreadyRunning) {
			t.Fatal(err)
		}
		if _, err := daemonlock.ReadRigManifest(stateRoot); err != nil {
			t.Fatal("rig released before journal cleanup")
		}
		return journalFailure
	}
	args := []string{"-state-root", stateRoot, "-container-bin", "container-test", "-confirm"}
	if err := runRigRecover(t.Context(), args, ioDiscard{}, ioDiscard{}, host); !errors.Is(err, journalFailure) {
		t.Fatalf("recovery error = %v", err)
	}
	if _, err := daemonlock.ReadRigManifest(stateRoot); err != nil {
		t.Fatal("journal failure cleared gate")
	}
	host.recoverReviews = func(context.Context, string, daemonlock.RigManifest) error {
		delete(host.volumes, volume)
		return nil
	}
	if err := runRigRecover(t.Context(), args, ioDiscard{}, ioDiscard{}, host); err != nil {
		t.Fatal(err)
	}
	if _, err := daemonlock.ReadRigManifest(stateRoot); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("gate remains after recovery: %v", err)
	}
}

// staleRigWithNetworks leaves an abandoned lease whose manifest records the
// given containers and networks.
func staleRigWithNetworks(t *testing.T, containers, networks []string) string {
	t.Helper()
	stateRoot, seedRoot, databasePath := rigCommandRoots(t)
	lease, err := daemonlock.AcquireRig(daemonlock.RigAcquireConfig{
		Owner:     daemonlock.RigOwner{User: "operator", Host: "host", PID: os.Getpid()},
		StateRoot: stateRoot, DatabasePath: databasePath,
		ListenAddress: "127.0.0.1:8677", SeedRoot: seedRoot,
		LeaseRoot: filepath.Join(filepath.Dir(stateRoot), "rig-locks"),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := daemonlock.BindRigRuntimeResources(stateRoot, lease.Token(), containers, nil, networks); err != nil {
		t.Fatal(err)
	}
	if err := lease.Abandon(); err != nil {
		t.Fatal(err)
	}
	return stateRoot
}

// TestRigRecoverReapsRecordedLineupProbeNetworks is #3447's F8: a killed
// lineup probe leaves its network, which no journal owns. Recovery reaps it
// and closes the lease, opening the review journal only for a recorded
// network the reap leaves.
//
//nolint:paralleltest // Serial: staleRigWithNetworks sets HOME with t.Setenv through rigCommandRoots.
func TestRigRecoverReapsRecordedLineupProbeNetworks(t *testing.T) {
	slice := strings.Repeat("a", 12)
	probeContainer := wardname.BareName(wardname.LineupProbePrefix, slice)
	probeNetwork := wardname.Name(wardname.LineupProbePrefix, slice, wardname.Egress)
	reviewNetwork := wardname.Name(wardname.ReviewPrefix, "review-"+strings.Repeat("b", 24), wardname.Egress)
	for name, tc := range map[string]struct {
		reviewLeft  bool
		wantJournal bool
	}{
		"only the probe network remains":     {},
		"a review network remains beside it": {reviewLeft: true, wantJournal: true},
	} {
		t.Run(name, func(t *testing.T) {
			stateRoot := staleRigWithNetworks(t, []string{probeContainer}, []string{probeNetwork, reviewNetwork})
			host := &fakeRigHost{
				containers: map[string]bool{probeContainer: true},
				networks:   map[string]bool{probeNetwork: true, reviewNetwork: tc.reviewLeft},
			}
			host.recoverReviews = func(context.Context, string, daemonlock.RigManifest) error {
				if host.networks[probeNetwork] {
					t.Fatal("review journal ran before the probe network was reaped")
				}
				delete(host.networks, reviewNetwork)
				return nil
			}
			if err := runRigRecover(t.Context(), []string{
				"-state-root", stateRoot, "-container-bin", "container-test", "-confirm",
			}, ioDiscard{}, ioDiscard{}, host); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(host.deleted, []string{probeContainer}) ||
				!slices.Equal(host.reapedProbes, []string{probeNetwork}) {
				t.Fatalf("deleted %v and reaped %v, want the probe container and network", host.deleted, host.reapedProbes)
			}
			if journal := len(host.migrates) > 0; journal != tc.wantJournal {
				t.Fatalf("review journal opened = %v, want %v", journal, tc.wantJournal)
			}
			if _, err := daemonlock.ReadRigManifest(stateRoot); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("recovery left the lease: %v", err)
			}
		})
	}

	// A refused reap still lets the review journal recover its own network,
	// keeps the lease, and names both the refusal and the hand delete.
	t.Run("a refused reap", func(t *testing.T) {
		stateRoot := staleRigWithNetworks(t, []string{probeContainer}, []string{probeNetwork, reviewNetwork})
		refusal := errors.New("injected label refusal")
		host := &fakeRigHost{
			containers: map[string]bool{probeContainer: true},
			networks:   map[string]bool{probeNetwork: true, reviewNetwork: true},
			reapErr:    refusal,
		}
		host.recoverReviews = func(context.Context, string, daemonlock.RigManifest) error {
			delete(host.networks, reviewNetwork)
			return nil
		}
		err := runRigRecover(t.Context(), []string{
			"-state-root", stateRoot, "-container-bin", "container-test", "-confirm",
		}, ioDiscard{}, ioDiscard{}, host)
		if !errors.Is(err, refusal) ||
			!strings.Contains(err.Error(), "`container-test network delete "+probeNetwork+"`") {
			t.Fatalf("recover = %v, want the refusal and the hand delete of %s", err, probeNetwork)
		}
		if len(host.migrates) == 0 || host.networks[reviewNetwork] {
			t.Fatal("a refused reap held back the review journal")
		}
		if _, err := daemonlock.ReadRigManifest(stateRoot); err != nil {
			t.Fatalf("a refused reap released the lease: %v", err)
		}
	})
}

// TestRigCleanupRefusalNamesRigRecover pins the advice a held rig's cleanup
// gives when a recorded resource survives it: rig recover clears it once the
// hold ends.
//
//nolint:paralleltest // Serial: acquireBoundRig sets HOME with t.Setenv through rigCommandRoots.
func TestRigCleanupRefusalNamesRigRecover(t *testing.T) {
	stateRoot, lease, tokenFile, _ := acquireBoundRig(t, "inv-implement")
	t.Cleanup(func() { _ = lease.Close() })
	manifest, err := daemonlock.ReadRigManifest(stateRoot)
	if err != nil {
		t.Fatal(err)
	}
	host := &fakeRigHost{volumes: map[string]bool{manifest.Resources.Volumes[0]: true}}
	err = runRigCleanup(context.Background(), []string{
		"-state-root", stateRoot, "-token-file", tokenFile, "-container-bin", "container-test",
	}, ioDiscard{}, ioDiscard{}, host)
	if want := "`freesided rig recover -state-root " + stateRoot + " -confirm`"; err == nil ||
		!strings.Contains(err.Error(), want) {
		t.Fatalf("cleanup refusal = %v, want it to name %s", err, want)
	}
}

//nolint:paralleltest // Serial: acquireBoundRig sets HOME with t.Setenv through rigCommandRoots.
func TestRigRecoverPassesMigrateOnlyWhenAsked(t *testing.T) {
	for name, tc := range map[string]struct {
		args []string
		want bool
	}{
		"without -migrate": {nil, false},
		"with -migrate":    {[]string{"-migrate"}, true},
	} {
		t.Run(name, func(t *testing.T) {
			stateRoot, lease, _, _ := acquireBoundRig(t, "review-interrupted")
			manifest, err := daemonlock.ReadRigManifest(stateRoot)
			if err != nil {
				t.Fatal(err)
			}
			volume := manifest.Resources.Volumes[0]
			if err := lease.Abandon(); err != nil {
				t.Fatal(err)
			}
			host := &fakeRigHost{volumes: map[string]bool{volume: true}}
			host.recoverReviews = func(context.Context, string, daemonlock.RigManifest) error {
				delete(host.volumes, volume)
				return nil
			}
			args := append([]string{"-state-root", stateRoot, "-confirm"}, tc.args...)
			if err := runRigRecover(t.Context(), args, ioDiscard{}, ioDiscard{}, host); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(host.migrates, []bool{tc.want}) {
				t.Fatalf("review recovery migrate arguments = %v, want [%v]", host.migrates, tc.want)
			}
		})
	}
}

func TestRigReviewJournalNeverCreatesMissingDatabase(t *testing.T) {
	t.Parallel()
	for _, migrate := range []bool{false, true} {
		root := t.TempDir()
		path := filepath.Join(root, "missing.db")
		err := newProductionRigHost().RecoverReviewResources(t.Context(), "must-not-run", daemonlock.RigManifest{
			Resources: daemonlock.RigResources{StateRoot: root, DatabasePath: path},
		}, migrate)
		if err == nil {
			t.Fatalf("recovery with migrate %v created a missing database", migrate)
		}
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("missing database was changed with migrate %v: %v", migrate, err)
		}
	}
}

// TestRigReviewJournalMigratesAnOlderBuildsDatabaseOnlyWhenAsked pins #2201:
// a lease an older build left, with recorded review volumes, refuses with
// both schemas and the ways out, and recovers through -migrate.
func TestRigReviewJournalMigratesAnOlderBuildsDatabaseOnlyWhenAsked(t *testing.T) {
	t.Parallel()
	head, err := store.CurrentSchemaVersion()
	if err != nil {
		t.Fatal(err)
	}
	older, err := store.TemplateDatabaseAt(t.Context(), head-1)
	if err != nil {
		t.Fatal(err)
	}
	newestOlder, err := fs.Glob(migrations.FS, fmt.Sprintf("%04d_*.sql", head-1))
	if err != nil || len(newestOlder) != 1 {
		t.Fatalf("migration at schema %d: %v, %v", head-1, newestOlder, err)
	}
	root := t.TempDir()
	path := filepath.Join(root, "freeside.db")
	if err := os.WriteFile(path, older, 0o600); err != nil {
		t.Fatal(err)
	}
	resources := ward.RuntimeResourceNamesFor(claude.RunIDFor("review-interrupted"))
	manifest := daemonlock.RigManifest{Resources: daemonlock.RigResources{
		StateRoot: root, DatabasePath: path, Volumes: resources.Volumes, Networks: resources.Networks,
	}}
	// The journal is empty, so its teardown touches no runtime.
	host := newProductionRigHost()

	err = host.RecoverReviewResources(t.Context(), "must-not-run", manifest, false)
	var mismatch *store.SchemaMismatchError
	if !errors.As(err, &mismatch) {
		t.Fatalf("recovery without migrate = %v, want a schema mismatch", err)
	}
	for _, want := range []string{
		fmt.Sprintf("database schema version %d is not binary schema version %d", head-1, head),
		newestOlder[0], "rerun with -migrate", "one-way", fmt.Sprintf("a build at schema %d", head-1),
	} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("refusal %q does not name %q", err, want)
		}
	}
	if _, err := store.OpenReadOnly(t.Context(), path, store.Options{}); !errors.As(err, &mismatch) ||
		mismatch.Database != head-1 {
		t.Fatalf("refused recovery changed the database: %v", err)
	}

	if err := host.RecoverReviewResources(t.Context(), "must-not-run", manifest, true); err != nil {
		t.Fatalf("recovery with migrate: %v", err)
	}
	migrated, err := store.OpenReadOnly(t.Context(), path, store.Options{})
	if err != nil {
		t.Fatalf("database after migrated recovery: %v", err)
	}
	defer func() { _ = migrated.Close() }()
	if version, err := migrated.SchemaVersion(t.Context()); err != nil || version != head {
		t.Fatalf("schema after migrated recovery = %d, %v; want %d", version, err, head)
	}
}

type ioDiscard struct{}

func (ioDiscard) Write(body []byte) (int, error) { return len(body), nil }

// droppedDial models a host firewall that drops a machine's traffic to its
// own non-loopback address: the dial gets no answer instead of a refusal.
func droppedDial(context.Context, string, string) (net.Conn, error) {
	return nil, &net.OpError{Op: "dial", Net: "tcp", Err: os.ErrDeadlineExceeded}
}

//nolint:paralleltest // Serial: probes a just-freed loopback port as idle; a parallel test's bind could take it first.
func TestProbeDaemonAnswersByBindingWhenTheDialIsDropped(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0") //nolint:noctx // test listener
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	address := listener.Addr().String()
	host := productionRigHost{dial: droppedDial}

	description, live, err := host.ProbeDaemon(t.Context(), address)
	if err != nil || !live || description == "" {
		t.Fatalf("held address: description %q, live %v, err %v; want a live occupant", description, live, err)
	}
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	if description, live, err := host.ProbeDaemon(t.Context(), address); err != nil || live {
		t.Fatalf("free address: description %q, live %v, err %v; want idle", description, live, err)
	}
}

// TestProbeDaemonNamesAnOccupantOfAnyBuild: the occupant's version shows
// whether it is this build, whose /health lists features, or a newer one
// that adds a field this build doesn't name.
func TestProbeDaemonNamesAnOccupantOfAnyBuild(t *testing.T) {
	t.Parallel()
	startedAt := time.Date(2026, 11, 11, 12, 0, 0, 0, time.UTC)
	newer := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"status":"ok","contract_digest":"sha256:`+strings.Repeat("0", 64)+
			`","features":["parked_task_move","added_by_a_newer_daemon"],"added_by_a_newer_daemon":true,`+
			`"version":"v9","started_at":"2026-11-11T12:00:00Z"}`)
	})
	for name, handler := range map[string]http.Handler{
		"this build":  signet.NewHTTPHandler(nil, nil, signet.HealthResponse{Version: "v9", StartedAt: startedAt}),
		"newer build": newer,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			server := httptest.NewServer(strayrequest.Ignore(handler))
			t.Cleanup(server.Close)
			host := productionRigHost{client: server.Client(), dial: (&net.Dialer{}).DialContext}
			description, live, err := host.ProbeDaemon(t.Context(), server.Listener.Addr().String())
			if want := "freesided version=v9 started_at=2026-11-11T12:00:00Z"; err != nil || !live || description != want {
				t.Fatalf("description %q, live %v, err %v; want %q", description, live, err, want)
			}
		})
	}
}

func TestProbeDaemonStillFailsClosedWhenItCannotAnswer(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		dial    func(context.Context, string, string) (net.Conn, error)
		address string
	}{
		"unexplained dial error": {
			func(context.Context, string, string) (net.Conn, error) { return nil, errors.New("no route to host") },
			"127.0.0.1:8729",
		},
		// TEST-NET-1 is never assigned to this host, so the bind cannot succeed.
		"dropped dial to an address this host does not own": {droppedDial, "192.0.2.1:8729"},
	} {
		t.Run(name, func(t *testing.T) {
			_, live, err := productionRigHost{dial: tc.dial}.ProbeDaemon(t.Context(), tc.address)
			if err == nil || live {
				t.Fatalf("live %v, err %v; want an error and no occupancy claim", live, err)
			}
		})
	}
}

//nolint:paralleltest // Serial: rigCommandRoots sets HOME with t.Setenv.
func TestRigResourceAnswersFromTheLiveManifestNotTheTokenFile(t *testing.T) {
	stateRoot, lease, _, _ := acquireBoundRig(t)
	defer func() { _ = lease.Close() }()
	live := lease.Manifest()
	forged := lease.Manifest()
	forged.Resources.DatabasePath = filepath.Join(stateRoot, "other.db")
	forged.Resources.ListenAddress = "127.0.0.1:9999"
	forged.Resources.SeedRoot = filepath.Join(t.TempDir(), "other-seed")
	body, err := json.Marshal(daemoncompose.RigHoldOutput{Token: lease.Token(), Manifest: forged})
	if err != nil {
		t.Fatal(err)
	}
	tokenFile := filepath.Join(t.TempDir(), "rig.json")
	if err := os.WriteFile(tokenFile, body, 0o600); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{
		"state-root":     live.Resources.StateRoot,
		"database-path":  live.Resources.DatabasePath,
		"listen-address": live.Resources.ListenAddress,
		"seed-root":      live.Resources.SeedRoot,
	} {
		var stdout bytes.Buffer
		if err := runRigResource([]string{"-token-file", tokenFile, "-name", name}, &stdout, io.Discard); err != nil {
			t.Fatalf("rig resource %s: %v", name, err)
		}
		if got := strings.TrimSpace(stdout.String()); got != want {
			t.Errorf("rig resource %s = %q, want the live manifest's %q", name, got, want)
		}
	}
}

func TestRigRecoverAdviceSpellsEachRuntimeDelete(t *testing.T) {
	t.Parallel()
	advice := clearByHand("ctr")(rigResidue{
		containers: []string{"c-1"}, volumes: []string{"v-1"}, networks: []string{"n-1"},
	})
	for _, want := range []string{"`ctr delete c-1`", "`ctr volume delete v-1`", "`ctr network delete n-1`"} {
		if !strings.Contains(advice, want) {
			t.Errorf("advice %q does not name %s", advice, want)
		}
	}
}
