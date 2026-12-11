package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/golden"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
)

func writeSubmissionInputs(t *testing.T, root string) (taskPath, policyPath, publicationPath string) {
	t.Helper()
	taskPath = filepath.Join(root, "spec.md")
	policyPath = filepath.Join(root, "policy.json")
	publicationPath = filepath.Join(root, "publication.json")
	if err := os.WriteFile(taskPath, []byte("# Task\n\nImplement the thing.\n"), 0o600); err != nil {
		t.Fatalf("write spec: %v", err)
	}
	policy := submissionPolicyBody("daemon/**", strings.Repeat("ab", 32))
	if err := os.WriteFile(policyPath, []byte(policy), 0o600); err != nil {
		t.Fatalf("write policy: %v", err)
	}
	publication := `{"title":"Test the task","body":"## Why\n\nCloses #123.\n","commit_author":{"app_slug":"freeside-test","bot_user_id":12345}}`
	if err := os.WriteFile(publicationPath, []byte(publication), 0o600); err != nil {
		t.Fatalf("write publication metadata: %v", err)
	}
	return taskPath, policyPath, publicationPath
}

const smallestWorkUnit = `{"completion_criterion":"bound_pr_merged"}`

func declaredWorkUnit(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "work-unit.json")
	if err := os.WriteFile(path, []byte(smallestWorkUnit), 0o600); err != nil {
		t.Fatalf("write work-unit declaration: %v", err)
	}
	return path
}

func declareApplyRequest(t *testing.T, req submitApplyRequest) submitApplyRequest {
	t.Helper()
	req.WorkUnit = &domain.WorkUnitDeclarationInput{
		CompletionCriterion: domain.CompletionBoundPRMerged,
		DeclaredPaths:       engine.DeclaredPathScope(req.Keys),
	}
	req.WorkUnitDigest = submissionBytes([]byte(smallestWorkUnit)).digest
	req.ImplementationRunID = engine.ManualSubmissionRunID("cli:"+req.SubmissionID,
		req.ProjectID, req.SpecDigest, req.PolicyDigest, req.PublicationBodyDigest, req.WorkUnitDigest)
	var err error
	if req.SpecificationRunID, err = engine.SpecificationRunIDForImplementation(req.ImplementationRunID); err != nil {
		t.Fatal(err)
	}
	if req.CampaignID, err = engine.ProductionCampaignIDForImplementation(req.ImplementationRunID); err != nil {
		t.Fatal(err)
	}
	if req.ResolvedPolicy, err = domain.NewResolvedPolicy(req.SpecificationRunID, req.Keys); err != nil {
		t.Fatal(err)
	}
	if err := validateSubmitApply(req); err != nil {
		t.Fatalf("declared request validation = %v", err)
	}
	return req
}

func submissionPolicyBody(paths, digestHex string) string {
	provenance := `,"provenance":{"source":"override","digest":"sha256:` + digestHex + `"}}`
	return `[{"key":"paths","value":"` + paths + `"` + provenance +
		`,{"key":"gates.spec_approval","value":"true"` + provenance +
		`,{"key":"specification.max_iterations","value":"4"` + provenance +
		`,{"key":"budgets.stage_active_time","value":"1h"` + provenance +
		`,{"key":"waiting.spec_approval_attention_after","value":"1m"` + provenance +
		`,{"key":"research.allowlist","value":"example.com"` + provenance +
		`,{"key":"research.max_response_bytes","value":"1024"` + provenance + `]`
}

func TestSubmitUsageDocumentsResultLanes(t *testing.T) {
	t.Parallel()
	flags := flag.NewFlagSet("freesided submit", flag.ContinueOnError)
	var output bytes.Buffer
	flags.SetOutput(&output)
	configureSubmitUsage(flags)
	flags.Usage()

	for _, phrase := range []string{
		"source submission: source_digest, source_artifact_id, publication_digest,\n    and one of source_issue or source_reference_omitted",
		"source_reference_omitted gives the reason when the pull request\nwill carry no publisher-written issue reference",
		"specification_policy_digest, specification_policy_artifact_id",
		"reserved implementation: implementation_run_id, implementation_invocation_id",
		"shared: task_id, project_id, composition_digest",
		"task_id is the input freesided inspect task -task takes",
		"run_id, invocation_id, stage_id, and work_unit_id are",
		"No deprecated\ndigest or artifact aliases are emitted",
		"spec_digest field returned by GET /runs/{implementation_run_id}",
	} {
		if !strings.Contains(output.String(), phrase) {
			t.Errorf("submit help missing %q:\n%s", phrase, output.String())
		}
	}
	if strings.Contains(output.String(), "-run-id") {
		t.Errorf("submit help still documents the removed -run-id flag:\n%s", output.String())
	}
}

func TestSubmitResultGolden(t *testing.T) {
	t.Parallel()
	result := submitResult{
		TaskID: "task-golden",
		RunID:  "run-implementation", SpecificationRunID: "run-specification", ProjectID: "project-golden",
		InvocationID: "inv-implement", StageID: "implement-run-implementation",
		ImplementationRunID: "run-implementation", ImplementationInvocationID: "inv-implement",
		ImplementationStageID:     "implement-run-implementation",
		SpecificationInvocationID: "inv-specify", SpecificationStageID: "specify-run-specification",
		SourceDigest:              "sha256:" + domain.Digest(strings.Repeat("a", 64)),
		SpecificationPolicyDigest: "sha256:" + domain.Digest(strings.Repeat("b", 64)),
		SourceArtifactID:          "source-artifact", SpecificationPolicyArtifactID: "specification-policy-artifact",
		PublicationDigest: "sha256:" + domain.Digest(strings.Repeat("c", 64)),
		CompositionDigest: "sha256:" + domain.Digest(strings.Repeat("e", 64)),
		WorkUnitID:        "work-unit-implementation",
		CampaignID:        "campaign-golden", AttemptNumber: 2,
		AttemptReason: "Retry after repairing the acceptance rig", ParentRunID: "run-parent",
		ApprovedSpecDigest: "sha256:" + domain.Digest(strings.Repeat("d", 64)),
		SourceIssue:        "https://github.com/example/project/issues/82",
	}
	body, err := json.MarshalIndent(result, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	golden.Assert(t, "submit-result", append(body, '\n'))
}

func TestSubmitCommandBindsCompositionManifest(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	root := t.TempDir()
	taskPath, policyPath, publicationPath := writeSubmissionInputs(t, root)
	manifest, identity := submissionCompositionManifest(t, "proj-submit", taskPath, policyPath, publicationPath)
	manifestPath := filepath.Join(root, "composition.json")
	if err := os.WriteFile(manifestPath, manifest, 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := submitCommandConfig{
		DBPath: filepath.Join(root, "freeside.db"), TaskPath: taskPath,
		PolicyPath: policyPath, WorkUnitPath: declaredWorkUnit(t), PublicationPath: publicationPath,
		CompositionPath: manifestPath, RequireComposition: true, SubmissionID: "composition-test",
		ProjectID: "proj-submit",
	}
	seedTemplateStore(t, cfg.DBPath)
	result, err := runSubmitCommand(ctx, cfg)
	if err != nil {
		t.Fatalf("submit: %v", err)
	}
	if wantDigest := domain.Digest(contentaddr.Sum(manifest)); result.CompositionDigest != wantDigest {
		t.Fatalf("composition digest = %q, want %q", result.CompositionDigest, wantDigest)
	}

	var changedManifest compositionManifest
	if err := json.Unmarshal(manifest, &changedManifest); err != nil {
		t.Fatal(err)
	}
	changedManifest.Identity.ImplementationRunID = "run-composition-other"
	changed, err := json.Marshal(changedManifest)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(manifestPath, changed, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := runSubmitCommand(ctx, cfg); !errors.Is(err, store.ErrImmutableConflict) {
		t.Fatalf("mismatched composition error = %v, want refusal", err)
	}
	changedManifest.Identity = identity
	changedManifest.Identity.SourceDigest = "sha256:" + domain.Digest(strings.Repeat("f", 64))
	changed, err = json.Marshal(changedManifest)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(manifestPath, changed, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := runSubmitCommand(ctx, cfg); !errors.Is(err, store.ErrImmutableConflict) {
		t.Fatalf("mismatched input digest error = %v, want refusal", err)
	}
	changed = bytes.Replace(manifest, []byte(`"status":"passed"`), []byte(`"status":"failed"`), 1)
	if err := os.WriteFile(manifestPath, changed, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := runSubmitCommand(ctx, cfg); !errors.Is(err, store.ErrImmutableConflict) {
		t.Fatalf("failed composition error = %v, want refusal", err)
	}
}

func TestSubmitBindsLaunchCompositionManifest(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		edit func(*compositionManifest)
		want string
	}{
		"matching launch": {func(*compositionManifest) {}, ""},
		"other App bot": {func(m *compositionManifest) {
			m.PublicationAuthor = &engine.ProductionCommitAuthor{AppSlug: "other-app", BotUserID: 12345}
		}, "is not the run's App bot other-app[bot]"},
		"other project":         {func(m *compositionManifest) { m.Project = "proj-other" }, "is not the run's project proj-other"},
		"paths outside the run": {func(m *compositionManifest) { m.AllowedPaths = []string{"app/**"} }, "paths policy"},
		"no settings digest":    {func(m *compositionManifest) { m.SettingsDigest = "" }, "binds no submission and no launch"},
		"no project":            {func(m *compositionManifest) { m.Project = "" }, "binds no submission and no launch"},
		"failed launch":         {func(m *compositionManifest) { m.Status = compositionFailed }, "is not a passing"},
		"v1 launch": {func(m *compositionManifest) {
			m.Version = "freeside-production-composition-v1"
		}, "is not a passing"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			body := writeLaunchManifest(t, root, tc.edit)
			dbPath := filepath.Join(root, "freeside.db")
			seedTemplateStore(t, dbPath)
			h, err := run(t.Context(), nil, config{Environment: environmentEphemeral, DBPath: dbPath, ListenAddr: "127.0.0.1:0"})
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = h.Close() }()
			result, err := runSubmitCommand(t.Context(), launchSubmitConfig(t, root, dbPath))
			if tc.want == "" {
				if err != nil {
					t.Fatalf("submit: %v", err)
				}
				if want := domain.Digest(contentaddr.Sum(body)); result.CompositionDigest != want {
					t.Fatalf("composition digest = %q, want the launch manifest's %q", result.CompositionDigest, want)
				}
				return
			}
			if !errors.Is(err, domain.ErrParentKeyMismatch) && !errors.Is(err, domain.ErrPathBoundaryMismatch) ||
				!strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error %v, want a refusal naming %q", err, tc.want)
			}
		})
	}
}

func TestDeputyAdmitsOnlyWorkBoundToItsLaunch(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		failedCheck bool
		unbound     bool
		want        string
	}{
		"bound to the launch":    {},
		"no composition":         {unbound: true, want: "must bind this deputy's launch manifest"},
		"deputy check failed":    {failedCheck: true, want: "accepts no new work"},
		"failed and no manifest": {failedCheck: true, unbound: true, want: "accepts no new work"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			body := writeLaunchManifest(t, root, func(*compositionManifest) {})
			var manifest compositionManifest
			if err := json.Unmarshal(body, &manifest); err != nil {
				t.Fatal(err)
			}
			launch := &deputyLaunch{ManifestDigest: domain.Digest(contentaddr.Sum(body)), Manifest: manifest}
			if tc.failedCheck {
				launch = &deputyLaunch{Manifest: manifest}
			}
			dbPath := filepath.Join(root, "freeside.db")
			seedTemplateStore(t, dbPath)
			h, err := run(t.Context(), nil, config{
				Environment: environmentEphemeral, DBPath: dbPath, ListenAddr: "127.0.0.1:0", DeputyLaunch: launch,
			})
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = h.Close() }()
			cfg := launchSubmitConfig(t, root, dbPath)
			cfg.RequireComposition = !tc.unbound
			_, err = runSubmitCommand(t.Context(), cfg)
			if tc.want != "" {
				if !errors.Is(err, domain.ErrParentKeyMismatch) || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("error %v, want a refusal naming %q", err, tc.want)
				}
				return
			}
			if err != nil {
				t.Fatalf("bound submit: %v", err)
			}
			if _, err := runSubmitCommand(t.Context(), cfg); err != nil {
				t.Fatalf("replay of an accepted submission: %v", err)
			}
		})
	}
}

func TestDeputyLaunchAdmitRechecksTheLaunchBinding(t *testing.T) {
	t.Parallel()
	author := engine.ProductionCommitAuthor{AppSlug: "freeside-test", BotUserID: 12345}
	launch := &deputyLaunch{ManifestDigest: "sha256:m", Manifest: compositionManifest{
		Version: compositionManifestVersion, Status: compositionPassed,
		SettingsDigest: "sha256:s", Project: "proj-submit", PublicationAuthor: &author,
		AllowedPaths: []string{"daemon/**"},
	}}
	pathsPolicy := func(paths string) domain.ResolvedPolicy {
		policy, err := domain.NewResolvedPolicy("run-admit", []domain.PolicyKey{{
			Key: "paths", Value: paths,
			Provenance: domain.KeyProvenance{
				Source: domain.ProvenanceOverride, Digest: domain.Digest("sha256:" + strings.Repeat("ab", 32)),
			},
		}})
		if err != nil {
			t.Fatal(err)
		}
		return policy
	}
	policy := pathsPolicy("daemon/**")
	if err := (*deputyLaunch)(nil).admit("proj-any", engine.ProductionCommitAuthor{}, "", policy); err != nil {
		t.Fatalf("a daemon that is not a deputy: %v", err)
	}
	if err := launch.admit("proj-submit", author, "sha256:m", policy); err != nil {
		t.Fatalf("bound request: %v", err)
	}
	other := engine.ProductionCommitAuthor{AppSlug: "other-app", BotUserID: 1}
	for name, err := range map[string]error{
		"other project":  launch.admit("proj-other", author, "sha256:m", policy),
		"other App bot":  launch.admit("proj-submit", other, "sha256:m", policy),
		"other manifest": launch.admit("proj-submit", author, "sha256:other", policy),
		"other paths":    launch.admit("proj-submit", author, "sha256:m", pathsPolicy("app/**")),
	} {
		if !errors.Is(err, domain.ErrParentKeyMismatch) && !errors.Is(err, domain.ErrPathBoundaryMismatch) {
			t.Errorf("%s: %v, want a refusal", name, err)
		}
	}
}

func TestDeputyLaunchGatesPairedClientSubmissions(t *testing.T) {
	t.Parallel()
	author := engine.ProductionCommitAuthor{AppSlug: "freeside-test", BotUserID: 12345}
	manifest := compositionManifest{
		Version: compositionManifestVersion, Status: compositionPassed,
		SettingsDigest: "sha256:s", Project: "proj-submit", PublicationAuthor: &author,
		AllowedPaths: []string{"daemon/**"},
	}
	pathsKeys := func(paths string) []domain.PolicyKey {
		return []domain.PolicyKey{{
			Key: "paths", Value: paths,
			Provenance: domain.KeyProvenance{
				Source: domain.ProvenanceOverride, Digest: domain.Digest("sha256:" + strings.Repeat("ab", 32)),
			},
		}}
	}
	configured := map[domain.ProjectID]engine.ManualInitiator{
		"proj-submit":      {PolicyKeys: pathsKeys("daemon/**"), CommitAuthor: author},
		"proj-other":       {PolicyKeys: pathsKeys("daemon/**"), CommitAuthor: author},
		"proj-other-paths": {PolicyKeys: pathsKeys("app/**"), CommitAuthor: author},
	}
	lookup := func(project domain.ProjectID) (engine.ManualInitiator, bool) {
		initiator, ok := configured[project]
		return initiator, ok
	}

	passing := (&deputyLaunch{ManifestDigest: "sha256:m", Manifest: manifest}).gateManualInitiator(lookup, nil)
	if initiator, ok := passing("proj-submit"); !ok || initiator.CommitAuthor != author {
		t.Fatalf("the launch's own project: %+v, %v", initiator, ok)
	}
	for _, project := range []domain.ProjectID{"proj-other", "proj-other-paths", "proj-unconfigured"} {
		if _, ok := passing(project); ok {
			t.Errorf("%s resolved under a launch that does not admit it", project)
		}
	}
	failed := (&deputyLaunch{Manifest: manifest}).gateManualInitiator(lookup, nil)
	if _, ok := failed("proj-submit"); ok {
		t.Error("a deputy whose start-up check failed resolved a project")
	}
	notDeputy := (*deputyLaunch)(nil).gateManualInitiator(lookup, nil)
	if _, ok := notDeputy("proj-other"); !ok {
		t.Error("a daemon that is not a deputy refused a configured project")
	}
}

func TestSubmitRefusesALaunchManifestWithoutItsDeputy(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeLaunchManifest(t, root, func(*compositionManifest) {})
	dbPath := filepath.Join(root, "freeside.db")
	seedTemplateStore(t, dbPath)
	_, err := runSubmitCommand(t.Context(), launchSubmitConfig(t, root, dbPath))
	if !errors.Is(err, domain.ErrParentKeyMismatch) || !strings.Contains(err.Error(), "no deputy serves") {
		t.Fatalf("submit with no deputy: %v", err)
	}
}

func writeLaunchManifest(t *testing.T, root string, edit func(*compositionManifest)) []byte {
	t.Helper()
	manifest := compositionManifest{
		Version: compositionManifestVersion, Status: compositionPassed,
		SettingsDigest:    "sha256:" + domain.Digest(strings.Repeat("5", 64)),
		Project:           "proj-submit",
		PublicationAuthor: &engine.ProductionCommitAuthor{AppSlug: "freeside-test", BotUserID: 12345},
		AllowedPaths:      []string{"daemon/**"},
	}
	edit(&manifest)
	body, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, deputyCompositionManifestName), body, 0o600); err != nil {
		t.Fatal(err)
	}
	return body
}

func launchSubmitConfig(t *testing.T, root, dbPath string) submitCommandConfig {
	t.Helper()
	taskPath, policyPath, publicationPath := writeSubmissionInputs(t, root)
	return submitCommandConfig{
		DBPath: dbPath, TaskPath: taskPath,
		PolicyPath: policyPath, WorkUnitPath: declaredWorkUnit(t), PublicationPath: publicationPath,
		RequireComposition: true, SubmissionID: "launch-test", ProjectID: "proj-submit",
	}
}

func TestSubmitRefusesAV1Manifest(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	taskPath, policyPath, publicationPath := writeSubmissionInputs(t, root)
	manifest, _ := submissionCompositionManifest(t, "proj-submit", taskPath, policyPath, publicationPath)
	legacy := bytes.Replace(manifest, []byte(compositionManifestVersion), []byte("freeside-production-composition-v1"), 1)
	manifestPath := filepath.Join(root, "composition.json")
	if err := os.WriteFile(manifestPath, legacy, 0o600); err != nil {
		t.Fatal(err)
	}
	seedTemplateStore(t, filepath.Join(root, "freeside.db"))
	if _, err := runSubmitCommand(t.Context(), submitCommandConfig{
		DBPath: filepath.Join(root, "freeside.db"), TaskPath: taskPath,
		PolicyPath: policyPath, WorkUnitPath: declaredWorkUnit(t), PublicationPath: publicationPath,
		CompositionPath: manifestPath, RequireComposition: true, SubmissionID: "composition-test",
		ProjectID: "proj-submit",
	}); err == nil || !strings.Contains(err.Error(), "is not a passing "+compositionManifestVersion) {
		t.Fatalf("v1 manifest submit = %v, want the version refusal", err)
	}
}

func TestSubmitRequiresTheDefaultManifestToExist(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	taskPath, policyPath, publicationPath := writeSubmissionInputs(t, root)
	_, err := runSubmitCommand(t.Context(), submitCommandConfig{
		DBPath: filepath.Join(root, "freeside.db"), TaskPath: taskPath,
		PolicyPath: policyPath, WorkUnitPath: declaredWorkUnit(t), PublicationPath: publicationPath,
		RequireComposition: true, SubmissionID: "no-manifest", ProjectID: "proj-submit",
	})
	if err == nil || !strings.Contains(err.Error(), filepath.Join(root, deputyCompositionManifestName)) {
		t.Fatalf("missing default manifest: %v", err)
	}
}

func submissionCompositionManifest(
	t *testing.T, projectID domain.ProjectID, taskPath, policyPath, publicationPath string,
) ([]byte, compositionIdentity) {
	t.Helper()
	spec, err := readSubmissionFile(taskPath)
	if err != nil {
		t.Fatal(err)
	}
	policy, err := readSubmissionFile(policyPath)
	if err != nil {
		t.Fatal(err)
	}
	var keys []domain.PolicyKey
	if err := strictjson.Decode(
		policy.body, &keys, strictjson.TolerateInvalidUTF8, strictjson.Limit(maxSubmissionFileBytes),
	); err != nil {
		t.Fatal(err)
	}
	policyDigest, err := (domain.ResolvedPolicy{Keys: keys}).ComputeDigest()
	if err != nil {
		t.Fatal(err)
	}
	publication, err := readSubmissionFile(publicationPath)
	if err != nil {
		t.Fatal(err)
	}
	var publicationValue engine.ProductionPublication
	if err := strictjson.Decode(
		publication.body, &publicationValue,
		strictjson.TolerateInvalidUTF8, strictjson.Limit(maxSubmissionFileBytes),
	); err != nil {
		t.Fatal(err)
	}
	publicationBody, err := json.Marshal(publicationValue)
	if err != nil {
		t.Fatal(err)
	}
	workUnitDigest := submissionBytes([]byte(smallestWorkUnit)).digest
	identity := compositionIdentity{
		SubmissionID: "composition-test", SourceDigest: spec.digest, PolicyDigest: policyDigest, PublicationDigest: submissionBytes(publicationBody).digest,
		WorkUnitDigest: workUnitDigest,
	}
	identity.ImplementationRunID = engine.ManualSubmissionRunID(
		"cli:composition-test", projectID, spec.digest, policyDigest, submissionBytes(publicationBody).digest, workUnitDigest,
	)
	identity.ImplementationInvocationID = domain.InvocationID(
		"inv-implement-" + string(identity.ImplementationRunID),
	)
	body, err := json.Marshal(compositionManifest{
		Version: compositionManifestVersion, Status: compositionPassed, Identity: identity,
	})
	if err != nil {
		t.Fatal(err)
	}
	return body, identity
}

func TestSubmitRefusesAnExistingStoreWithoutItsTopicKey(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root := t.TempDir()
	taskPath, policyPath, publicationPath := writeSubmissionInputs(t, root)
	dbPath := filepath.Join(root, "freeside.db")
	storetest.Copy(t, dbPath)

	_, err := runSubmitCommand(ctx, submitCommandConfig{
		DBPath: dbPath, TaskPath: taskPath, PolicyPath: policyPath,
		WorkUnitPath: declaredWorkUnit(t), PublicationPath: publicationPath,
		ProjectID: "proj-submit",
	})
	if !errors.Is(err, errTopicKeyMissing) {
		t.Fatalf("submit error = %v, want errTopicKeyMissing", err)
	}
}

func TestSubmitCommandRefusesBadInputs(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root := t.TempDir()
	taskPath, policyPath, publicationPath := writeSubmissionInputs(t, root)
	base := submitCommandConfig{
		DBPath:   filepath.Join(root, "freeside.db"),
		TaskPath: taskPath, PolicyPath: policyPath, WorkUnitPath: declaredWorkUnit(t), PublicationPath: publicationPath,
		ProjectID: "proj-submit",
	}

	missing := base
	missing.TaskPath = filepath.Join(root, "absent.md")
	seedTemplateStore(t, base.DBPath)
	if _, err := runSubmitCommand(ctx, missing); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing spec error = %v, want ErrNotExist", err)
	}

	empty := base
	empty.TaskPath = filepath.Join(root, "empty.md")
	if err := os.WriteFile(empty.TaskPath, nil, 0o600); err != nil {
		t.Fatalf("write empty spec: %v", err)
	}
	if _, err := runSubmitCommand(ctx, empty); err == nil {
		t.Fatal("empty spec was accepted")
	}

	invalidPolicy := base
	invalidPolicy.PolicyPath = filepath.Join(root, "invalid-policy.json")
	if err := os.WriteFile(invalidPolicy.PolicyPath, []byte(`{"paths":["daemon/**"]}`), 0o600); err != nil {
		t.Fatalf("write invalid policy: %v", err)
	}
	if _, err := runSubmitCommand(ctx, invalidPolicy); err == nil {
		t.Fatal("an opaque policy document was accepted as a resolved policy")
	}
	duplicatePolicy := base
	duplicatePolicy.PolicyPath = filepath.Join(root, "duplicate-policy.json")
	duplicateBody := `[{"key":"paths","key":"egress","value":"daemon/**","provenance":{"source":"override","digest":"sha256:` +
		strings.Repeat("ab", 32) + `"}}]`
	if err := os.WriteFile(duplicatePolicy.PolicyPath, []byte(duplicateBody), 0o600); err != nil {
		t.Fatalf("write duplicate-key policy: %v", err)
	}
	if _, err := runSubmitCommand(ctx, duplicatePolicy); err == nil {
		t.Fatal("a policy with duplicate JSON keys was accepted")
	}

	for name, body := range map[string]string{
		"invalid branch":     `{"branch":"bad branch","title":"Test work","body":"Reviewer context.","commit_author":{"app_slug":"freeside-test","bot_user_id":12345}}`,
		"reserved branch":    `{"branch":"freeside/task","title":"Test work","body":"Reviewer context.","commit_author":{"app_slug":"freeside-test","bot_user_id":12345}}`,
		"missing title":      `{"body":"Reviewer context.","commit_author":{"app_slug":"freeside-test","bot_user_id":12345}}`,
		"multiline title":    `{"title":"Bad\ntitle","body":"Reviewer context.","commit_author":{"app_slug":"freeside-test","bot_user_id":12345}}`,
		"unknown field":      `{"title":"Test work","body":"Reviewer context.","summary":"hidden","commit_author":{"app_slug":"freeside-test","bot_user_id":12345}}`,
		"duplicate field":    `{"title":"First","title":"Second","body":"Reviewer context.","commit_author":{"app_slug":"freeside-test","bot_user_id":12345}}`,
		"publication marker": `{"title":"Test work","body":"<!-- freeside:publication-identity=sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa -->","commit_author":{"app_slug":"freeside-test","bot_user_id":12345}}`,
		"missing body":       `{"title":"Test work","commit_author":{"app_slug":"freeside-test","bot_user_id":12345}}`,
		"missing author":     `{"title":"Test work","body":"Reviewer context."}`,
		"invalid app slug":   `{"title":"Test work","body":"Reviewer context.","commit_author":{"app_slug":"Freeside Test","bot_user_id":12345}}`,
	} {
		t.Run(name, func(t *testing.T) {
			invalid := base
			invalid.PublicationPath = filepath.Join(root, strings.ReplaceAll(name, " ", "-")+".json")
			if err := os.WriteFile(invalid.PublicationPath, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := runSubmitCommand(ctx, invalid); err == nil {
				t.Fatalf("publication metadata %q was accepted", body)
			}
		})
	}

	noProject := base
	noProject.ProjectID = ""
	if _, err := runSubmitCommand(ctx, noProject); err == nil {
		t.Fatal("missing project was accepted")
	}

	pinned := base
	pinned.SubmissionID = "run-pinned"
	if _, err := runSubmitCommand(ctx, pinned); err != nil {
		t.Fatalf("pinned submit: %v", err)
	}
	changed := pinned
	changed.TaskPath = filepath.Join(root, "changed.md")
	if err := os.WriteFile(changed.TaskPath, []byte("# Different task\n"), 0o600); err != nil {
		t.Fatalf("write changed spec: %v", err)
	}
	if _, err := runSubmitCommand(ctx, changed); !errors.Is(err, store.ErrImmutableConflict) {
		t.Fatalf("retargeting submit error = %v, want ErrImmutableTransition", err)
	}
	changedPublication := pinned
	changedPublication.PublicationPath = filepath.Join(root, "changed-publication.json")
	if err := os.WriteFile(
		changedPublication.PublicationPath,
		[]byte(`{"title":"Change the public outcome","body":"Reviewer context.","commit_author":{"app_slug":"freeside-test","bot_user_id":12345}}`),
		0o600,
	); err != nil {
		t.Fatal(err)
	}
	if _, err := runSubmitCommand(ctx, changedPublication); !errors.Is(err, store.ErrImmutableConflict) {
		t.Fatalf("publication retargeting error = %v, want ErrImmutableTransition", err)
	}
}

func TestSubmitRefusesAnUnrunnablePolicyBeforeSaving(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		policy string
		want   error
	}{
		"path boundary not an explicit allowlist": {
			policy: submissionPolicyBody("**/*", strings.Repeat("ab", 32)),
			want:   domain.ErrPathBoundaryMismatch,
		},
		"launch size that cannot resolve": {
			policy: strings.TrimSuffix(submissionPolicyBody("daemon/**", strings.Repeat("ab", 32)), "]") +
				`,{"key":"` + runnerio.PolicyWriterMemoryMiB + `","value":"2G","provenance":{"source":"override","digest":"sha256:` +
				strings.Repeat("ab", 32) + `"}}]`,
			want: runnerio.ErrLaunchSizePolicy,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			taskPath, policyPath, publicationPath := writeSubmissionInputs(t, root)
			if err := os.WriteFile(policyPath, []byte(tc.policy), 0o600); err != nil {
				t.Fatal(err)
			}
			cfg := submitCommandConfig{
				SubmissionID: "unrunnable", DBPath: filepath.Join(root, "freeside.db"),
				TaskPath: taskPath, PolicyPath: policyPath, WorkUnitPath: declaredWorkUnit(t), PublicationPath: publicationPath,
				ProjectID: "proj-submit",
			}
			if _, err := runSubmitCommand(t.Context(), cfg); !errors.Is(err, tc.want) {
				t.Fatalf("submit = %v, want %v", err, tc.want)
			}
			for _, path := range []string{submissionJournalPath(cfg.DBPath, cfg.SubmissionID), cfg.DBPath} {
				if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("refused submission left %s: %v", path, err)
				}
			}
		})
	}
}
