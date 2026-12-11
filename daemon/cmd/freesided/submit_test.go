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

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/golden"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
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
