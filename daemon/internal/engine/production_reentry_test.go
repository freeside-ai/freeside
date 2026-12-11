package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/importer"
	"github.com/freeside-ai/freeside/daemon/internal/projectimage"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
	"github.com/freeside-ai/freeside/daemon/internal/verify"
	"github.com/freeside-ai/freeside/daemon/internal/ward"
)

func reentrySuccessorForTest(
	predecessor domain.ItemID, reason domain.ReadinessInvalidationReason,
) domain.PublicationSuccessor {
	return domain.PublicationSuccessor{
		Version:                 domain.PublicationReentryVersion,
		RunID:                   "run-reentry",
		PredecessorItemID:       predecessor,
		PriorReviewInvocationID: ProductionReviewInvocationID("run-reentry", 1),
		ReviewRound:             2,
		Origin:                  domain.PublicationSuccessorReadinessInvalidation,
		Reentry: &domain.PublicationSuccessorReentry{
			Reason:  reason,
			BaseSHA: strings.Repeat("b", 40),
			HeadSHA: strings.Repeat("c", 40),
		},
	}
}

func TestEscalateReentryFindingsLeavesNonExecutableDecisionSurface(t *testing.T) {
	t.Parallel()
	f := newFindingAdjudicationFixture(t, domain.FindingSeverityP1, nil, "low", "high")
	f.workflow.workDir = t.TempDir()

	state, err := f.workflow.escalateReentryFindings(f.ctx, f.task, f.record)
	if err != nil {
		t.Fatalf("escalate re-entry findings: %v", err)
	}
	if state != productionReviewEscalated {
		t.Fatalf("escalation state = %v, want %v", state, productionReviewEscalated)
	}
	if err := f.store.Read(f.ctx, func(tx *store.ReadTx) error {
		item, readErr := tx.GetAttentionItem(f.ctx, productionReviewItemID(f.task.RunID, f.record.Round))
		if readErr != nil {
			return readErr
		}
		if item.Offers(domain.ActionAdjudicateFindings) || item.ReviewDispute != nil ||
			!item.Offers(domain.ActionDiscuss) || !item.Offers(domain.ActionStop) {
			t.Fatalf("re-entry finding surface = %#v", item)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestReentryTaskRoundTripsThroughTheLaneDecoder(t *testing.T) {
	t.Parallel()
	successor := reentrySuccessorForTest(
		productionReadyItemID("run-reentry"), domain.ReadinessInvalidationBaseAdvanced)
	task := newReentryTask("project-reentry", successor)
	if err := task.validate(); err != nil {
		t.Fatalf("new re-entry task: %v", err)
	}
	payload, err := json.Marshal(task)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := decodeProductionPublicationTask(store.QueueEntry{
		IdempotencyKey: successor.TaskKey(), Kind: KindProductionPublicationRequested,
		Payload: payload,
	})
	if err != nil {
		t.Fatalf("decode re-entry task: %v", err)
	}
	if !decoded.reentersInPlace() || decoded.intentKey() != successor.TaskKey() ||
		decoded.readyItemID() != successor.ReadyItemID() ||
		decoded.blockedItemID() != successor.BlockedItemID() ||
		decoded.HeadSHA != successor.Reentry.HeadSHA {
		t.Fatalf("decoded re-entry task = %#v", decoded)
	}
	if run, ok := productionRunIDFromPendingTaskKey(successor.TaskKey()); !ok || run != successor.RunID {
		t.Fatalf("task key %q attributed to run %q, %t", successor.TaskKey(), run, ok)
	}

	for name, edit := range map[string]func(*productionPublicationTask){
		"another head":    func(task *productionPublicationTask) { task.HeadSHA = strings.Repeat("d", 40) },
		"another run":     func(task *productionPublicationTask) { task.RunID = "run-other" },
		"no project":      func(task *productionPublicationTask) { task.ProjectID = "" },
		"publication id":  func(task *productionPublicationTask) { task.PublicationID = "publish-other" },
		"verification id": func(task *productionPublicationTask) { task.VerificationID = "verify-other" },
		"summary":         func(task *productionPublicationTask) { task.Summary = "exported" },
		"replay":          func(task *productionPublicationTask) { task.Replay.HeadSHA = task.HeadSHA },
		"publication":     func(task *productionPublicationTask) { task.Publication.Title = "Title" },
		"artifacts":       func(task *productionPublicationTask) { task.Artifacts = []domain.Digest{"sha256:artifact"} },
		"short base": func(task *productionPublicationTask) {
			edited := *task.Successor
			reentry := *edited.Reentry
			reentry.BaseSHA = "abc"
			edited.Reentry = &reentry
			task.Successor = &edited
		},
	} {
		edited := task
		edit(&edited)
		if err := edited.validate(); !errors.Is(err, domain.ErrParentKeyMismatch) {
			t.Errorf("%s: validate = %v, want a parent-key mismatch", name, err)
		}
	}
}

func TestReentryVerificationCheckpointKeyNamesTheCycle(t *testing.T) {
	t.Parallel()
	first := reentrySuccessorForTest(
		productionReadyItemID("run-reentry"), domain.ReadinessInvalidationBaseAdvanced)
	second := reentrySuccessorForTest(first.ReadyItemID(), domain.ReadinessInvalidationBaseAdvanced)
	second.ReviewRound, second.PriorReviewInvocationID = 3, ProductionReviewInvocationID("run-reentry", 2)
	keys := []string{
		productionVerificationCheckpointKey("run-reentry", first.Reentry.HeadSHA, ""),
		newReentryTask("project-reentry", first).verificationCheckpointKey(),
		newReentryTask("project-reentry", second).verificationCheckpointKey(),
	}
	if keys[0] == keys[1] || keys[1] == keys[2] || keys[0] == keys[2] {
		t.Fatalf("checkpoint keys collide: %q", keys)
	}
}

func TestReentryCheckpointLoaderAcceptsAPreUpgradeRow(t *testing.T) {
	t.Parallel()
	successor := reentrySuccessorForTest(
		productionReadyItemID("run-reentry"), domain.ReadinessInvalidationBaseAdvanced)
	task := newReentryTask("project-reentry", successor)
	binding := productionBinding{image: domain.ProjectImage{ID: "sha256:image", RecipeDigest: "sha256:recipe"}}
	binding.admission.Base.BaseSHA = successor.Reentry.BaseSHA
	raw, err := json.MarshalIndent(verify.Report{
		HeadSHA: task.HeadSHA, BaseSHA: successor.Reentry.BaseSHA,
		RecipeDigest: binding.image.RecipeDigest, Outcome: verify.OutcomePassed,
	}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	raw = append(raw, '\n')
	artifacts := []domain.Artifact{{
		Type: domain.ArtifactKindVerificationReport, Digest: domain.Digest(contentaddr.Sum(raw)),
		Provenance: domain.Provenance{ProducerInvocationID: task.verificationInvocationID()},
	}}
	evidence, err := domain.ComputeEvidenceSnapshotDigest(artifacts)
	if err != nil {
		t.Fatal(err)
	}
	v1 := productionReentryCheckpoint{
		Version: productionReentryCheckpointVersionV1, TaskKey: task.intentKey(),
		BaseSHA: successor.Reentry.BaseSHA, HeadSHA: task.HeadSHA, ProjectImage: "sha256:image",
		Outcome: domain.VerificationPassed, RecipeDigest: "sha256:recipe",
		EvidenceSnapshotDigest: evidence, Artifacts: artifacts,
	}
	v2 := v1
	v2.Version, v2.TreeSHA = productionReentryCheckpointVersionV2, strings.Repeat("7", 40)
	v3 := v2
	v3.Version = productionReentryCheckpointVersion
	v1WithTree, v2WithoutTree, v3WithoutTree := v1, v2, v3
	v1WithTree.TreeSHA, v2WithoutTree.TreeSHA, v3WithoutTree.TreeSHA = v2.TreeSHA, "", ""
	v2Reusing := v2
	v2Reusing.ReusedInvocationID = task.verificationInvocationID()
	for name, tc := range map[string]struct {
		checkpoint productionReentryCheckpoint
		want       error
	}{
		"v1 without a tree":  {v1, nil},
		"v2 with a tree":     {v2, nil},
		"v3 with a tree":     {v3, nil},
		"v1 with a tree":     {v1WithTree, domain.ErrParentKeyMismatch},
		"v2 without a tree":  {v2WithoutTree, domain.ErrParentKeyMismatch},
		"v3 without a tree":  {v3WithoutTree, domain.ErrParentKeyMismatch},
		"v2 naming a reused": {v2Reusing, domain.ErrParentKeyMismatch},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			st := storetest.Open(t, filepath.Join(t.TempDir(), "store.db"), store.Options{})
			payload, err := json.Marshal(tc.checkpoint)
			if err != nil {
				t.Fatal(err)
			}
			if err := st.WriteInternal(ctx, func(tx *store.InternalTx) error {
				_, _, err := tx.RecordInbox(ctx, task.verificationCheckpointKey(), productionReentryCheckpointKind, payload)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			w := &productionPublicationWorkflow{store: st, artifacts: &findingAdjudicationArtifactStore{
				bodies: map[domain.Digest][]byte{artifacts[0].Digest: raw},
			}}
			got, found, err := w.loadReentryCheckpoint(ctx, task.reentryCheckpointKey(), task, binding)
			if !errors.Is(err, tc.want) {
				t.Fatalf("loadReentryCheckpoint = %v, want %v", err, tc.want)
			}
			if tc.want == nil && (!found || got.Version != tc.checkpoint.Version || got.TreeSHA != tc.checkpoint.TreeSHA) {
				t.Fatalf("loadReentryCheckpoint = %+v, %v; want the stored checkpoint", got, found)
			}
		})
	}
}

func TestReentryCheckpointIsCleanOnlyWhenPassedWithNoFindings(t *testing.T) {
	t.Parallel()
	passed := productionReentryCheckpoint{Outcome: domain.VerificationPassed}
	flagged := passed
	flagged.Findings = []domain.CandidateFinding{{}}
	failed := productionReentryCheckpoint{Outcome: domain.VerificationFailed}
	if !passed.clean() || flagged.clean() || failed.clean() || (productionReentryCheckpoint{}).clean() {
		t.Fatal("clean() does not require a passed outcome with no findings")
	}
	checkpoint := productionReentryCheckpoint{
		BaseSHA: strings.Repeat("b", 40), HeadSHA: strings.Repeat("c", 40),
		EvaluatedSHA: strings.Repeat("e", 40), Outcome: domain.VerificationPassed,
	}
	view := checkpoint.view("freeside-ai/example")
	if view.Authorization.ID != "" || view.Authorization.BaseSHA != checkpoint.BaseSHA ||
		view.Authorization.HeadSHA != checkpoint.HeadSHA || view.Imported.CommitSHA != checkpoint.HeadSHA {
		t.Fatalf("checkpoint view = %#v", view)
	}
}

func TestParseNameStatus(t *testing.T) {
	t.Parallel()
	got, err := parseNameStatus([]byte("A\x00new.txt\x00M\x00changed.txt\x00T\x00retyped\x00D\x00gone.txt\x00M\x00bad\xff\x00"))
	if err != nil {
		t.Fatal(err)
	}
	want := []importer.Change{
		{Kind: importer.ChangeAdded, Path: "new.txt"},
		{Kind: importer.ChangeModified, Path: "changed.txt"},
		{Kind: importer.ChangeModified, Path: "retyped"},
		{Kind: importer.ChangeDeleted, Path: "gone.txt"},
		{Kind: importer.ChangeModified, PathHex: "626164ff"},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("changes = %#v, want %#v", got, want)
	}
	if got, err := parseNameStatus(nil); err != nil || len(got) != 0 {
		t.Fatalf("empty diff = %#v, %v", got, err)
	}
	for name, out := range map[string]string{
		"rename":       "R100\x00old\x00",
		"missing path": "M\x00",
		"empty path":   "M\x00\x00",
		"odd fields":   "M\x00a\x00D\x00",
	} {
		if _, err := parseNameStatus([]byte(out)); !errors.Is(err, domain.ErrCardFactInconsistent) {
			t.Errorf("%s: err = %v, want a refusal", name, err)
		}
	}
}

func TestReentryStopReasonsNameTheCommits(t *testing.T) {
	t.Parallel()
	task := newReentryTask("project-reentry", reentrySuccessorForTest(
		productionReadyItemID("run-reentry"), domain.ReadinessInvalidationHeadChanged))
	missing := reentryMissingHeadReason(task, "feature\nbranch")
	if !strings.Contains(missing, task.HeadSHA) || strings.Contains(missing, "\n") {
		t.Fatalf("missing-head reason = %q", missing)
	}
	base := task.Successor.Reentry.BaseSHA
	undescended := reentryUndescendedHeadReason(task, base)
	if !strings.Contains(undescended, task.HeadSHA) || !strings.Contains(undescended, base) ||
		!strings.Contains(undescended, "Inspect the pull request") {
		t.Fatalf("head-change undescended reason = %q", undescended)
	}

	legacy := newReentryTask("project-reentry", reentrySuccessorForTest(
		productionReadyItemID("run-reentry"), domain.ReadinessInvalidationBaseAdvanced))
	legacyBase := legacy.Successor.Reentry.BaseSHA
	advanced := reentryUndescendedHeadReason(legacy, legacyBase)
	if !strings.Contains(advanced, legacy.HeadSHA) || !strings.Contains(advanced, legacyBase) ||
		!strings.Contains(advanced, "revision 110") || strings.Contains(advanced, "Inspect") {
		t.Fatalf("base-advanced undescended reason = %q", advanced)
	}
}

func TestReentryStopsOnlyOnRefusalsTheTreeCauses(t *testing.T) {
	t.Parallel()
	task := newReentryTask("project-reentry", reentrySuccessorForTest(
		productionReadyItemID("run-reentry"), domain.ReadinessInvalidationHeadChanged))
	base := task.Successor.Reentry.BaseSHA
	for _, stop := range []struct {
		cause error
		names string
	}{
		{verify.ErrSymlinkEntrypoint, "entrypoint is a symbolic link"},
		{verify.ErrMalformedTree, "paths that cannot be materialized safely"},
		{verify.ErrWorkspaceMismatch, "did not materialize faithfully"},
		{verify.ErrHistoryUnavailable, "more than one merge base"},
		{
			fmt.Errorf("tree path %q: %w: %w", ".git/config", verify.ErrHistoryUnavailable, verify.ErrMalformedTree),
			"paths that cannot be materialized safely",
		},
	} {
		err := fmt.Errorf("clean re-entry verification: path %q\n%s: %w",
			"scripts/verify.sh", strings.Repeat("p", 4096), stop.cause)
		reason, stopped := reentryUnverifiableTreeReason(task, base, err)
		if !stopped || !strings.Contains(reason, task.HeadSHA) || !strings.Contains(reason, base) ||
			!strings.Contains(reason, stop.names) ||
			strings.Contains(reason, "\n") || len(reason) > 4*reentryQuotedTextLimit {
			t.Errorf("%v: stop = %t, reason (%d bytes) = %q", stop.cause, stopped, len(reason), reason)
		}
	}
	for _, cause := range []error{
		nil, verify.ErrGitPlumbing, verify.ErrRecipeInvalid, verify.ErrHeadMismatch,
		verify.ErrBaseMismatch, verify.ErrRoomUnavailable, context.Canceled,
		failedMergeBaseForTest(),
	} {
		if reason, stop := reentryUnverifiableTreeReason(task, base, cause); stop || reason != "" {
			t.Errorf("%v: stop = %t, reason = %q; want an error the lane sees", cause, stop, reason)
		}
	}
}

func TestVerificationStateContradictionsAreNotRetried(t *testing.T) {
	t.Parallel()
	for _, err := range []error{
		fmt.Errorf("recipe names execution class %q with no room: %w", verify.ClassMacOSHost, verify.ErrRoomUnavailable),
		fmt.Errorf("%s and %s have 2 merge bases, want exactly one: %w",
			strings.Repeat("a", 40), strings.Repeat("b", 40), verify.ErrHistoryUnavailable),
	} {
		if !productionVerificationStateContradiction(err) {
			t.Errorf("%v was classed as retryable", err)
		}
	}
}

func failedMergeBaseForTest() error {
	return fmt.Errorf("merge base of %s and %s: %w: %w",
		strings.Repeat("a", 40), strings.Repeat("b", 40), verify.ErrHistoryUnavailable, verify.ErrGitPlumbing)
}

func TestReentryStopsOnBaseTheImageCannotServe(t *testing.T) {
	t.Parallel()
	task := newReentryTask("project-reentry", reentrySuccessorForTest(
		productionReadyItemID("run-reentry"), domain.ReadinessInvalidationBaseAdvanced))
	base := task.Successor.Reentry.BaseSHA
	image, err := domain.NewProjectImage(domain.ProjectImageInput{
		Repository: "freeside-ai/fixture", RepositoryID: 1,
		CommitSHA:          strings.Repeat("a", 40),
		RecipeDigest:       domain.Digest("sha256:" + strings.Repeat("b", 64)),
		PreparationCommand: []string{"/usr/local/bin/freeside-project-prepare"},
		BaseImageRef:       domain.ImageRef("127.0.0.1:5100/agent@sha256:" + strings.Repeat("c", 64)),
		ImageRef:           domain.ImageRef("127.0.0.1:5100/project@sha256:" + strings.Repeat("d", 64)),
	})
	if err != nil {
		t.Fatal(err)
	}
	refusal := image.AdmissibleAt(domain.ProjectImageBaseInputs{CommitSHA: base}, "")
	reason, stop := reentryUnservedBaseReason(task, base, fmt.Errorf("verify: %w", refusal))
	if !stop || !strings.Contains(reason, task.HeadSHA) || !strings.Contains(reason, base) ||
		!strings.Contains(reason, "rebuild the image") || strings.Contains(reason, "\n") ||
		len(reason) > 4*reentryQuotedTextLimit {
		t.Errorf("stop = %t, reason (%d bytes) = %q", stop, len(reason), reason)
	}
	for _, cause := range []error{
		nil, domain.ErrParentKeyMismatch, verify.ErrGitPlumbing, verify.ErrCommitFileUnreadable,
		context.Canceled,
	} {
		if reason, stop := reentryUnservedBaseReason(task, base, cause); stop || reason != "" {
			t.Errorf("%v: stop = %t, reason = %q; want an error the lane sees", cause, stop, reason)
		}
	}
}

func TestReentryStopsOnAVerificationMemoryLimitKill(t *testing.T) {
	t.Parallel()
	task := newReentryTask("project-reentry", reentrySuccessorForTest(
		productionReadyItemID("run-reentry"), domain.ReadinessInvalidationBaseAdvanced))
	base := task.Successor.Reentry.BaseSHA
	kill := func(class runnerio.LaunchClass) error {
		return fmt.Errorf("clean re-entry verification: %w", &ward.MemoryLimitError{
			Class: class, Size: runnerio.DefaultLaunchSize(class), Cause: errors.New("exited 137"),
		})
	}
	reason, stop := reentryMemoryLimitReason(task, base, kill(runnerio.LaunchVerification))
	if !stop || !strings.Contains(reason, task.HeadSHA) || !strings.Contains(reason, base) ||
		!strings.Contains(reason, runnerio.PolicyVerificationMemoryMiB) {
		t.Errorf("stop = %t, reason = %q", stop, reason)
	}
	for _, cause := range []error{
		nil, kill(runnerio.LaunchWriter), kill(runnerio.LaunchReview), verify.ErrGitPlumbing,
		productionPublicationRetryableError(errors.New("runtime unavailable")),
	} {
		if reason, stop := reentryMemoryLimitReason(task, base, cause); stop || reason != "" {
			t.Errorf("%v: stop = %t, reason = %q; want no memory-limit stop", cause, stop, reason)
		}
	}
	facts, err := definitivePublishBlockFacts(productionBlockMemoryLimit)
	if err != nil || facts.HoldReason == nil || *facts.HoldReason != domain.HoldVerificationMemoryLimit ||
		facts.TrustRule != nil {
		t.Fatalf("memory-limit block facts = %+v, %v", facts, err)
	}
	if cause, ok := productionBlockReason(productionBlockMemoryLimit); !ok || cause != domain.HoldVerificationMemoryLimit {
		t.Fatalf("memory-limit block observation = %q, %t", cause, ok)
	}
}

func TestReentryDiffDescribesTheEvaluatedCommit(t *testing.T) {
	t.Parallel()
	repo := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		return strings.TrimSpace(string(runRemediationGit(t, repo, nil, args...)))
	}
	write := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(repo, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		git("add", "-A")
	}
	git("init", "-q", "-b", "main", "--object-format=sha1")
	write("file.txt", "one\n")
	git("commit", "-q", "-m", "base")
	git("checkout", "-q", "-b", "feature")
	write("feature.txt", "feature\nlines\n")
	git("commit", "-q", "-m", "head")
	head := git("rev-parse", "HEAD")
	git("checkout", "-q", "main")
	write("upstream.txt", "upstream\n")
	git("commit", "-q", "-m", "advance")
	base := git("rev-parse", "HEAD")
	git("merge", "-q", "--no-ff", "-m", "merge", "feature")
	merge := git("rev-parse", "HEAD")

	workflow := &productionPublicationWorkflow{workDir: t.TempDir()}
	changes, stats, err := workflow.reentryDiff(t.Context(), repo, base, merge, head)
	if err != nil {
		t.Fatal(err)
	}
	if want := []importer.Change{{Kind: importer.ChangeAdded, Path: "feature.txt"}}; !slices.Equal(changes, want) {
		t.Fatalf("changes = %#v, want %#v", changes, want)
	}
	if stats.BaseSHA != base || stats.HeadSHA != head || stats.FilesChanged != 1 ||
		stats.Additions != 2 || stats.Deletions != 0 {
		t.Fatalf("diff stats = %#v", stats)
	}
}

func TestHandoffStopsOnCausesTheTipDecides(t *testing.T) {
	t.Parallel()
	task := newReentryTask("project-handoff", reentrySuccessorForTest(
		productionReadyItemID("run-reentry"), domain.ReadinessInvalidationBaseAdvanced))
	tip, merge := strings.Repeat("e", 40), strings.Repeat("f", 40)
	image, err := domain.NewProjectImage(domain.ProjectImageInput{
		Repository: "freeside-ai/fixture", RepositoryID: 1,
		CommitSHA:          strings.Repeat("a", 40),
		RecipeDigest:       domain.Digest("sha256:" + strings.Repeat("b", 64)),
		PreparationCommand: []string{"/usr/local/bin/freeside-project-prepare"},
		BaseImageRef:       domain.ImageRef("127.0.0.1:5100/agent@sha256:" + strings.Repeat("c", 64)),
		ImageRef:           domain.ImageRef("127.0.0.1:5100/project@sha256:" + strings.Repeat("d", 64)),
	})
	if err != nil {
		t.Fatal(err)
	}
	refusal := rebuildRefusal{clause: projectimage.RebuildRefusalUnpinnedSource, detail: `"left-pad"`}
	longPath := fmt.Sprintf("path %q\n%s", "scripts/verify.sh", strings.Repeat("p", 4096))
	for _, stop := range []struct {
		name      string
		err       error
		firstLine string
	}{
		{
			"rebuild refused", fmt.Errorf("verify: %w", &reentryRebuildRefusal{refusal: refusal}),
			"Project image rebuild refused: " + refusal.account(),
		},
		{
			"symlinked entrypoint", fmt.Errorf("clean re-entry verification: %s: %w", longPath, verify.ErrSymlinkEntrypoint),
			"Handoff merge cannot be verified: a verification command's entrypoint is a symbolic link in its tree (",
		},
		{
			"malformed tree", fmt.Errorf("clean re-entry verification: %w", verify.ErrMalformedTree),
			"Handoff merge cannot be verified: its tree holds paths that cannot be materialized safely (",
		},
		{
			"workspace mismatch", fmt.Errorf("clean re-entry verification: %w", verify.ErrWorkspaceMismatch),
			"Handoff merge cannot be verified: its tree did not materialize faithfully on this host (",
		},
		{
			"history unavailable", fmt.Errorf("clean re-entry verification: %w", verify.ErrHistoryUnavailable),
			"Handoff merge cannot be verified: the head shares more than one merge base with the commit it is verified against, so a verification command cannot be given exactly the head's commits (",
		},
		{
			"unservable tip", fmt.Errorf("verify: %w", image.AdmissibleAt(domain.ProjectImageBaseInputs{CommitSHA: tip}, "")),
			"Project image cannot serve target tip " + tip + " (",
		},
	} {
		account, stopped := handoffStopAccount(task, tip, merge, image.ImageRef, stop.err)
		first, _, _ := strings.Cut(account, "\n")
		if !stopped || !strings.HasPrefix(first, stop.firstLine) ||
			!strings.Contains(account, task.HeadSHA) || !strings.Contains(account, tip) ||
			!strings.Contains(account, merge) || len(account) > 4*reentryQuotedTextLimit+2048 {
			t.Errorf("%s: stop = %t, account (%d bytes) = %q", stop.name, stopped, len(account), account)
		}
	}
	if account, _ := handoffStopAccount(task, tip, merge, image.ImageRef,
		fmt.Errorf("verify: %w", &reentryRebuildRefusal{refusal: refusal})); !strings.Contains(account, string(image.ImageRef)) {
		t.Errorf("rebuild refusal account does not name the admitted image: %q", account)
	}
	pending := productionPublicationRetryableError(fmt.Errorf("no recorded project image serves %s: %w",
		tip, &ImageUpkeepPendingError{}))
	for _, cause := range []error{nil, pending, verify.ErrGitPlumbing, failedMergeBaseForTest(), context.Canceled} {
		if account, stopped := handoffStopAccount(task, tip, merge, image.ImageRef, cause); stopped || account != "" {
			t.Errorf("%v stopped the handoff with %q; want a hold or a lane error", cause, account)
		}
	}
}

func checkFailureReentryClaimsRecord(names ...string) domain.RequiredCheckFailure {
	jobs := make([]domain.CheckFailureJob, 0, len(names))
	for _, name := range names {
		jobs = append(jobs, domain.CheckFailureJob{Name: name})
	}
	return domain.RequiredCheckFailure{HeadSHA: "head", Jobs: jobs}
}

func TestNamesCardJobsAcceptsOnlyTheCardsLeadingJobsInOrder(t *testing.T) {
	t.Parallel()
	card := []string{"build", "test", "lint"}
	for _, accepted := range [][]string{{"build"}, {"build", "test"}, {"build", "test", "lint"}} {
		if !namesCardJobs(checkFailureReentryClaimsRecord(accepted...), card) {
			t.Errorf("namesCardJobs(%v) = false, want the card's leading jobs accepted", accepted)
		}
	}
	for _, refused := range [][]string{nil, {"test"}, {"test", "build"}, {"build", "test", "lint", "extra"}} {
		if namesCardJobs(checkFailureReentryClaimsRecord(refused...), card) {
			t.Errorf("namesCardJobs(%v) = true, want it refused", refused)
		}
	}
}

func TestReentryCheckpointLoaderRefusesAnotherEvaluatedCommit(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	successor := reentrySuccessorForTest(
		productionReadyItemID("run-reentry"), domain.ReadinessInvalidationBaseAdvanced)
	task := newReentryTask("project-reentry", successor)
	binding := productionBinding{image: domain.ProjectImage{ID: "sha256:image", RecipeDigest: "sha256:recipe"}}
	binding.admission.Base.BaseSHA = successor.Reentry.BaseSHA
	binding.evaluatedSHA = strings.Repeat("9", 40)
	raw, err := json.MarshalIndent(verify.Report{
		HeadSHA: task.HeadSHA, BaseSHA: successor.Reentry.BaseSHA, EvaluatedSHA: binding.evaluatedSHA,
		RecipeDigest: binding.image.RecipeDigest, Outcome: verify.OutcomePassed,
	}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	raw = append(raw, '\n')
	artifacts := []domain.Artifact{{
		Type: domain.ArtifactKindVerificationReport, Digest: domain.Digest(contentaddr.Sum(raw)),
		Provenance: domain.Provenance{ProducerInvocationID: task.verificationInvocationID()},
	}}
	evidence, err := domain.ComputeEvidenceSnapshotDigest(artifacts)
	if err != nil {
		t.Fatal(err)
	}
	recorded := productionReentryCheckpoint{
		Version: productionReentryCheckpointVersion, TaskKey: task.intentKey(),
		BaseSHA: successor.Reentry.BaseSHA, HeadSHA: task.HeadSHA, EvaluatedSHA: strings.Repeat("8", 40),
		ProjectImage: "sha256:image", TreeSHA: strings.Repeat("7", 40),
		Outcome: domain.VerificationPassed, RecipeDigest: "sha256:recipe",
		EvidenceSnapshotDigest: evidence, Artifacts: artifacts,
	}
	payload, err := json.Marshal(recorded)
	if err != nil {
		t.Fatal(err)
	}
	st := storetest.Open(t, filepath.Join(t.TempDir(), "store.db"), store.Options{})
	if err := st.WriteInternal(ctx, func(tx *store.InternalTx) error {
		_, _, err := tx.RecordInbox(ctx, task.reentryCheckpointKey(), productionReentryCheckpointKind, payload)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	w := &productionPublicationWorkflow{store: st, artifacts: &findingAdjudicationArtifactStore{
		bodies: map[domain.Digest][]byte{artifacts[0].Digest: raw},
	}}
	if _, found, err := w.loadReentryCheckpoint(ctx, task.reentryCheckpointKey(), task, binding); found ||
		!errors.Is(err, domain.ErrParentKeyMismatch) {
		t.Fatalf("checkpoint of another evaluated commit = (%t, %v), want a refused contradiction", found, err)
	}
}

func TestOriginalCheckpointLoaderRefusesAReentryKindBeforeDecoding(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	successor := reentrySuccessorForTest(
		productionReadyItemID("run-reentry"), domain.ReadinessInvalidationBaseAdvanced)
	task := newReentryTask("project-reentry", successor)
	st := storetest.Open(t, filepath.Join(t.TempDir(), "store.db"), store.Options{})
	if err := st.WriteInternal(ctx, func(tx *store.InternalTx) error {
		_, _, err := tx.RecordInbox(ctx, task.verificationCheckpointKey(), productionReentryCheckpointKind, []byte(`{}`))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	w := &productionPublicationWorkflow{store: st}
	_, found, err := w.loadCheckpoint(ctx, task, productionBinding{})
	if found || !errors.Is(err, domain.ErrParentKeyMismatch) || err.Error() != domain.ErrParentKeyMismatch.Error() {
		t.Fatalf("original loader on a re-entry row = (%t, %v), want the kind refused before decoding", found, err)
	}
}

func TestProveReentryRebaseReviewsTheHeadWhenTheTransportHasNoProofSeam(t *testing.T) {
	t.Parallel()
	w := &productionPublicationWorkflow{transport: fetchBaseTransport{}}
	task := productionPublicationTask{RunID: "run-1", Successor: &domain.PublicationSuccessor{
		Reentry: &domain.PublicationSuccessorReentry{Reason: domain.ReadinessInvalidationHeadChanged},
	}}
	done, err := w.proveReentryRebase(t.Context(), task, stubPublicationCheckout{}, domain.ReadyItemPRBinding{})
	if done || err != nil {
		t.Fatalf("proveReentryRebase() = %t, %v; want the head reviewed as before", done, err)
	}
}

func TestUnprovableLeavesOnlyTransportAndMissingHeadFailuresUnproven(t *testing.T) {
	t.Parallel()
	for _, sentinel := range []error{
		publish.ErrGitTransport, publish.ErrReviewedHeadUnavailable,
		publish.ErrRemoteMissingHead, publish.ErrRemoteMissingBase,
	} {
		if !unprovable(fmt.Errorf("fetch: %w", sentinel)) {
			t.Errorf("unprovable(%v) = false, want the head left unproven", sentinel)
		}
	}
	if unprovable(errors.New("prove rebase: disk full")) {
		t.Error("an unrelated failure read as unprovable instead of failing the pass")
	}
}

func TestVerificationCheckpointKeyUsesTheReentryKeyOnlyForAnInPlaceCycle(t *testing.T) {
	t.Parallel()
	inPlace := productionPublicationTaskClaimsReentry("ready-1", "")
	if got := inPlace.verificationCheckpointKey(); got != inPlace.reentryCheckpointKey() {
		t.Fatalf("in-place verificationCheckpointKey() = %q, want the re-entry key", got)
	}
	beforePublication := productionPublicationTaskClaimsReentry("ready-1", "invocation-1")
	if got := beforePublication.verificationCheckpointKey(); got == beforePublication.reentryCheckpointKey() {
		t.Fatalf("before-publication verificationCheckpointKey() = %q, want its ordinary candidate key", got)
	}
}

func productionPublicationTaskClaimsReentry(predecessor domain.ItemID, producer domain.InvocationID) productionPublicationTask {
	return productionPublicationTask{
		RunID: "run-1", HeadSHA: "head", ProducingInvocationID: producer,
		Successor: &domain.PublicationSuccessor{
			PredecessorItemID: predecessor,
			Reentry: &domain.PublicationSuccessorReentry{
				Reason: domain.ReadinessInvalidationBaseAdvanced, BaseSHA: "base", HeadSHA: "head",
			},
		},
	}
}

func TestReentryCheckpointKeySeparatesBaseAdvanceCyclesOnTheSameHead(t *testing.T) {
	t.Parallel()
	first := productionPublicationTaskClaimsReentry("ready-1", "")
	second := productionPublicationTaskClaimsReentry("ready-2", "")
	if first.reentryCheckpointKey() == second.reentryCheckpointKey() {
		t.Fatalf("two re-entries of head %s share checkpoint key %q", first.HeadSHA, first.reentryCheckpointKey())
	}
}

func TestReentryStopOffersNoTrustReevaluation(t *testing.T) {
	t.Parallel()
	if slices.Contains(reentryStopActions, domain.ActionRerunTrustEvaluation) {
		t.Fatalf("re-entry stop actions = %v, want no trust re-evaluation", reentryStopActions)
	}
}
