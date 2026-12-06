package engine

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

func closureTestPolicy(t *testing.T, gateValue string) domain.ResolvedPolicy {
	t.Helper()
	keys := []domain.PolicyKey{{
		Key: "gates.spec_approval", Value: "true",
		Provenance: domain.KeyProvenance{Source: domain.ProvenancePreset, Digest: domain.Digest("sha256:" + strings.Repeat("a", 64))},
	}}
	if gateValue != "" {
		keys = append(keys, domain.PolicyKey{
			Key: policySourceIssueClosureGate, Value: gateValue,
			Provenance: domain.KeyProvenance{Source: domain.ProvenancePreset, Digest: domain.Digest("sha256:" + strings.Repeat("b", 64))},
		})
	}
	policy, err := domain.NewResolvedPolicy("run-closure", keys)
	if err != nil {
		t.Fatalf("resolved policy: %v", err)
	}
	return policy
}

func TestParseSourceIssueClosureHumanGateEngine(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		value string
		want  bool
	}{
		{"absent defaults to policy approval", "", false},
		{"true is the human gate", "true", true},
		{"false is policy approval", "false", false},
		{"malformed fails closed to the human gate", "sometimes", true},
	}
	for _, tc := range cases {
		if got := parseSourceIssueClosureHumanGate(closureTestPolicy(t, tc.value)); got != tc.want {
			t.Errorf("%s: got %t, want %t", tc.name, got, tc.want)
		}
	}
}

func TestParseSourceIssueURL(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		source   string
		wantRepo string
		wantNum  int
		wantOK   bool
	}{
		{"same-repo issue url", "https://github.com/owner/name/issues/42", "owner/name", 42, true},
		{"non-github host", "https://gitlab.com/owner/name/issues/1", "", 0, false},
		{"pull request path", "https://github.com/owner/name/pull/42", "", 0, false},
		{"empty", "", "", 0, false},
		{"traversal", "https://github.com/owner/name/../evil/issues/1", "", 0, false},
	}
	for _, tc := range cases {
		repo, num, ok := parseSourceIssueURL(tc.source)
		if repo != tc.wantRepo || num != tc.wantNum || ok != tc.wantOK {
			t.Errorf("%s: got (%q,%d,%t), want (%q,%d,%t)", tc.name, repo, num, ok, tc.wantRepo, tc.wantNum, tc.wantOK)
		}
	}
}

func TestValidateClosureCheckpoint(t *testing.T) {
	t.Parallel()
	want := productionClosureCheckpoint{
		Version: productionClosureCheckpointVersion, RunID: "run-x", PublicationID: "pub-x",
	}
	valid := func(mut func(*productionClosureCheckpoint)) productionClosureCheckpoint {
		got := want
		mut(&got)
		return got
	}
	proposal := valid(func(c *productionClosureCheckpoint) {
		c.HasProposal = true
		c.InstanceID = "proposal-1"
		c.Origin = domain.ClosureFlagOriginProposeSite
	})
	if err := validateClosureCheckpoint(proposal, want); err != nil {
		t.Fatalf("valid proposal checkpoint rejected: %v", err)
	}
	policyDefault := proposal
	policyDefault.Origin = domain.ClosureFlagOriginPolicyDefault
	if err := validateClosureCheckpoint(policyDefault, want); err != nil {
		t.Fatalf("valid policy_default checkpoint rejected: %v", err)
	}
	var legacy productionClosureCheckpoint
	if err := json.Unmarshal([]byte(`{"version":"1","run_id":"run-x","publication_id":"pub-x","has_proposal":true,"instance_id":"proposal-1","origin":"propose_site"}`), &legacy); err != nil {
		t.Fatal(err)
	}
	if legacy.Reason != "" || validateClosureCheckpoint(legacy, want) != nil {
		t.Fatalf("legacy checkpoint rejected: %+v", legacy)
	}
	noProposal := valid(func(c *productionClosureCheckpoint) {})
	if err := validateClosureCheckpoint(noProposal, want); err != nil {
		t.Fatalf("valid no-proposal checkpoint rejected: %v", err)
	}
	bad := []productionClosureCheckpoint{
		valid(func(c *productionClosureCheckpoint) { c.Version = "9" }),
		valid(func(c *productionClosureCheckpoint) { c.RunID = "run-other" }),
		valid(func(c *productionClosureCheckpoint) { c.PublicationID = "pub-other" }),
		valid(func(c *productionClosureCheckpoint) { c.HasProposal = true }),
		valid(func(c *productionClosureCheckpoint) { c.InstanceID = "proposal-1" }),
		valid(func(c *productionClosureCheckpoint) {
			c.HasProposal = true
			c.InstanceID = "proposal-1"
			c.Origin = "sideways"
		}),
		valid(func(c *productionClosureCheckpoint) { c.Origin = domain.ClosureFlagOriginProposeSite }),
	}
	for i, got := range bad {
		if err := validateClosureCheckpoint(got, want); !errors.Is(err, domain.ErrParentKeyMismatch) {
			t.Errorf("case %d: got %v, want ErrParentKeyMismatch", i, err)
		}
	}
}

func TestClosureProposalBatchIDIsStableAndDistinct(t *testing.T) {
	t.Parallel()
	if first, second := closureProposalBatchID("run-a"), closureProposalBatchID("run-a"); first != second {
		t.Fatal("batch id is not stable for one run")
	}
	if closureProposalBatchID("run-a") == closureProposalBatchID("run-b") {
		t.Fatal("batch id collides across runs")
	}
	if got := string(closureProposalBatchID("run-a")); !strings.HasPrefix(got, "batch-source-issue-closure-") {
		t.Fatalf("batch id %q lacks the expected prefix", got)
	}
}

func TestProductionClosureCheckpointKeyBindsRunAndPublication(t *testing.T) {
	t.Parallel()
	base := productionClosureCheckpointKey("run-a", "pub-1")
	if base == productionClosureCheckpointKey("run-b", "pub-1") {
		t.Error("closure checkpoint key ignores the run")
	}
	if base == productionClosureCheckpointKey("run-a", "pub-2") {
		t.Error("closure checkpoint key ignores the publication invocation")
	}
}

func publicationClosureWaitEntry(t *testing.T, kind, key string, wait productionClosureWait) store.QueueEntry {
	t.Helper()
	payload, err := json.Marshal(wait)
	if err != nil {
		t.Fatal(err)
	}
	return store.QueueEntry{Kind: kind, IdempotencyKey: key, Payload: payload}
}

func TestClosureWaitRowMustMatchItsKeyKindAndShape(t *testing.T) {
	t.Parallel()
	good := productionClosureWait{
		Version: productionClosureWaitVersion, TaskKey: "task-1", ReadyItemID: "ready-1", InstanceID: "instance-1",
	}
	digests, err := ProductionClosureWaitBackupPayloadDigests(
		publicationClosureWaitEntry(t, KindProductionClosureWait, productionClosureWaitKey("task-1"), good))
	if err != nil || len(digests) != 0 {
		t.Fatalf("valid wait = %v, %v; want no digests and no error", digests, err)
	}
	newer, noReady, noInstance := good, good, good
	newer.Version = "freeside.production-closure-wait/v2"
	noReady.ReadyItemID = ""
	noInstance.InstanceID = ""
	for name, entry := range map[string]store.QueueEntry{
		"another kind":        publicationClosureWaitEntry(t, KindProductionPublicationRequested, productionClosureWaitKey("task-1"), good),
		"another task's key":  publicationClosureWaitEntry(t, KindProductionClosureWait, productionClosureWaitKey("task-2"), good),
		"a newer version":     publicationClosureWaitEntry(t, KindProductionClosureWait, productionClosureWaitKey("task-1"), newer),
		"no ready item":       publicationClosureWaitEntry(t, KindProductionClosureWait, productionClosureWaitKey("task-1"), noReady),
		"no closure instance": publicationClosureWaitEntry(t, KindProductionClosureWait, productionClosureWaitKey("task-1"), noInstance),
	} {
		if _, err := ProductionClosureWaitBackupPayloadDigests(entry); !errors.Is(err, domain.ErrParentKeyMismatch) {
			t.Errorf("%s: %v, want ErrParentKeyMismatch", name, err)
		}
	}
}

func TestClosureHoldOnlyForAnAuthoredRecipeUnderTheHumanGate(t *testing.T) {
	t.Parallel()
	closed, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "store.db"), store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if err := closed.Close(); err != nil {
		t.Fatal(err)
	}
	w := &productionPublicationWorkflow{store: closed}
	gated := productionBinding{resolvedPolicy: closureTestPolicy(t, "true")}
	byPolicy := productionBinding{resolvedPolicy: closureTestPolicy(t, "")}
	for name, tc := range map[string]struct {
		recipe  string
		binding productionBinding
	}{
		"v1 recipe under the gate":  {clientPublicationRecipeV1, gated},
		"authored recipe by policy": {clientPublicationRecipeV2, byPolicy},
	} {
		task := productionPublicationTask{RunID: "run-1", PublicationID: "pub-1", Publication: ProductionPublication{Recipe: tc.recipe}}
		instance, held, err := w.closureHoldInstance(context.Background(), task, tc.binding)
		if held || instance != "" || err != nil {
			t.Errorf("%s: held=%t instance=%q err=%v, want no hold", name, held, instance, err)
		}
	}
}

func TestRetireClosureWaitsRetiresOnlyTheWaitRows(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := storetest.Open(t, filepath.Join(t.TempDir(), "store.db"), store.Options{})
	w := &productionPublicationWorkflow{store: s}
	wait := publicationClosureWaitEntry(t, KindProductionClosureWait, productionClosureWaitKey("task-1"), productionClosureWait{
		Version: productionClosureWaitVersion, TaskKey: "task-1", ReadyItemID: "ready-1", InstanceID: "instance-1",
	})
	if err := s.WriteInternal(ctx, func(tx *store.InternalTx) error {
		if _, _, err := tx.EnqueueOutbox(ctx, wait.IdempotencyKey, wait.Kind, wait.Payload); err != nil {
			return err
		}
		_, _, err := tx.EnqueueOutbox(ctx, "task-1", KindProductionPublicationRequested, []byte(`{}`))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := w.retireClosureWaits(ctx, []string{"task-1", "task-missing"}); err != nil {
		t.Fatalf("retire waits with a missing one: %v", err)
	}
	if err := s.Read(ctx, func(tx *store.ReadTx) error {
		waits, err := tx.ListPendingOutbox(ctx, KindProductionClosureWait)
		if err != nil {
			return err
		}
		tasks, err := tx.ListPendingOutbox(ctx, KindProductionPublicationRequested)
		if err != nil {
			return err
		}
		if len(waits) != 0 || len(tasks) != 1 {
			t.Errorf("pending waits %d and tasks %d, want 0 and 1", len(waits), len(tasks))
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestClosureMergeNamesTheTargetBaseNotTheAdmittedOne(t *testing.T) {
	t.Parallel()
	binding := closureStoreBinding(domain.ResolvedPolicy{RunID: "run-merge"}, "task-1")
	binding.image.RecipeDigest = domain.Digest("sha256:" + strings.Repeat("e", 64))
	task := publicationClosureTask("run-merge", clientPublicationRecipeV2, "")
	tip := strings.Repeat("9", 40)
	w := &productionPublicationWorkflow{}
	checkpoint := productionVerificationCheckpoint{Artifacts: []domain.Artifact{{Digest: domain.Digest("sha256:" + strings.Repeat("a", 64))}}}
	merge, err := w.publicationClosureMerge(task, binding, tip, checkpoint)
	if err != nil || merge.BaseSHA != tip || merge.CandidateHeadSHA != task.HeadSHA || merge.BaseRef != closureStoreBaseRef {
		t.Fatalf("closure merge = %+v, %v; want head %s on %s at %s", merge, err, task.HeadSHA, closureStoreBaseRef, tip)
	}
}

func TestNoProposalAnswerHandsThePublisherTheClientSourceLink(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, policy, _ := seedClosureChainWithSource(t, "run-link", nil)
	w := &productionPublicationWorkflow{store: s}
	source := "https://github.com/other/repo/issues/9"
	task := publicationClosureTask(policy.RunID, clientPublicationRecipeV2, source)
	if err := w.putClosureCheckpoint(ctx, publicationClosureKey(task), publicationClosureWant(task)); err != nil {
		t.Fatal(err)
	}
	var candidate publish.Candidate
	if err := w.applyClosureReference(ctx, task, &candidate); err != nil {
		t.Fatal(err)
	}
	if candidate.SourceIssueURL != source || candidate.ClosureInstanceID != "" {
		t.Fatalf("candidate reference = (%q, %q), want the link %q and no instance",
			candidate.SourceIssueURL, candidate.ClosureInstanceID, source)
	}
}

func TestPublicationClosureSkipsARecipeWithoutAnAuthor(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, policy, taskID := seedClosureChain(t, "run-v1")
	w := &productionPublicationWorkflow{store: s}
	task := publicationClosureTask(policy.RunID, clientPublicationRecipeV1, "")
	if err := w.reconcilePublicationClosure(ctx, task, closureStoreBinding(policy, taskID), closureStoreBaseSHA,
		productionVerificationCheckpoint{}, exec.ReviewInstructionBinding{}, "", nil); err != nil {
		t.Fatalf("reconcile v1 closure: %v", err)
	}
	if _, found, err := w.loadClosureCheckpoint(ctx, publicationClosureKey(task), publicationClosureWant(task)); err != nil || found {
		t.Fatalf("v1 closure checkpoint: found=%t err=%v, want none", found, err)
	}
}
