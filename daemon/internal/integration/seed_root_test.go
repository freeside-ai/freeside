package integration_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/exec/claude"
	"github.com/freeside-ai/freeside/daemon/internal/exec/stage"
)

func TestSeedRootHoldsOneCheckoutPerRun(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	seedRoot := filepath.Join(root, "seeds")
	lifetime, stop := context.WithCancel(t.Context())
	seeder := &seedRootSeeder{seeded: make(chan string, 2)}
	cfg := claude.StageConfig(claude.Config{
		Lifetime: lifetime, Dir: filepath.Join(root, "driver"), SeedRoot: seedRoot, ExportRoot: root,
		Gate: seedRootGate{}, Seeder: seeder, Exports: seedRootRecords{}, ImportStarts: seedRootRecords{},
		LaunchPrompts: seedRootRecords{}, Outcomes: seedRootRecords{}, Authority: seedRootAuthority{}, Artifacts: seedRootArtifacts{},
		Volumes: seedRootVolumes{}, Now: func() time.Time { return fixedSeedRootNow },
	})
	cfg.WardLauncher = seedRootGate{}
	driver, err := stage.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		stop()
		if err := driver.Close(context.Background()); err != nil {
			t.Errorf("close driver: %v", err)
		}
	})

	runs := []struct {
		invocation domain.InvocationID
		run        domain.RunID
		repo       string
	}{
		{"inv-widgets-run", "widgets-run", "freeside-scenario/widgets"},
		{"inv-gadgets-run", "gadgets-run", "freeside-scenario/gadgets"},
	}
	var want, got, entries []string
	for i, r := range runs {
		spec, inputs := seedRootStart(t, r.invocation, r.run, r.repo, int64(i+1))
		if err := driver.StartWithInputs(t.Context(), r.invocation, spec,
			func(context.Context) (exec.StageInputs, error) { return inputs, nil }); err != nil {
			t.Fatalf("start %s: %v", r.run, err)
		}
		want = append(want, filepath.Join(seedRoot, claude.RunIDFor(r.invocation)))
		got = append(got, <-seeder.seeded)
	}
	if !slices.Equal(got, want) || got[0] == got[1] {
		t.Fatalf("runs seeded %q, want the distinct %q", got, want)
	}
	listed, err := os.ReadDir(seedRoot)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range listed {
		entries = append(entries, entry.Name())
		if strings.Contains(entry.Name(), "widgets") || strings.Contains(entry.Name(), "gadgets") {
			t.Errorf("seed root entry %q names a project or repository", entry.Name())
		}
	}
	if len(entries) != len(runs) {
		t.Errorf("seed root holds %q, want one directory for each run", entries)
	}
}

var fixedSeedRootNow = time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)

func seedRootStart(
	t *testing.T, invocation domain.InvocationID, run domain.RunID, repo string, repositoryID int64,
) (exec.StartSpec, exec.StageInputs) {
	t.Helper()
	blobs := seedRootBlobs{}
	put := func(body string) domain.Digest {
		digest := seedRootDigest(body)
		blobs[digest] = []byte(body)
		return digest
	}
	instructions := put("# Host instructions\n")
	snapshot, err := domain.NewStageInputSnapshot(domain.StageInputSnapshotInput{
		InputDigest:         put("input"),
		SpecificationDigest: put("# Work item\n"),
		PromptPackageDigest: put("You are the implementer.\n"),
		PolicyDigest:        put(`[{"key":"paths","value":"**"}]`),
		VendorInstructions: &domain.VendorInstructionSnapshot{
			Vendor: domain.AgentVendorClaude, Delivery: domain.VendorInstructionDeliveryAppendFile, Digest: &instructions,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	spec := exec.StartSpec{
		BackendClass: domain.BackendFreshVMReadOnlyVolumeHandoff,
		RunID:        run, StageID: domain.StageID("implement-" + run), AttemptID: domain.AttemptID("attempt-" + invocation),
		InputDigest: snapshot.InputDigest, SpecDigest: snapshot.SpecificationDigest, PolicyDigest: snapshot.PolicyDigest,
		StageInputs: &snapshot,
		Base: domain.BaseRevision{
			Repo: repo, RepositoryID: repositoryID, BaseRef: "main", BaseSHA: strings.Repeat("a", 40),
		},
		Workspace: claude.WorkspaceFor(invocation), ImageRef: new("example.invalid/agent@sha256:" + domain.ImageRef(strings.Repeat("1", 64))),
		CredentialMode: domain.CredentialSubscriptionContained, EgressProfile: domain.EgressProviderOnly,
		AuthIdentityID: "auth-1", AdmissionID: seedRootDigest("admission " + string(run)),
	}
	materializer, err := exec.NewMaterializer(blobs, exec.MaterializerOptions{MaxInputBytes: 1 << 20, MaxTotalBytes: 4 << 20})
	if err != nil {
		t.Fatal(err)
	}
	inputs, err := materializer.Materialize(t.Context(), spec)
	if err != nil {
		t.Fatal(err)
	}
	return spec, inputs
}

func seedRootDigest(body string) domain.Digest {
	sum := sha256.Sum256([]byte(body))
	return domain.Digest("sha256:" + hex.EncodeToString(sum[:]))
}

type seedRootBlobs map[domain.Digest][]byte

func (b seedRootBlobs) OpenContext(_ context.Context, digest domain.Digest) (io.ReadCloser, error) {
	return io.NopCloser(bytes.NewReader(b[digest])), nil
}

type seedRootSeeder struct {
	stage.Seeder
	seeded chan string
}

func (s *seedRootSeeder) FetchBaseWorktree(ctx context.Context, _, _, _, dir string) error {
	if err := os.Mkdir(dir, 0o700); err != nil {
		return err
	}
	s.seeded <- dir
	<-ctx.Done()
	return ctx.Err()
}

type (
	seedRootGate struct {
		stage.Gate
		stage.WardLauncher
	}
	seedRootRecords struct {
		stage.ExportRecorder
		stage.ImportStartRecorder
		stage.LaunchPromptRecorder
		stage.OutcomeRecorder
	}
	seedRootAuthority struct{ stage.AdmissionAuthority }
	seedRootArtifacts struct{ stage.Artifacts }
	seedRootVolumes   struct{}
)

func (seedRootGate) ReleaseFinishedHandoffs(context.Context, []string) {}

func (seedRootVolumes) AuthStoreVolume(context.Context, domain.AuthIdentityID, domain.InvocationID) (string, error) {
	return "auth-volume", nil
}

func (seedRootRecords) RecordLaunchPromptBinding(context.Context, domain.LaunchPromptBinding) error {
	return nil
}

func (seedRootRecords) ReplaceLaunchPromptBinding(context.Context, domain.LaunchPromptBinding) error {
	return nil
}

func (seedRootRecords) LookupLaunchPromptBinding(
	context.Context, domain.InvocationID,
) (domain.LaunchPromptBinding, bool, error) {
	return domain.LaunchPromptBinding{}, false, nil
}

func (seedRootRecords) RecordExecutionOutcome(context.Context, domain.ExecutionOutcome) error {
	return nil
}

func (seedRootRecords) LookupExecutionOutcome(
	context.Context, domain.InvocationID,
) (domain.ExecutionOutcome, bool, error) {
	return domain.ExecutionOutcome{}, false, nil
}

func (seedRootRecords) LookupExecutionOutcomeRecord(
	context.Context, domain.InvocationID,
) (domain.ExecutionOutcome, bool, error) {
	return domain.ExecutionOutcome{}, false, nil
}

func (seedRootAuthority) AuthenticateAdmission(context.Context, domain.InvocationID, exec.StartSpec) error {
	return nil
}

func (seedRootAuthority) AuthenticateStart(context.Context, domain.InvocationID, exec.StartSpec) error {
	return nil
}

func (seedRootAuthority) ProtectedPatterns(context.Context, domain.InvocationID, exec.StartSpec) ([]string, error) {
	return nil, nil
}
