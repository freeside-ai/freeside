package ward

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/golden"
	"github.com/freeside-ai/freeside/daemon/internal/wardname"
)

type handoffRoleOrder struct {
	Teardown             []string                 `json:"teardown"`
	RecoveryAdoptionReap []string                 `json:"recovery_adoption_reap"`
	RecoveryAttempted    []recoveryAttemptedClaim `json:"recovery_attempted"`
	RuntimeResourceNames RuntimeResourceNames     `json:"runtime_resource_names"`
	FullConformanceNames RuntimeResourceNames     `json:"full_conformance_runtime_resource_names"`
}

type recoveryAttemptedClaim struct {
	Spec    string   `json:"spec"`
	Deletes []string `json:"deletes"`
}

const handoffRoleRegistryRunID = "golden-registry"

func TestHandoffRoleOrder(t *testing.T) {
	t.Parallel()
	got := handoffRoleOrder{
		Teardown:             handoffRoleTeardownDeletes(t),
		RecoveryAdoptionReap: handoffRoleAdoptionReaps(t),
		RuntimeResourceNames: sortedResourceNames(RuntimeResourceNamesFor(testHandoffSpec().RunID)),
		FullConformanceNames: sortedResourceNames(FullConformanceRuntimeResourceNamesFor(testHandoffSpec().RunID, handoffRoleRegistryRunID)),
	}
	for _, tc := range []struct {
		name   string
		enable func(*HandoffSpec)
	}{
		{"plain", func(*HandoffSpec) {}},
		{"claude_clean", func(hs *HandoffSpec) {
			hs.Agent.LaunchState = LaunchStateClaudeClean
		}},
		{"claude_clean_prompt_file", func(hs *HandoffSpec) {
			hs.Agent.LaunchState = LaunchStateClaudeClean
			hs.Agent.PromptFile = NewPromptFile([]byte("prompt"))
		}},
		{"claude_clean_prompt_file_inputs", func(hs *HandoffSpec) {
			hs.Agent.LaunchState = LaunchStateClaudeClean
			hs.Agent.PromptFile = NewPromptFile([]byte("prompt"))
			hs.Agent.Inputs, _ = testInputs("task/shot.png", "pixels")
		}},
	} {
		got.RecoveryAttempted = append(got.RecoveryAttempted, recoveryAttemptedClaim{
			Spec:    tc.name,
			Deletes: handoffRoleCanceledRecoveryDeletes(t, tc.enable),
		})
	}
	body, err := json.MarshalIndent(got, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	golden.Assert(t, "handoff-role-order", append(body, '\n'))
}

func handoffRoleTeardownDeletes(t *testing.T) []string {
	t.Helper()
	fx := newRecoveryFixture(t)
	runID := testHandoffSpec().RunID
	names := namesFor(runID)
	standEveryHandoffObject(t, fx, runID, names)
	st := &runState{ownershipLabel: Label{Key: ownershipLabelKey, Value: testRecoveryToken}}
	for _, claim := range []*objectClaim{
		&st.prompt, &st.promptSeeder, &st.promptObserver,
		&st.inputs, &st.inputsSeeder, &st.inputsObserver,
		&st.workspace, &st.buildCache, &st.buildCacheSeeder,
		&st.liveRead, &st.liveReadSeeder,
		&st.instructions, &st.configRoot, &st.continuity, &st.sessionScratch,
		&st.seeder, &st.observer, &st.instructionSeeder, &st.instructionObserver,
		&st.configRootSeeder, &st.configRootObserver, &st.continuityObserver, &st.scratchObserver,
		&st.writerObserver, &st.credObsPre, &st.credObsPost, &st.agent, &st.exporter, &st.network,
	} {
		claim.attempted = true
	}
	start := fx.rt.callCount()
	if err := fx.backend(t).teardown(context.Background(), names, st); err != nil {
		t.Fatalf("teardown = %v", err)
	}
	deletes := handoffRoleDeletes(fx, runID, start, "")
	if len(deletes) != 29 {
		t.Fatalf("teardown deleted %d objects, want all 29: %q", len(deletes), deletes)
	}
	return deletes
}

func handoffRoleAdoptionReaps(t *testing.T) []string {
	t.Helper()
	fx := newRecoveryFixture(t)
	hs := testHandoffSpec()
	fx.openRecord(t, hs)
	if err := fx.j.MarkWriterComplete(context.Background(), hs.RunID); err != nil {
		t.Fatal(err)
	}
	names := namesFor(hs.RunID)
	standEveryHandoffObject(t, fx, hs.RunID, names)
	fx.rt.mu.Lock()
	delete(fx.rt.ctrs, names.Agent)
	fx.rt.mu.Unlock()
	start := fx.rt.callCount()
	_, _ = fx.recover(t, hs.RunID, hs)
	reaps := handoffRoleDeletes(fx, hs.RunID, start, "create-container ")
	if len(reaps) != 18 {
		t.Fatalf("adoption reaped %d containers, want 18: %q", len(reaps), reaps)
	}
	return reaps
}

func handoffRoleCanceledRecoveryDeletes(t *testing.T, enable func(*HandoffSpec)) []string {
	t.Helper()
	fx := newRecoveryFixture(t)
	hs := fx.seed(t)
	enable(&hs)
	if len(hs.Agent.Inputs) > 0 {
		_, fx.cfg.InputBlobs = testInputs("task/shot.png", "pixels")
	}
	fx.openRecord(t, hs)
	if err := fx.j.MarkCancellationRequested(context.Background(), hs.RunID); err != nil {
		t.Fatal(err)
	}
	names := namesFor(hs.RunID)
	standEveryHandoffObject(t, fx, hs.RunID, names)
	start := fx.rt.callCount()
	_, _ = fx.recover(t, hs.RunID, hs)
	return handoffRoleDeletes(fx, hs.RunID, start, "")
}

func standEveryHandoffObject(t *testing.T, fx *recoveryFixture, runID string, names handoffNames) {
	t.Helper()
	ctx := context.Background()
	labels := fx.runLabels(runID)
	for _, name := range []string{
		names.PromptSeeder, names.PromptObserver, names.InputsSeeder, names.InputsObserver,
		names.Seeder, names.Observer, names.InstructionSeeder, names.InstructionObserver,
		names.ConfigRootSeeder, names.ConfigRootObserver, names.ContinuityObserver,
		names.ScratchObserver, names.WriterObserver, names.CredObsPre, names.CredObsPost,
		names.Agent, names.Exporter, names.BuildCacheSeeder, names.LiveReadSeeder,
	} {
		fx.worldContainer(t, ContainerSpec{
			Size:    testContainerSize,
			Name:    name,
			Image:   "example.test/img@sha256:" + strings.Repeat("9", 64),
			Command: []string{"sh"},
			Labels:  labels,
		}, false)
	}
	for _, name := range []string{
		names.Prompt, names.Inputs, names.Workspace, names.Instructions,
		names.ConfigRoot, names.Continuity, names.SessionScratch, names.BuildCache, names.LiveRead,
	} {
		fx.worldVolume(t, name, labels)
	}
	if err := fx.rt.CreateNetwork(ctx, names.Network, labels); err != nil {
		t.Fatal(err)
	}
}

func handoffRoleDeletes(fx *recoveryFixture, runID string, start int, stop string) []string {
	fx.rt.mu.Lock()
	defer fx.rt.mu.Unlock()
	prefix := wardname.Name(wardname.HandoffPrefix, runID, "")
	var deletes []string
	for _, call := range fx.rt.calls[start:] {
		if stop != "" && strings.HasPrefix(call, stop) {
			break
		}
		kind, name, ok := strings.Cut(call, " ")
		if !ok || !strings.HasPrefix(kind, "delete-") {
			continue
		}
		deletes = append(deletes, kind+" "+strings.TrimPrefix(name, prefix))
	}
	return deletes
}

func sortedResourceNames(r RuntimeResourceNames) RuntimeResourceNames {
	return RuntimeResourceNames{
		Containers: slices.Sorted(slices.Values(r.Containers)),
		Volumes:    slices.Sorted(slices.Values(r.Volumes)),
		Networks:   slices.Sorted(slices.Values(r.Networks)),
	}
}

func TestInstructionObserverAttestsExactlyTheBundleOrAnEmptyOverlay(t *testing.T) {
	t.Parallel()
	script := instructionObserverScript("nonce")
	file := shellQuote(instructionVolumeTarget + "/" + instructionFileName)
	for _, required := range []string{
		"if [ -f " + file + " ] && [ ! -L " + file + " ]; then p=yes;",
		"-mindepth 1 -maxdepth 1 -print",
		`{ [ "$p" = yes ] && [ "$n" = 1 ]; }`,
		`{ [ "$p" = no ] && [ "$n" = 0 ]; }`,
	} {
		if !strings.Contains(script, required) {
			t.Errorf("instruction observer omits %q: %s", required, script)
		}
	}
}
