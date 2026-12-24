package engine_test

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/specify"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

type initiatorHolder struct {
	mu        sync.Mutex
	byProject map[domain.ProjectID]engine.ManualInitiator
}

func TestSubmitTaskBindsRecipeIndependentOfName(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"", "Operator task name"} {
		t.Run(name, func(t *testing.T) {
			service, s, holder := newSubmitTaskHarness(t)
			const source = "https://github.com/example/project/issues/82"
			command := submitCmd("cmd-recipe", "project-1", source, name)
			first, err := service.Submit(t.Context(), command)
			if err != nil {
				t.Fatal(err)
			}
			var original []byte
			if err := s.Read(t.Context(), func(tx *store.ReadTx) error {
				entry, err := tx.GetOutbox(t.Context(), string(domain.SpecificationInvocationID(first.Submission.SpecificationRunID, 1)))
				if err != nil {
					return err
				}
				original = entry.Payload
				var request struct {
					Publication engine.ProductionPublication `json:"publication"`
				}
				if err := json.Unmarshal(entry.Payload, &request); err != nil {
					return err
				}
				p := request.Publication
				if p.Recipe != "freeside.client-publication/v3" || p.SourceIssue != source || p.Title != "" || p.Body != "" {
					t.Fatal("client source/name replaced the immutable recipe")
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			changed := submissionInitiator("app/**")
			changed.CommitAuthor.AppSlug = "different-app"
			holder.set("project-1", changed)
			second, err := service.Submit(t.Context(), command)
			if err != nil || second.Submission.SpecificationRunID != first.Submission.SpecificationRunID {
				t.Fatalf("replay: %v", err)
			}
			if err := s.Read(t.Context(), func(tx *store.ReadTx) error {
				entry, err := tx.GetOutbox(t.Context(), string(domain.SpecificationInvocationID(second.Submission.SpecificationRunID, 1)))
				if err == nil && string(entry.Payload) != string(original) {
					t.Fatal("configuration changed recorded publication inputs")
				}
				return err
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestSubmitTaskPublicationSourceRequiresBareURL(t *testing.T) {
	t.Parallel()
	const issue = "https://github.com/example/project/issues/82"
	for _, tc := range []struct{ name, source, want string }{
		{"bare URL", issue, issue},
		{"prose wrapped URL", "Please handle " + issue + ".", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			service, s, _ := newSubmitTaskHarness(t)
			result, err := service.Submit(t.Context(), submitCmd("cmd-source", "project-1", tc.source, ""))
			if err != nil {
				t.Fatal(err)
			}
			if err := s.Read(t.Context(), func(tx *store.ReadTx) error {
				key, present, err := tx.FirstSpecificationMarkerKey(t.Context(), result.Submission.SpecificationRunID)
				if err != nil || !present {
					t.Fatalf("specification marker: present=%t err=%v", present, err)
				}
				entry, err := tx.GetOutbox(t.Context(), key)
				if err != nil {
					return err
				}
				var request struct {
					Publication engine.ProductionPublication `json:"publication"`
				}
				if err := json.Unmarshal(entry.Payload, &request); err != nil {
					return err
				}
				if request.Publication.SourceIssue != tc.want {
					t.Fatalf("saved source = %q, want %q", request.Publication.SourceIssue, tc.want)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestSubmitTaskReplaysRecordedV1Command(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s := storetest.Open(t, t.TempDir()+"/engine.db", store.Options{})
	t.Cleanup(func() { _ = s.Close() })
	blobs, err := signet.NewBlobStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	holder := &initiatorHolder{byProject: map[domain.ProjectID]engine.ManualInitiator{
		"project-1": submissionInitiator("daemon/**"),
	}}
	if err := s.Write(ctx, func(tx *store.WriteTx) error {
		return tx.PutDevice(ctx, domain.Device{
			ID: "device-1", DisplayName: "Mac", Status: domain.DeviceActive,
			PairedAt: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
			Scope:    domain.DeviceScopeOperator,
		})
	}); err != nil {
		t.Fatal(err)
	}
	current := engine.NewTaskSubmitter(blobs, holder.lookup, nil)
	before := signet.NewService(s, signet.WithBlobStore(blobs),
		signet.WithTaskSubmitter(engine.V1TaskSubmitter{TaskSubmitter: current}))
	after := signet.NewService(s, signet.WithBlobStore(blobs), signet.WithTaskSubmitter(current))

	const source = "https://github.com/example/project/issues/82"
	recipeOf := func(runID domain.RunID) (string, []byte) {
		t.Helper()
		var payload []byte
		if err := s.Read(ctx, func(tx *store.ReadTx) error {
			entry, err := tx.GetOutbox(ctx, string(domain.SpecificationInvocationID(runID, 1)))
			payload = entry.Payload
			return err
		}); err != nil {
			t.Fatal(err)
		}
		var request struct {
			Publication engine.ProductionPublication `json:"publication"`
		}
		if err := json.Unmarshal(payload, &request); err != nil {
			t.Fatal(err)
		}
		return request.Publication.Recipe, payload
	}

	recorded, err := before.Submit(ctx, submitCmd("cmd-v1", "project-1", source, ""))
	if err != nil {
		t.Fatal(err)
	}
	recipe, original := recipeOf(recorded.Submission.SpecificationRunID)
	if recipe != "freeside.client-publication/v1" {
		t.Fatalf("recorded recipe = %q, want v1", recipe)
	}
	replayed, err := after.Submit(ctx, submitCmd("cmd-v1", "project-1", source, ""))
	if err != nil || replayed.Submission.SpecificationRunID != recorded.Submission.SpecificationRunID {
		t.Fatalf("replay = %+v, %v; want the recorded run", replayed.Submission, err)
	}
	if recipe, payload := recipeOf(replayed.Submission.SpecificationRunID); recipe != "freeside.client-publication/v1" ||
		string(payload) != string(original) {
		t.Fatalf("replayed recipe = %q (payload changed: %t), want the unchanged v1 record",
			recipe, string(payload) != string(original))
	}

	fresh, err := after.Submit(ctx, submitCmd("cmd-v3", "project-1", source, ""))
	if err != nil {
		t.Fatal(err)
	}
	if recipe, _ := recipeOf(fresh.Submission.SpecificationRunID); recipe != "freeside.client-publication/v3" {
		t.Fatalf("new command recipe = %q, want v3", recipe)
	}
}

func (h *initiatorHolder) lookup(p domain.ProjectID) (engine.ManualInitiator, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	v, ok := h.byProject[p]
	return v, ok
}

func (h *initiatorHolder) set(p domain.ProjectID, init engine.ManualInitiator) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.byProject[p] = init
}

func submissionInitiator(pathsValue string) engine.ManualInitiator {
	prov := domain.KeyProvenance{Source: domain.ProvenancePreset, Digest: domain.Digest(contentaddr.Sum([]byte("submit-task-test-policy")))}
	return engine.ManualInitiator{
		PolicyKeys: []domain.PolicyKey{
			{Key: specify.PolicySpecApproval, Value: "true", Provenance: prov},
			{Key: specify.PolicyMaxIterations, Value: "4", Provenance: prov},
			{Key: specify.PolicyStageActiveTime, Value: "1m", Provenance: prov},
			{Key: specify.PolicyResearchAllowlist, Value: "https://docs.example", Provenance: prov},
			{Key: specify.PolicyResearchMaxBytes, Value: "1024", Provenance: prov},
			{Key: "paths", Value: pathsValue, Provenance: prov},
		},
		CommitAuthor: engine.ProductionCommitAuthor{AppSlug: "freeside-test", BotUserID: 12345},
	}
}

func newSubmitTaskHarness(t *testing.T) (*signet.Service, *store.Store, *initiatorHolder) {
	t.Helper()
	return newGatedSubmitTaskHarness(t, nil)
}

func newGatedSubmitTaskHarness(
	t *testing.T, gate engine.ProjectReadinessGate,
) (*signet.Service, *store.Store, *initiatorHolder) {
	t.Helper()
	ctx := context.Background()
	s := storetest.Open(t, t.TempDir()+"/engine.db", store.Options{})
	t.Cleanup(func() { _ = s.Close() })
	blobs, err := signet.NewBlobStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewBlobStore: %v", err)
	}
	holder := &initiatorHolder{byProject: map[domain.ProjectID]engine.ManualInitiator{
		"project-1": submissionInitiator("daemon/**"),
		"project-2": submissionInitiator("daemon/**"),
	}}
	submitter := engine.NewTaskSubmitter(blobs, holder.lookup, gate)
	if err := s.Write(ctx, func(tx *store.WriteTx) error {
		return tx.PutDevice(ctx, domain.Device{
			ID: "device-1", DisplayName: "Mac", Status: domain.DeviceActive,
			PairedAt: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
			Scope:    domain.DeviceScopeOperator,
		})
	}); err != nil {
		t.Fatalf("seed device: %v", err)
	}
	service := signet.NewService(s, signet.WithBlobStore(blobs), signet.WithTaskSubmitter(submitter))
	return service, s, holder
}

func submitCmd(commandID, project, source, name string) signet.ClientCommand {
	return signet.ClientCommand{
		CommandID: commandID, DeviceID: "device-1", Kind: domain.CommandKindSubmitTask,
		SubmitTask: signet.SubmitTaskPayload{ProjectID: domain.ProjectID(project), Source: source, Name: name},
	}
}

func taskRunCount(t *testing.T, s *store.Store, id domain.TaskID) int {
	t.Helper()
	var n int
	if err := s.Read(context.Background(), func(tx *store.ReadTx) error {
		ids, err := tx.TaskRunIDs(context.Background(), id)
		n = len(ids)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestSubmitTaskCreatesTaskRunAndRecord(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	service, s, _ := newSubmitTaskHarness(t)
	const source = "# Add a health endpoint\n\nExpose GET /health.\n"
	res, err := service.Submit(ctx, submitCmd("cmd-1", "project-1", source, ""))
	if err != nil {
		t.Fatalf("submit: %v", err)
	}
	if res.Submission == nil {
		t.Fatalf("no submission in result: %+v", res)
	}
	sub := *res.Submission
	wantDigest := domain.Digest(contentaddr.Sum([]byte(source)))
	if sub.SourceDigest != wantDigest || sub.TaskID == "" || sub.SpecificationRunID == "" {
		t.Fatalf("submission = %+v", sub)
	}
	if err := s.Read(ctx, func(tx *store.ReadTx) error {
		task, err := tx.GetTask(ctx, sub.TaskID)
		if err != nil {
			return err
		}
		if task.Name != (domain.DisplayName{Text: "Add a health endpoint", Source: domain.DisplayNameSourceOperator}) {
			t.Fatalf("task name = %+v", task.Name)
		}
		if len(task.CampaignIDs) != 1 {
			t.Fatalf("task campaigns = %v, want one", task.CampaignIDs)
		}
		run, err := tx.GetRun(ctx, sub.SpecificationRunID)
		if err != nil {
			return err
		}
		if run.TaskID != sub.TaskID {
			t.Fatalf("run task = %s, want %s", run.TaskID, sub.TaskID)
		}
		byKey, err := tx.GetTaskByIntakeKey(ctx, "project-1", "submission:client:cmd-1")
		if err != nil {
			return err
		}
		if byKey.ID != sub.TaskID {
			t.Fatalf("intake key task = %s, want %s", byKey.ID, sub.TaskID)
		}
		attempt, err := tx.GetProductionAttempt(ctx, task.CampaignIDs[0], 1)
		if err != nil {
			return err
		}
		if attempt.SpecificationRunID != sub.SpecificationRunID || attempt.ImplementationRunID == "" {
			t.Fatalf("attempt = %+v", attempt)
		}
		if _, err := tx.GetArtifact(ctx, domain.ArtifactID("artifact-specification-"+contentaddr.Hex(string(wantDigest)))); err != nil {
			return err
		}
		if _, err := tx.GetArtifact(ctx, domain.ArtifactID("artifact-policy-"+contentaddr.Hex(string(run.PolicyDigest)))); err != nil {
			return err
		}
		recorded, err := tx.GetTaskSubmission(ctx, "cmd-1")
		if err != nil {
			return err
		}
		if !reflect.DeepEqual(recorded, sub) {
			t.Fatalf("recorded submission = %+v, want %+v", recorded, sub)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if got := taskRunCount(t, s, sub.TaskID); got != 1 {
		t.Fatalf("task runs = %d, want 1", got)
	}
}

func TestSubmitTaskReplayAndDistinctNewTasks(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	service, s, _ := newSubmitTaskHarness(t)
	const source = "Add retries to the uploader."
	first, err := service.Submit(ctx, submitCmd("cmd-1", "project-1", source, ""))
	if err != nil {
		t.Fatalf("first: %v", err)
	}
	replay, err := service.Submit(ctx, submitCmd("cmd-1", "project-1", source, ""))
	if err != nil {
		t.Fatalf("replay: %v", err)
	}
	if !reflect.DeepEqual(*replay.Submission, *first.Submission) || replay.Revision != first.Revision {
		t.Fatalf("replay = %+v, want %+v", replay, first)
	}
	second, err := service.Submit(ctx, submitCmd("cmd-2", "project-1", source, ""))
	if err != nil {
		t.Fatalf("second: %v", err)
	}
	if second.Submission.TaskID == first.Submission.TaskID ||
		second.Submission.SpecificationRunID == first.Submission.SpecificationRunID {
		t.Fatalf("second submission reused identity: %+v vs %+v", *second.Submission, *first.Submission)
	}
	if got := taskRunCount(t, s, first.Submission.TaskID); got != 1 {
		t.Fatalf("task runs after two submissions = %d, want 1", got)
	}
	other, err := service.Submit(ctx, submitCmd("cmd-3", "project-2", source, ""))
	if err != nil {
		t.Fatalf("other project: %v", err)
	}
	if other.Submission.TaskID == first.Submission.TaskID {
		t.Fatalf("other project reused task %s", other.Submission.TaskID)
	}
}

func TestSubmitTaskConcurrentProducesDistinctTasks(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	service, s, _ := newSubmitTaskHarness(t)
	const source = "Two callers submit this at once."
	var wg sync.WaitGroup
	results := make([]signet.CommandResult, 2)
	errs := make([]error, 2)
	for i, id := range []string{"cmd-a", "cmd-b"} {
		wg.Add(1)
		go func(i int, id string) {
			defer wg.Done()
			results[i], errs[i] = service.Submit(ctx, submitCmd(id, "project-1", source, ""))
		}(i, id)
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("submission %d: %v", i, err)
		}
	}
	if results[0].Submission.TaskID == results[1].Submission.TaskID {
		t.Fatalf("concurrent submissions reused a task: %s vs %s",
			results[0].Submission.TaskID, results[1].Submission.TaskID)
	}
	if got := taskRunCount(t, s, results[0].Submission.TaskID); got != 1 {
		t.Fatalf("task runs = %d, want 1", got)
	}
}

func TestSubmitTaskOperatorNamesBelongToSeparateTasks(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	service, _, _ := newSubmitTaskHarness(t)
	const source = "# Heading fallback\n\nBody."
	first, err := service.Submit(ctx, submitCmd("cmd-1", "project-1", source, "Operator chose this"))
	if err != nil {
		t.Fatalf("first: %v", err)
	}
	if first.Submission.Name != (domain.DisplayName{Text: "Operator chose this", Source: domain.DisplayNameSourceOperator}) {
		t.Fatalf("name = %+v, want the operator name", first.Submission.Name)
	}
	second, err := service.Submit(ctx, submitCmd("cmd-2", "project-1", source, "A different name"))
	if err != nil {
		t.Fatalf("second: %v", err)
	}
	if second.Submission.Name.Text != "A different name" || second.Submission.TaskID == first.Submission.TaskID {
		t.Fatalf("new submission did not own its name: %+v", second.Submission)
	}
}

func TestSubmitTaskConfigChangeMovesNoExistingIdentity(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	service, _, holder := newSubmitTaskHarness(t)
	const source = "Fetch reuses recorded identity."
	first, err := service.Submit(ctx, submitCmd("cmd-1", "project-1", source, ""))
	if err != nil {
		t.Fatalf("first: %v", err)
	}
	holder.set("project-1", submissionInitiator("app/**"))
	second, err := service.Submit(ctx, submitCmd("cmd-1", "project-1", source, ""))
	if err != nil {
		t.Fatalf("second after config change: %v", err)
	}
	if second.Submission.TaskID != first.Submission.TaskID ||
		second.Submission.SpecificationRunID != first.Submission.SpecificationRunID {
		t.Fatalf("config change moved identity: %+v vs %+v", *second.Submission, *first.Submission)
	}
}

func TestSubmitTaskRejectsInvalidOperatorName(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	badNames := []struct{ label, name string }{
		{"blank", "   "},
		{"multiline", "line one\nline two"},
		{"too long", strings.Repeat("é", 61)},
		{"credential", "ghp_" + strings.Repeat("A", 36)},
	}
	t.Run("rejected before any write", func(t *testing.T) {
		for _, bad := range badNames {
			t.Run(bad.label, func(t *testing.T) {
				service, s, _ := newSubmitTaskHarness(t)
				const source = "Work whose operator name is invalid."
				if _, err := service.Submit(ctx, submitCmd("cmd-1", "project-1", source, bad.name)); !errors.Is(err, signet.ErrInvalidSubmitTaskPayload) {
					t.Fatalf("error = %v, want signet.ErrInvalidSubmitTaskPayload", err)
				}
				digest := domain.Digest(contentaddr.Sum([]byte(source)))
				if err := s.Read(ctx, func(tx *store.ReadTx) error {
					if _, err := tx.GetTaskSubmission(ctx, "cmd-1"); !errors.Is(err, store.ErrNotFound) {
						t.Fatalf("submission record error = %v, want ErrNotFound", err)
					}
					if _, err := tx.GetArtifact(ctx, domain.ArtifactID("artifact-specification-"+contentaddr.Hex(string(digest)))); !errors.Is(err, store.ErrNotFound) {
						t.Fatalf("source artifact error = %v, want ErrNotFound", err)
					}
					if _, err := tx.GetTaskByIntakeKey(ctx, "project-1", "source:"+string(digest)); !errors.Is(err, store.ErrNotFound) {
						t.Fatalf("task intake key error = %v, want ErrNotFound", err)
					}
					return nil
				}); err != nil {
					t.Fatal(err)
				}
			})
		}
	})
	t.Run("rejected even when the source already fetched a task", func(t *testing.T) {
		service, _, _ := newSubmitTaskHarness(t)
		const source = "# Existing task\n\nBody."
		if _, err := service.Submit(ctx, submitCmd("cmd-1", "project-1", source, "")); err != nil {
			t.Fatalf("seed submit: %v", err)
		}
		if _, err := service.Submit(ctx, submitCmd("cmd-2", "project-1", source, strings.Repeat("é", 61))); !errors.Is(err, signet.ErrInvalidSubmitTaskPayload) {
			t.Fatalf("error = %v, want signet.ErrInvalidSubmitTaskPayload", err)
		}
	})
	t.Run("padded name is stored trimmed", func(t *testing.T) {
		service, s, _ := newSubmitTaskHarness(t)
		const source = "Padded operator name body."
		res, err := service.Submit(ctx, submitCmd("cmd-1", "project-1", source, "  Padded name  "))
		if err != nil {
			t.Fatalf("submit: %v", err)
		}
		want := domain.DisplayName{Text: "Padded name", Source: domain.DisplayNameSourceOperator}
		if res.Submission.Name != want {
			t.Fatalf("result name = %+v, want %+v", res.Submission.Name, want)
		}
		if err := s.Read(ctx, func(tx *store.ReadTx) error {
			task, err := tx.GetTask(ctx, res.Submission.TaskID)
			if err != nil {
				return err
			}
			if task.Name != want {
				t.Fatalf("stored task name = %+v, want %+v", task.Name, want)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	})
}

func TestSubmitTaskRefusalNeverEchoesTheOperatorName(t *testing.T) {
	t.Parallel()
	service, _, _ := newSubmitTaskHarness(t)
	secret := "ghp_" + strings.Repeat("A", 36)
	_, err := service.Submit(context.Background(), submitCmd("cmd-1", "project-1", "Work.", secret))
	if !errors.Is(err, signet.ErrInvalidSubmitTaskPayload) || strings.Contains(err.Error(), secret) {
		t.Fatalf("error = %v, want ErrInvalidSubmitTaskPayload without the name", err)
	}
}

func TestSubmitTaskUnconfiguredProjectRefusedBeforeWrite(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	service, s, _ := newSubmitTaskHarness(t)
	const source = "Work for an unconfigured project."
	if _, err := service.Submit(ctx, submitCmd("cmd-1", "project-unknown", source, "")); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("unconfigured project error = %v, want store.ErrNotFound", err)
	}
	digest := domain.Digest(contentaddr.Sum([]byte(source)))
	if err := s.Read(ctx, func(tx *store.ReadTx) error {
		if _, err := tx.GetTaskSubmission(ctx, "cmd-1"); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("submission record error = %v, want ErrNotFound", err)
		}
		if _, err := tx.GetArtifact(ctx, domain.ArtifactID("artifact-specification-"+contentaddr.Hex(string(digest)))); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("source artifact error = %v, want ErrNotFound", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestSubmitTaskRefusesAPolicyWithNoPathBoundaryBeforeWrite(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	service, s, holder := newSubmitTaskHarness(t)
	holder.set("project-1", submissionInitiator("**"))
	if _, err := service.Submit(ctx, submitCmd("cmd-1", "project-1", "Work anywhere.", "")); !errors.Is(err, domain.ErrPathBoundaryMismatch) {
		t.Fatalf("unbounded paths = %v, want ErrPathBoundaryMismatch", err)
	}
	if err := s.Read(ctx, func(tx *store.ReadTx) error {
		if _, err := tx.GetTaskSubmission(ctx, "cmd-1"); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("refused submission recorded: %v", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestSubmitTaskConcurrentReplayKeepsOriginalResult(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	service, s, _ := newSubmitTaskHarness(t)
	const deliveries = 8
	results := make([]signet.CommandResult, deliveries)
	errs := make([]error, deliveries)
	var wg sync.WaitGroup
	for i := range deliveries {
		wg.Go(func() {
			results[i], errs[i] = service.Submit(ctx, submitCmd("same-command", "project-1", "Same work", "Same name"))
		})
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(*results[i].Submission, *results[0].Submission) || results[i].Revision != results[0].Revision {
			t.Fatalf("delivery %d changed committed result", i)
		}
	}
	if taskRunCount(t, s, results[0].Submission.TaskID) != 1 {
		t.Fatal("replay created another run")
	}
}

func TestSubmitTaskRollbackAllowsFirstCommitWithSameIdentity(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	service, s, holder := newSubmitTaskHarness(t)
	command := submitCmd("retry-after-refusal", "later-project", "Same work", "Same name")
	if _, err := service.Submit(ctx, command); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("first = %v", err)
	}
	holder.set("later-project", submissionInitiator("daemon/**"))
	result, err := service.Submit(ctx, command)
	if err != nil {
		t.Fatal(err)
	}
	if taskRunCount(t, s, result.Submission.TaskID) != 1 {
		t.Fatal("manual retry did not commit one run")
	}
}

func TestSubmissionRunIDSeparatesEveryBinding(t *testing.T) {
	t.Parallel()
	digest := func(c string) domain.Digest { return domain.Digest("sha256:" + strings.Repeat(c, 64)) }
	base := engine.SubmissionRunID("project-1", digest("a"), digest("b"), digest("c"), "")
	if again := engine.SubmissionRunID("project-1", digest("a"), digest("b"), digest("c"), ""); again != base {
		t.Fatalf("an exact resubmission derived %s, want %s", again, base)
	}
	for name, id := range map[string]domain.RunID{
		"project":     engine.SubmissionRunID("project-2", digest("a"), digest("b"), digest("c"), ""),
		"source":      engine.SubmissionRunID("project-1", digest("d"), digest("b"), digest("c"), ""),
		"policy":      engine.SubmissionRunID("project-1", digest("a"), digest("d"), digest("c"), ""),
		"publication": engine.SubmissionRunID("project-1", digest("a"), digest("b"), digest("d"), ""),
		"work unit":   engine.SubmissionRunID("project-1", digest("a"), digest("b"), digest("c"), digest("d")),
	} {
		if id == base {
			t.Errorf("another %s derived the same run id %s", name, id)
		}
	}
}

func TestRegisterSubmissionArtifactKeepsTheFirstRowAndRefusesADivergentDigest(t *testing.T) {
	t.Parallel()
	s := storetest.Open(t, t.TempDir()+"/engine.db", store.Options{})
	digest := domain.Digest("sha256:" + strings.Repeat("ab", 32))
	first, err := engine.SubmissionArtifact(domain.ArtifactKindSpecification, digest, domain.EvidenceMediaTextMarkdown, 1)
	if err != nil {
		t.Fatal(err)
	}
	replay := first
	replay.Metadata.CreatedAt = first.Metadata.CreatedAt.Add(time.Hour)
	divergent := first
	divergent.Digest = domain.Digest("sha256:" + strings.Repeat("cd", 32))
	register := func(a domain.Artifact) error {
		return s.Write(t.Context(), func(tx *store.WriteTx) error {
			return engine.RegisterSubmissionArtifact(t.Context(), tx, a)
		})
	}
	if err := register(first); err != nil {
		t.Fatal(err)
	}
	if err := register(replay); err != nil {
		t.Fatalf("a replayed registration of the same bytes = %v, want nil", err)
	}
	if err := register(divergent); !errors.Is(err, store.ErrImmutableConflict) {
		t.Fatalf("a divergent digest under the same id = %v, want ErrImmutableConflict", err)
	}
	if err := s.Read(t.Context(), func(tx *store.ReadTx) error {
		got, err := tx.GetArtifact(t.Context(), first.ID)
		if err == nil && !got.Metadata.CreatedAt.Equal(first.Metadata.CreatedAt) {
			t.Errorf("stored created_at = %v, want the first registration's %v", got.Metadata.CreatedAt, first.Metadata.CreatedAt)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func flaggedSubmitCmd(commandID, project, source string) signet.ClientCommand {
	command := submitCmd(commandID, project, source, "")
	command.SubmitTask.RefuseUnfinishedDuplicate = true
	return command
}

func taskCount(t *testing.T, s *store.Store) int {
	t.Helper()
	var n int
	if err := s.Read(context.Background(), func(tx *store.ReadTx) error {
		tasks, err := tx.ListTasks(context.Background())
		n = len(tasks)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestSubmitTaskRefusesUnfinishedDuplicateOnlyWhenAsked(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	service, s, _ := newSubmitTaskHarness(t)
	const source = "Refuse me while the first one runs."
	first, err := service.Submit(ctx, flaggedSubmitCmd("cmd-1", "project-1", source))
	if err != nil {
		t.Fatalf("first: %v", err)
	}
	replay, err := service.Submit(ctx, flaggedSubmitCmd("cmd-1", "project-1", source))
	if err != nil {
		t.Fatalf("replay of an accepted flagged command: %v", err)
	}
	if !reflect.DeepEqual(*replay.Submission, *first.Submission) || replay.Revision != first.Revision {
		t.Fatalf("replay = %+v, want %+v", replay, first)
	}

	_, err = service.Submit(ctx, flaggedSubmitCmd("cmd-2", "project-1", source))
	var duplicate *signet.UnfinishedDuplicateError
	if !errors.As(err, &duplicate) || duplicate.TaskID != first.Submission.TaskID {
		t.Fatalf("duplicate error = %v, want UnfinishedDuplicateError naming %s", err, first.Submission.TaskID)
	}
	if strings.Contains(err.Error(), source) {
		t.Fatalf("refusal echoes the source: %v", err)
	}
	if got := taskCount(t, s); got != 1 {
		t.Fatalf("tasks after refusal = %d, want 1", got)
	}
	if err := s.Read(ctx, func(tx *store.ReadTx) error {
		if _, err := tx.GetTaskSubmission(ctx, "cmd-2"); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("refused submission record error = %v, want ErrNotFound", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	if _, err := service.Submit(ctx, flaggedSubmitCmd("cmd-3", "project-2", source)); err != nil {
		t.Fatalf("same source in another project: %v", err)
	}
	if _, err := service.Submit(ctx, flaggedSubmitCmd("cmd-4", "project-1", source+"\n")); err != nil {
		t.Fatalf("different source in the same project: %v", err)
	}

	if err := s.Write(ctx, func(tx *store.WriteTx) error {
		_, err := tx.AbandonTask(ctx, first.Submission.TaskID, time.Now())
		return err
	}); err != nil {
		t.Fatalf("abandon: %v", err)
	}
	after, err := service.Submit(ctx, flaggedSubmitCmd("cmd-2", "project-1", source))
	if err != nil {
		t.Fatalf("resubmit after the first task was abandoned: %v", err)
	}
	if after.Submission.TaskID == first.Submission.TaskID {
		t.Fatalf("resubmission reused task %s", after.Submission.TaskID)
	}
}

func TestSubmitTaskAcceptsTheSourceOfADeletedTask(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	service, s, _ := newSubmitTaskHarness(t)
	const source = "Submit me again after the first one is deleted."
	first, err := service.Submit(ctx, flaggedSubmitCmd("cmd-1", "project-1", source))
	if err != nil {
		t.Fatal(err)
	}
	state, err := s.ServerState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var cancellationID string
	if err := s.Write(ctx, func(tx *store.WriteTx) error {
		receipt, _, err := tx.DeleteTask(ctx, domain.DeleteTaskRequest{
			CommandID: "delete-first", DeviceID: "device-1", TaskID: first.Submission.TaskID, ProjectID: "project-1",
			ExpectedSyncEpoch: state.SyncEpoch, ExpectedEntityVersion: state.Revision,
		}, time.Now().UTC())
		if err != nil {
			return err
		}
		cancellationID = *receipt.CancellationRequestID
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	var duplicate *signet.UnfinishedDuplicateError
	if _, err := service.Submit(ctx, flaggedSubmitCmd("cmd-2", "project-1", source)); !errors.As(err, &duplicate) {
		t.Fatalf("resubmission while the delete waits = %v, want UnfinishedDuplicateError", err)
	}
	if err := s.Write(ctx, func(tx *store.WriteTx) error {
		cancellation, err := tx.GetTaskCancellation(ctx, cancellationID)
		if err != nil {
			return err
		}
		_, err = tx.AcknowledgeTaskCancellation(ctx, domain.TaskCancellationAcknowledgement{
			ID: "ack-delete-first", RequestID: cancellation.RequestID, TargetDigest: cancellation.TargetDigest,
			State: domain.TaskCancellationConfirmed, EvidenceDigest: domain.Digest("sha256:" + strings.Repeat("6", 64)),
			RecordedAt: time.Now().UTC(),
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	second, err := service.Submit(ctx, flaggedSubmitCmd("cmd-2", "project-1", source))
	if err != nil {
		t.Fatalf("resubmission after the delete: %v", err)
	}
	if second.Submission.TaskID == first.Submission.TaskID {
		t.Fatalf("resubmission reused the deleted task %s", first.Submission.TaskID)
	}
}

func TestSubmitTaskConcurrentFlaggedDuplicatesAcceptOne(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	service, s, _ := newSubmitTaskHarness(t)
	const source = "Two callers ask for refusal at once."
	var wg sync.WaitGroup
	results := make([]signet.CommandResult, 2)
	errs := make([]error, 2)
	for i, id := range []string{"cmd-a", "cmd-b"} {
		wg.Add(1)
		go func(i int, id string) {
			defer wg.Done()
			results[i], errs[i] = service.Submit(ctx, flaggedSubmitCmd(id, "project-1", source))
		}(i, id)
	}
	wg.Wait()
	accepted, refused := 0, 1
	if errs[0] != nil {
		accepted, refused = 1, 0
	}
	if errs[accepted] != nil {
		t.Fatalf("both refused: %v, %v", errs[0], errs[1])
	}
	var duplicate *signet.UnfinishedDuplicateError
	if !errors.As(errs[refused], &duplicate) || duplicate.TaskID != results[accepted].Submission.TaskID {
		t.Fatalf("refusal = %v, want UnfinishedDuplicateError naming %s", errs[refused], results[accepted].Submission.TaskID)
	}
	if got := taskCount(t, s); got != 1 {
		t.Fatalf("tasks = %d, want 1", got)
	}
}

func dependentSubmitCmd(commandID, source string, issues ...int) signet.ClientCommand {
	command := submitCmd(commandID, "project-1", source, "")
	command.SubmitTask.DependsOnIssues = issues
	return command
}

func TestSubmitTaskDeclaresOrRefusesPrerequisites(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	service, s, _ := newSubmitTaskHarness(t)
	const ownIssue = "https://github.com/owner/repo/issues/7"

	refuse := func(name string, command signet.ClientCommand, want error) {
		t.Helper()
		before := taskCount(t, s)
		if _, err := service.Submit(ctx, command); !errors.Is(err, want) {
			t.Fatalf("%s = %v, want %v", name, err, want)
		}
		if after := taskCount(t, s); after != before {
			t.Fatalf("%s wrote a task", name)
		}
	}
	refuse("a project with no bound repository", dependentSubmitCmd("cmd-unbound", "Work.", 12),
		domain.ErrPrerequisiteRepositoryUnbound)
	if err := s.Write(ctx, func(tx *store.WriteTx) error {
		return tx.RegisterProject(ctx, domain.Project{ID: "project-1", Repo: "owner/repo", RepositoryID: 1})
	}); err != nil {
		t.Fatal(err)
	}
	refuse("the task's own issue", dependentSubmitCmd("cmd-own", ownIssue, 7, 12), domain.ErrPrerequisiteOwnIssue)

	accepted, err := service.Submit(ctx, dependentSubmitCmd("cmd-1", ownIssue, 15, 12))
	if err != nil {
		t.Fatal(err)
	}
	var request struct {
		WorkUnit domain.WorkUnitDeclarationInput `json:"work_unit"`
	}
	if err := s.Read(ctx, func(tx *store.ReadTx) error {
		entry, err := tx.GetOutbox(ctx, string(domain.SpecificationInvocationID(accepted.Submission.SpecificationRunID, 1)))
		if err != nil {
			return err
		}
		return json.Unmarshal(entry.Payload, &request)
	}); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(request.WorkUnit.DependsOnIssues, []int{12, 15}) {
		t.Fatalf("declared prerequisites = %v, want 12 and 15", request.WorkUnit.DependsOnIssues)
	}

	replay, err := service.Submit(ctx, dependentSubmitCmd("cmd-1", ownIssue, 12, 15))
	if err != nil || replay.Submission.TaskID != accepted.Submission.TaskID {
		t.Fatalf("reordered replay = %+v, %v; want the recorded task", replay.Submission, err)
	}
	refuse("a changed list", dependentSubmitCmd("cmd-1", ownIssue, 12), store.ErrImmutableConflict)
	refuse("a dropped list", dependentSubmitCmd("cmd-1", ownIssue), store.ErrImmutableConflict)
}
