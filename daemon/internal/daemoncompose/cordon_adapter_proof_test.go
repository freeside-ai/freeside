package daemoncompose

import (
	"context"
	"encoding/base64"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/credential"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec/claude"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

func TestTheCordonedAdapterProofTriesTheDaemonsHostFirst(t *testing.T) {
	t.Parallel()
	hosts := cordonProofHosts(map[domain.ExecutionHostID]*cordonGate{
		"mini-b": {}, domain.DaemonHostID: {}, "builder-a": {},
	}, nil)
	var order []domain.ExecutionHostID
	for _, host := range hosts {
		order = append(order, host.ID)
	}
	if want := []domain.ExecutionHostID{domain.DaemonHostID, "builder-a", "mini-b"}; !slices.Equal(order, want) {
		t.Fatalf("hosts = %v, want %v", order, want)
	}
}

func TestAStandingCordonedProofAppliesAtStartOnlyOnItsUnchangedHost(t *testing.T) {
	t.Parallel()
	adapterDigest := domain.Digest("sha256:" + strings.Repeat("a", 64))
	otherAdapterDigest := domain.Digest("sha256:" + strings.Repeat("d", 64))
	configDigest := domain.Digest("sha256:" + strings.Repeat("b", 64))
	changedDigest := domain.Digest("sha256:" + strings.Repeat("c", 64))
	launch := domain.StageNameImplementation
	key := cordonedProofKey{launch: launch, vendor: domain.AgentVendorClaude}
	provable := domain.NewLaunchCapabilitySet(
		domain.LaunchCapReadTools, domain.LaunchCapMutationTools, domain.LaunchCapInstructionDelivery,
	)
	provedAt := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

	newRow := func(t *testing.T, outcome domain.ConformanceOutcome, caps domain.LaunchCapabilitySet, generation uint64) domain.AdapterConformance {
		t.Helper()
		row, err := domain.NewAdapterConformance(domain.AdapterConformanceInput{
			AdapterDigest:      adapterDigest,
			RunnerClass:        domain.BackendCordonedHostProcess,
			Launch:             &launch,
			Outcome:            outcome,
			ProvedCapabilities: caps,
			ProvedAt:           provedAt,
		})
		if err != nil {
			t.Fatal(err)
		}
		row.Generation = generation
		return row
	}

	type state struct {
		record  domain.AdapterConformance
		found   bool
		binding *cordonAdapterStandingBinding
		hosts   map[domain.ExecutionHostID]domain.Digest
	}

	for name, tc := range map[string]struct {
		mutate func(*testing.T, *state)
		want   bool
	}{
		"standing row bound to an unchanged host reuses": {
			mutate: func(*testing.T, *state) {},
			want:   true,
		},
		"no row": {
			mutate: func(_ *testing.T, s *state) {
				s.record = domain.AdapterConformance{}
				s.found = false
			},
		},
		"failed row": {
			mutate: func(t *testing.T, s *state) {
				s.record = newRow(t, domain.ConformanceFailed, nil, 7)
			},
		},
		"row short of provable capabilities": {
			mutate: func(t *testing.T, s *state) {
				s.record = newRow(t, domain.ConformancePassed,
					domain.NewLaunchCapabilitySet(domain.LaunchCapReadTools, domain.LaunchCapInstructionDelivery), 7)
			},
		},
		"no binding": {
			mutate: func(_ *testing.T, s *state) {
				s.binding = nil
			},
		},
		"binding for another launch": {
			mutate: func(_ *testing.T, s *state) {
				s.binding.Launch = domain.StageNameSpecification
			},
		},
		"binding for another vendor": {
			mutate: func(_ *testing.T, s *state) {
				s.binding.Vendor = domain.AgentVendorCodex
			},
		},
		"binding for a stale generation": {
			mutate: func(_ *testing.T, s *state) {
				s.binding.Generation = 6
			},
		},
		"binding for another adapter digest": {
			mutate: func(_ *testing.T, s *state) {
				s.binding.AdapterDigest = otherAdapterDigest
			},
		},
		"binding for another proof time": {
			mutate: func(_ *testing.T, s *state) {
				s.binding.ProvedAt = provedAt.Add(time.Second)
			},
		},
		"bound host is no longer a proof host": {
			mutate: func(_ *testing.T, s *state) {
				s.hosts = map[domain.ExecutionHostID]domain.Digest{"mini-a": configDigest}
			},
		},
		"unknown host digest": {
			mutate: func(_ *testing.T, s *state) {
				s.hosts = map[domain.ExecutionHostID]domain.Digest{domain.DaemonHostID: ""}
			},
		},
		"changed host digest": {
			mutate: func(_ *testing.T, s *state) {
				s.hosts = map[domain.ExecutionHostID]domain.Digest{domain.DaemonHostID: changedDigest}
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := state{
				record: newRow(t, domain.ConformancePassed, provable, 7),
				found:  true,
				binding: &cordonAdapterStandingBinding{
					Launch:              launch,
					Vendor:              domain.AgentVendorClaude,
					AdapterDigest:       adapterDigest,
					Generation:          7,
					ProvedAt:            provedAt,
					Host:                domain.DaemonHostID,
					ConfigurationDigest: configDigest,
				},
				hosts: map[domain.ExecutionHostID]domain.Digest{domain.DaemonHostID: configDigest},
			}
			tc.mutate(t, &s)
			got := standingCordonedProofApplies(key, s.record, s.found, provable, s.binding,
				func(id domain.ExecutionHostID) (domain.Digest, bool) {
					d, ok := s.hosts[id]
					return d, ok
				})
			if got != tc.want {
				t.Fatalf("standingCordonedProofApplies = %t, want %t", got, tc.want)
			}
		})
	}
}

func TestCordonedAdapterProofRecoveryRefusesASeedOutsideItsSeedRoot(t *testing.T) {
	t.Parallel()
	id := domain.InvocationID(cordonAdapterProofPrefix + "0123456789abcdef")
	seedName := cordonAdapterSeedPrefix + "victim"
	for name, seedIn := range map[string]func(seedRoot, outside string) (root, seed string){
		"a seed that climbs out of the seed root through a link": func(seedRoot, _ string) (string, string) {
			return seedRoot, seedRoot + "/link/../" + seedName
		},
		"a seed under another directory": func(seedRoot, outside string) (string, string) {
			return seedRoot, filepath.Join(outside, seedName)
		},
		"a seed root that isn't absolute": func(_, _ string) (string, string) {
			return ".", seedName
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			seedRoot, outside := t.TempDir(), t.TempDir()
			kept := filepath.Join(outside, seedName, "kept")
			if err := os.MkdirAll(kept, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(filepath.Join(outside, "under"), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(filepath.Join(outside, "under"), filepath.Join(seedRoot, "link")); err != nil {
				t.Fatal(err)
			}
			root, seed := seedIn(seedRoot, outside)
			proof := &CordonAdapterProof{StateDir: t.TempDir(), SeedRoot: root, Logger: slog.New(slog.DiscardHandler)}
			intent := cordonAdapterProofIntent{Version: 1, InvocationID: id, Host: domain.DaemonHostID, Seed: seed, Recorded: true}
			intent.Export.RunID = claude.RunIDFor(id)
			if err := proof.writeIntent(intent); err != nil {
				t.Fatal(err)
			}

			if err := proof.Recover(t.Context()); err == nil {
				t.Fatal("recovery accepted a record whose seed is outside the seed root")
			}
			if _, err := os.Stat(kept); err != nil {
				t.Fatalf("recovery reached outside the seed root: %v", err)
			}
		})
	}
}

func TestTheDaemonsOwnWiringGivesTheCodexProofItsAccessSnapshot(t *testing.T) {
	t.Parallel()
	const identity domain.AuthIdentityID = "codex-primary"
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	inputRoot := filepath.Join(root, "auth")
	if err := os.Mkdir(inputRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	authStore := filepath.Join(inputRoot, "auth.json")
	expires := time.Now().UTC().Add(12 * time.Hour).Truncate(time.Second)
	claims := base64.RawURLEncoding.EncodeToString(fmt.Appendf(nil, `{"exp":%d}`, expires.Unix()))
	body := fmt.Appendf(nil,
		`{"OPENAI_API_KEY":null,"tokens":{"id_token":"fixture-id","access_token":"h.%s.s","refresh_token":"fixture-refresh","account_id":"acct-fixture"},"last_refresh":%q}`,
		claims, time.Now().UTC().Format(time.RFC3339Nano))
	if err := os.WriteFile(authStore, body, 0o600); err != nil {
		t.Fatal(err)
	}
	manifest := domain.Digest(contentaddr.Sum(body))
	st := storetest.Open(t, filepath.Join(root, "freeside.db"), store.Options{})
	enrollments, leaser := credential.NewEnrollmentStore(st), credential.NewStoreLeaser(st)
	const account = "acct-fixture"
	enrollmentID := domain.ClientEnrollmentID(string(identity) + "/codex_cli")
	now := time.Now().UTC()
	holder := domain.InvocationID("enroll-" + string(identity))
	lease, err := enrollments.Begin(t.Context(), domain.AuthIdentity{
		ID: identity, Provider: domain.AuthProviderOpenAI, AccountBinding: account, Enabled: true,
		AuthStoreMutationLease: true, CostOwner: "operator",
		Interim: domain.InterimClientFacts{
			AuthStoreVolume: authStore, RefreshStrategy: domain.RefreshOnDemand, SupportsReadOnlyAuthSnapshot: true,
		},
	}, runnerio.EnrollmentBootstrap{
		Enrollment: domain.ClientEnrollment{
			ID: enrollmentID, AuthIdentityID: identity, HarnessClient: domain.HarnessClientCodexCLI,
			Route: "openai-subscription", AuthMethod: domain.AuthMethodOAuth,
			CredentialMode: domain.CredentialSubscriptionContained, RefreshStrategy: domain.RefreshOnDemand,
			SupportsReadOnlyAuthSnapshot: true, AccountBinding: account,
		},
		Binding: domain.LeaseGenerationBinding{
			EnrollmentID: enrollmentID, AuthStoreVolume: authStore, StoreManifestDigest: &manifest,
		},
	}, holder, now, now.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := enrollments.AppendGeneration(t.Context(), domain.EnrollmentGeneration{
		EnrollmentID: enrollmentID, AuthStoreVolume: authStore, StoreManifestDigest: &manifest,
		LeaseFence: lease.Fence, AccountBinding: account, TokenExpiry: &expires, RecordedAt: now,
	}, now); err != nil {
		t.Fatal(err)
	}
	if err := leaser.Release(t.Context(), identity, holder, lease.Fence, now); err != nil {
		t.Fatal(err)
	}
	cfg := ClaudeDriverConfig{
		ReviewProvider:  mustRoutedReviewProvider(domain.HarnessClientCodexCLI),
		ReviewInputRoot: inputRoot, ReviewAuthMode: runnerio.CodexAuthSubscription,
		ReviewAuthIdentityID: identity, ReviewAuthSnapshot: authStore,
	}
	access := reviewerCodexAccess(cfg, st)
	ctx, cancel := context.WithTimeout(t.Context(), adapterProofBudget)
	defer cancel()
	snapshot, err := access(ctx, cordonAdapterProofRunID,
		&credential.CodexAdmissionGeneration{EnrollmentID: enrollmentID, Generation: 1})
	if err != nil {
		t.Fatalf("the daemon's wiring gave the proof no access snapshot: %v", err)
	}
	if !snapshot.Expires().Equal(expires) {
		t.Fatalf("the snapshot expires at %s, want the stored token's %s", snapshot.Expires(), expires)
	}
}
