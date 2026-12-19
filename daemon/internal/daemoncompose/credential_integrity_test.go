package daemoncompose

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/daemonlock"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/operations"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
	"github.com/freeside-ai/freeside/daemon/internal/ward"
)

func TestCredentialIntegrityProbeRunOnce(t *testing.T) {
	t.Parallel()
	if replay := CredentialIntegrityProbe(nil).runOnce(t.Context()); replay != nil {
		t.Error("a nil probe produced a replay, so a pass with no probe would claim it probed")
	}
	calls := 0
	failure := errors.New("probe failed")
	probe := CredentialIntegrityProbe(func(context.Context) ([]operations.CredentialIntegrityOutcome, error) {
		calls++
		if calls == 2 {
			return nil, failure
		}
		return []operations.CredentialIntegrityOutcome{{EnrollmentID: "claude-main/claude_code"}}, nil
	})
	first := probe.runOnce(t.Context())
	if calls != 1 {
		t.Fatalf("runOnce observed %d times, want once before it returns", calls)
	}
	for range 2 {
		outcomes, err := first(t.Context())
		if err != nil || len(outcomes) != 1 || calls != 1 {
			t.Fatalf("replay = %+v, %v after %d observations, want the first result and no new observation", outcomes, err, calls)
		}
	}
	second := probe.runOnce(t.Context())
	if _, err := second(t.Context()); !errors.Is(err, failure) || calls != 2 {
		t.Errorf("second pass = %v after %d observations, want a fresh observation's own error", err, calls)
	}
}

type observerCreateRuntime struct {
	ward.Runtime
	volume  string
	created []string
}

func (r *observerCreateRuntime) ListVolumes(context.Context) ([]ward.VolumeSummary, error) {
	return []ward.VolumeSummary{{Name: r.volume}}, nil
}

func (r *observerCreateRuntime) CreateContainer(_ context.Context, spec ward.ContainerSpec) error {
	r.created = append(r.created, spec.Name)
	return errors.New("create refused by test runtime")
}

func (r *observerCreateRuntime) Inspect(context.Context, string) (ward.InspectReport, error) {
	return ward.InspectReport{}, errors.New("no such container")
}

//nolint:paralleltest // Serial: rigCommandRoots sets HOME with t.Setenv.
func TestProductionCredentialIntegrityObserversBindSetupTokenObserver(t *testing.T) {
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
	body, err := json.Marshal(RigHoldOutput{Token: lease.Token(), Manifest: lease.Manifest()})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tokenFile, body, 0o600); err != nil {
		t.Fatal(err)
	}

	runtime := &observerCreateRuntime{volume: "freeside-auth-claude-main"}
	cfg := ClaudeDriverConfig{
		StateDir: stateRoot, RigTokenFile: tokenFile,
		ExporterImage: "ghcr.io/x/exporter@sha256:" + strings.Repeat("b", 64),
	}
	if _, err := ProductionCredentialIntegrityObservers(cfg, runtime).SetupToken(t.Context(), runtime.volume); err == nil {
		t.Fatal("observation succeeded against a runtime that refuses every create")
	}
	if len(runtime.created) != 1 {
		t.Fatalf("observer creates = %v, want one", runtime.created)
	}
	manifest, err := daemonlock.ReadRigManifest(stateRoot)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(manifest.Resources.Containers, runtime.created[0]) {
		t.Fatalf("bound containers = %v, want the integrity observer %q", manifest.Resources.Containers, runtime.created[0])
	}
}

func TestCodexIntegrityObservationFailsWithNoReviewRoot(t *testing.T) {
	t.Parallel()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(base, "review")
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "auth.json")
	if err := os.WriteFile(path, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ProductionCredentialIntegrityObservers(ClaudeDriverConfig{ReviewInputRoot: root}, nil).codexStore(path); err != nil {
		t.Fatalf("store under the review root: %v", err)
	}
	_, err = ProductionCredentialIntegrityObservers(ClaudeDriverConfig{}, nil).codexStore(path)
	if err == nil || errors.Is(err, ward.ErrCredentialStoreAbsent) {
		t.Fatalf("observation with no review root = %v, want a failure that is not absence", err)
	}
}

func TestADamagedHostTokenIsFoundWithContainersOff(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
	at := time.Now().UTC().Add(-time.Hour)
	seedUsageEnrollment(t, st, "auth-claude", "enroll-claude", "pool-claude", domain.HarnessClientClaudeCode, at)
	hostTokens, err := openClaudeTokenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := hostTokens.Write("store-enroll-claude", []byte(authAddTestToken), nil); err != nil {
		t.Fatal(err)
	}
	probe := NewCredentialIntegrityProbe(st,
		productionCredentialIntegrityObservers(ClaudeDriverConfig{containersOff: true}, nil, "", hostTokens),
		time.Now, slog.New(slog.DiscardHandler))
	outcomes, err := probe(t.Context())
	if err != nil || len(outcomes) != 1 || outcomes[0].NotChecked != "" || !outcomes[0].CorruptionChecked || outcomes[0].CorruptionUnconfirmed {
		t.Fatalf("integrity pass = %+v, %v; want the damaged token confirmed", outcomes, err)
	}
	if err := st.Read(t.Context(), func(tx *store.ReadTx) error {
		marks, err := tx.GenerationIntegrityMarks(t.Context(), "enroll-claude", 1)
		if err == nil && len(marks) != 1 {
			err = fmt.Errorf("integrity marks = %+v, want one", marks)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}
