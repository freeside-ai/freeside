package ward

import (
	"bytes"
	"errors"
	"os"
	"testing"
)

func stagedVolumeClaimsPromptHandoff(t *testing.T) (*handoffFixture, HandoffSpec, handoffNames) {
	t.Helper()
	fx := newHandoffFixture(t)
	hs := fx.seed(t)
	hs.Agent.LaunchState = LaunchStateClaudeClean
	hs.Agent.PromptFile = NewPromptFile([]byte("approved prompt"))
	return fx, hs, namesFor(hs.RunID)
}

func TestStagedVolumeSeedsNetworklessAndProvesThroughAReadOnlyObserverBeforeTheWriter(t *testing.T) {
	t.Parallel()
	fx, hs, names := stagedVolumeClaimsPromptHandoff(t)
	var created []ContainerSpec
	fx.rt.onCreateContainer = func(spec ContainerSpec) error {
		created = append(created, spec)
		return nil
	}
	result, err := fx.backend(t).Handoff(t.Context(), hs)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(result.ExportDir) })
	order := map[string]int{}
	byName := map[string]ContainerSpec{}
	for i, spec := range created {
		order[spec.Name] = i
		byName[spec.Name] = spec
	}
	seeder, observer := byName[names.PromptSeeder], byName[names.PromptObserver]
	if !seeder.NetworkDisabled || seeder.Network != "" {
		t.Fatalf("prompt seeder network = %q disabled=%t, want network-disabled", seeder.Network, seeder.NetworkDisabled)
	}
	if len(observer.Mounts) != 1 || observer.Mounts[0].Source != names.Prompt || !observer.Mounts[0].ReadOnly {
		t.Fatalf("prompt observer mounts = %+v, want the prompt volume read-only alone", observer.Mounts)
	}
	agent, ok := order[names.Agent]
	if !ok || order[names.PromptSeeder] >= order[names.PromptObserver] || order[names.PromptObserver] >= agent {
		t.Fatalf("creation order = %v, want seeder, then observer, then writer", order)
	}
	if !bytes.Equal(fx.rt.promptState[names.Prompt], hs.Agent.PromptFile.Body) {
		t.Fatal("staged prompt bytes never reached the volume")
	}
}

func TestStagedVolumeSeederAndObserverEachPassTheSeedRoleAllowlistBeforeTheWriter(t *testing.T) {
	t.Parallel()
	for _, role := range []string{"seeder", "observer"} {
		t.Run(role, func(t *testing.T) {
			t.Parallel()
			fx, hs, names := stagedVolumeClaimsPromptHandoff(t)
			target := names.PromptSeeder
			if role == "observer" {
				target = names.PromptObserver
			}
			fx.rt.onInspect = func(id string, rep InspectReport) (InspectReport, error) {
				if id == target {
					rep.SSH = true
				}
				return rep, nil
			}
			fx.rt.onCreateContainer = func(spec ContainerSpec) error {
				if spec.Name == names.Agent {
					return errors.New("writer created after a staged role failed its allowlist")
				}
				return nil
			}
			result, err := fx.backend(t).Handoff(t.Context(), hs)
			if result != nil {
				t.Cleanup(func() { _ = os.RemoveAll(result.ExportDir) })
			}
			wantCheckFailure(t, err, CheckControlPlaneIsolation)
			if fx.rt.callIndex("create-container "+names.Agent) >= 0 {
				t.Fatal("writer created after a staged role failed its allowlist")
			}
			fx.assertReaped(t)
		})
	}
}
