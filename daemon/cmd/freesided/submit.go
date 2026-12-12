package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/admissionauth"
	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/specify"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
	"github.com/freeside-ai/freeside/daemon/internal/ward"
)

const maxSubmissionFileBytes = 4 << 20

const submitResultHelp = `
Result JSON fields by lane:
  source submission: source_digest, source_artifact_id, publication_digest,
    and one of source_issue or source_reference_omitted
  specification: specification_run_id, specification_invocation_id, specification_stage_id,
    specification_policy_digest, specification_policy_artifact_id
  reserved implementation: implementation_run_id, implementation_invocation_id,
    implementation_stage_id, campaign_id, attempt_number
  shared: task_id, project_id, composition_digest

task_id is the input freesided inspect task -task takes.

The legacy fields run_id, invocation_id, stage_id, and work_unit_id are
compatibility aliases bound to the reserved implementation run. The former
spec_digest and spec_artifact_id fields are source_digest and
source_artifact_id; policy_digest and policy_artifact_id are
specification_policy_digest and specification_policy_artifact_id. No deprecated
digest or artifact aliases are emitted.

specification_policy_digest and specification_policy_artifact_id name the
stored policy (the -policy file with the Workflow settings pane's keys
overlaid from the store's layers), which can differ from the file's digest
used to derive the run identity.

source_issue is the issue the pull request will reference: the publication
file's source_issue, which must equal a task source that is exactly one GitHub
issue URL. source_reference_omitted gives the reason when the pull request
will carry no publisher-written issue reference.

replaced_task, present only with --replace, is the abandon result for the
replaced task: released, episode, workflow_closed, retired_items, and
cleanup_complete, as freesided abandon reports them.

The approved implementation specification digest is available before start on
the specification-approval AttentionItem claim, and after the run exists from
the spec_digest field returned by GET /runs/{implementation_run_id}.
`

func configureSubmitUsage(flags *flag.FlagSet) {
	flags.Usage = func() {
		_, _ = fmt.Fprintf(flags.Output(), "Usage of %s:\n", flags.Name())
		flags.PrintDefaults()
		_, _ = fmt.Fprint(flags.Output(), submitResultHelp)
	}
}

func validateWriterStopBudget(writerStop, supervision time.Duration) error {
	if writerStop < 0 {
		return fmt.Errorf("writer-stop-timeout %s must not be negative", writerStop)
	}
	effective := writerStop
	if effective == 0 {
		effective = ward.DefaultWriterStopTimeout
	}
	if supervision > 0 && effective >= supervision {
		return fmt.Errorf(
			"writer-stop-timeout %s must be below supervision-timeout %s: supervision bounds the whole workflow and would stop the run before the writer budget elapses; raise -supervision-timeout or lower the writer budget",
			effective, supervision)
	}
	return nil
}

func runSubmitMain(args []string) {
	flags := flag.NewFlagSet("freesided submit", flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	configureSubmitUsage(flags)
	dbPath := flags.String("db", "", "SQLite database path (required)")
	taskPath := flags.String("task", "", "task source file (required)")
	policyPath := flags.String("policy", "", "base per-run policy-key JSON array (required); keys the Workflow settings pane owns resolve from the store's layers for new work")
	publicationPath := flags.String("publication", "", "reviewer-facing pull-request metadata JSON file (required); "+
		"a task that is exactly one GitHub issue URL needs source_issue set to that URL")
	compositionPath := flags.String("composition-manifest", "", "passing production-composition manifest bound to the submitted inputs "+
		"(with --require-composition, defaults to composition-manifest.json beside -db, where deputy writes it)")
	requireComposition := flags.Bool("require-composition", false, "require trusted production-composition evidence (unattended submission)")
	workUnitPath := flags.String("work-unit", "", "work-unit declaration JSON file (required for new work; §5.18 capture); "+
		`the smallest is {"completion_criterion":"bound_pr_merged"}`)
	projectID := flags.String("project", "", "project id the run belongs to (required)")
	submissionID := flags.String("submission-id", "", "prepared identity for new work (otherwise generated and saved before submission)")
	retrySubmissionID := flags.String("retry-submission-id", "", "manually retry a saved submission using its original inputs")
	replaceTaskID := flags.String("replace", "", "abandon this task and submit the new one in the same write; the task must be "+
		"in -project, hold the submitted source, be unfinished, and have only execution failures open")
	var taskLines taskLineFlag
	flags.Var(&taskLines, "task-line", "choose what runs this task's role, as role=enrollment/model/effort "+
		"(repeatable; roles: "+taskLineRoleList()+"); a line that cannot be honored refuses the attempt and never "+
		"falls back to the lineup; a reviewer line must select what the review source runs, or the task's review is refused")
	var attachPaths attachFlag
	flags.Var(&attachPaths, "attach", "attach this file to the task under its base name (repeatable; files only, "+
		"an image at most 10 MiB, any other file at most 32 MiB, 100 MiB and 1,000 files per task); "+
		"the bytes go to the blob store beside -db, so run submit as the daemon's user with the daemon's database path")
	writerStopTimeout := flags.Duration("writer-stop-timeout", 0,
		"implementation writer-container budget, vetted against -supervision-timeout before the run is created; 0 uses the ward default")
	supervisionTimeout := flags.Duration("supervision-timeout", 0,
		"harness workflow supervision deadline the writer budget must stay below; 0 skips the check")
	deputyStartWait := flags.Duration("deputy-start-wait", 15*time.Minute,
		"with --require-composition, how long to wait for a deputy that is still starting on -db to finish its "+
			"self-check and serve; 0 doesn't wait")
	if err := flags.Parse(args); err != nil {
		os.Exit(2)
	}
	if err := validateWriterStopBudget(*writerStopTimeout, *supervisionTimeout); err != nil {
		fmt.Fprintln(os.Stderr, "freesided:", err)
		os.Exit(1)
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if *requireComposition && *dbPath != "" {
		if err := waitForStartingDeputy(ctx, *dbPath, *deputyStartWait, os.Stderr); err != nil {
			fmt.Fprintln(os.Stderr, "freesided:", err)
			os.Exit(1)
		}
	}
	result, err := runSubmitCommand(ctx, submitCommandConfig{
		SubmissionID: *submissionID, RetrySubmissionID: *retrySubmissionID,
		DBPath: *dbPath, TaskPath: *taskPath, PolicyPath: *policyPath,
		PublicationPath: *publicationPath, WorkUnitPath: *workUnitPath,
		CompositionPath:    *compositionPath,
		RequireComposition: *requireComposition,
		ProjectID:          domain.ProjectID(*projectID),
		TaskLines:          taskLines, AttachPaths: attachPaths,
		ReplaceTaskID: domain.TaskID(*replaceTaskID),
	})
	if err != nil {
		if result.TaskID != "" {
			_ = json.NewEncoder(os.Stdout).Encode(result)
		}
		fmt.Fprintln(os.Stderr, "freesided:", err)
		os.Exit(1)
	}
	if err := json.NewEncoder(os.Stdout).Encode(result); err != nil {
		fmt.Fprintln(os.Stderr, "freesided:", err)
		os.Exit(1)
	}
}

const deputyStartPoll = 500 * time.Millisecond

func waitForStartingDeputy(ctx context.Context, db string, bound time.Duration, stderr io.Writer) error {
	canonical, err := canonicalDatabasePath(db)
	if err != nil {
		canonical = db
	}
	acquisition := newDeputyPaths(filepath.Dir(canonical)).Acquisition
	ready := func() bool { return fileExists(canonical + ".control.json") }
	if bound <= 0 || ready() || !fileExists(acquisition) {
		return nil
	}
	_, _ = fmt.Fprintf(stderr, "freesided: waiting up to %s for the deputy on %s to finish starting\n", bound, db)
	timeout := time.NewTimer(bound)
	defer timeout.Stop()
	poll := time.NewTicker(deputyStartPoll)
	defer poll.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timeout.C:
			return fmt.Errorf("the deputy on %s is still starting after %s, or it stopped without removing %s; "+
				"rerun once it logs \"ready for submissions\"", db, bound, acquisition)
		case <-poll.C:
			if ready() || !fileExists(acquisition) {
				return nil
			}
		}
	}
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

type submitCommandConfig struct {
	SubmissionID       string
	RetrySubmissionID  string
	SavedInputs        map[string][]byte
	DBPath             string
	TaskPath           string
	PolicyPath         string
	PublicationPath    string
	WorkUnitPath       string
	CompositionPath    string
	RequireComposition bool
	ProjectID          domain.ProjectID
	TaskLines          []domain.TaskLineChoice      `json:",omitempty"`
	AttachPaths        []string                     `json:"-"`
	Attachments        []signet.TaskAttachmentInput `json:",omitempty"`
	ReplaceTaskID      domain.TaskID                `json:",omitempty"`
	attachmentFiles    []attachmentFile
}

type taskLineFlag []domain.TaskLineChoice

func (f *taskLineFlag) String() string { return "" }

func (f *taskLineFlag) Set(value string) error {
	role, selection, found := strings.Cut(value, "=")
	rest, effort, cutEffort := cutLast(selection, "/")
	enrollment, model, cutModel := cutLast(rest, "/")
	if !found || !cutEffort || !cutModel || role == "" || enrollment == "" || model == "" || effort == "" {
		return errors.New("want role=enrollment/model/effort")
	}
	*f = append(*f, domain.TaskLineChoice{Role: domain.RoleName(role), Selection: &domain.TaskLineSelection{
		EnrollmentID: domain.ClientEnrollmentID(enrollment), ModelID: model, Effort: effort,
	}})
	return nil
}

func cutLast(s, sep string) (before, after string, found bool) {
	i := strings.LastIndex(s, sep)
	if i < 0 {
		return s, "", false
	}
	return s[:i], s[i+len(sep):], true
}

func taskLineRoleList() string {
	roles := make([]string, len(domain.TaskLineRoles))
	for i, role := range domain.TaskLineRoles {
		roles[i] = string(role)
	}
	return strings.Join(roles, ", ")
}

type submittedWorkUnit struct {
	CompletionCriterion domain.CompletionCriterionKind `json:"completion_criterion"`
	BoundIssue          *int                           `json:"bound_issue,omitempty"`
	DependsOnIssues     []int                          `json:"depends_on_issues,omitempty"`
	ContractSerialized  bool                           `json:"contract_serialized,omitempty"`
}

type submitResult struct {
	SubmissionID                  string              `json:"submission_id,omitempty"`
	TaskID                        domain.TaskID       `json:"task_id"`
	RunID                         domain.RunID        `json:"run_id"`
	SpecificationRunID            domain.RunID        `json:"specification_run_id"`
	ProjectID                     domain.ProjectID    `json:"project_id"`
	InvocationID                  domain.InvocationID `json:"invocation_id"`
	StageID                       domain.StageID      `json:"stage_id"`
	ImplementationRunID           domain.RunID        `json:"implementation_run_id"`
	ImplementationInvocationID    domain.InvocationID `json:"implementation_invocation_id"`
	ImplementationStageID         domain.StageID      `json:"implementation_stage_id"`
	SpecificationInvocationID     domain.InvocationID `json:"specification_invocation_id"`
	SpecificationStageID          domain.StageID      `json:"specification_stage_id"`
	SourceDigest                  domain.Digest       `json:"source_digest"`
	SpecificationPolicyDigest     domain.Digest       `json:"specification_policy_digest"`
	SourceArtifactID              domain.ArtifactID   `json:"source_artifact_id"`
	SpecificationPolicyArtifactID domain.ArtifactID   `json:"specification_policy_artifact_id"`
	PublicationDigest             domain.Digest       `json:"publication_digest"`
	CompositionDigest             domain.Digest       `json:"composition_digest,omitempty"`
	WorkUnitID                    domain.WorkUnitID   `json:"work_unit_id,omitempty"`
	CampaignID                    domain.CampaignID   `json:"campaign_id,omitempty"`
	AttemptNumber                 int                 `json:"attempt_number,omitempty"`
	AttemptReason                 string              `json:"attempt_reason,omitempty"`
	ParentRunID                   domain.RunID        `json:"parent_run_id,omitempty"`
	ApprovedSpecDigest            domain.Digest       `json:"approved_spec_digest,omitempty"`
	SourceIssue                   string              `json:"source_issue,omitempty"`
	SourceReferenceOmitted        string              `json:"source_reference_omitted,omitempty"`
	ReplacedTask                  *abandonResult      `json:"replaced_task,omitempty"`
}

const (
	sourceOmittedNotAnIssue = "the task source is not exactly one canonical GitHub issue URL"
	sourceOmittedBeforeRule = "accepted before a source reference was required"
)

type sourceReference struct{ issue, omitted string }

type sourceReferenceError string

func (e sourceReferenceError) Error() string { return string(e) }

var errWorkUnitRequired = errors.New(
	`a new submission needs a work-unit declaration: pass --work-unit with a JSON file, ` +
		`the smallest being {"completion_criterion":"bound_pr_merged"}; ` +
		`a task submitted without one never finishes when its pull request merges`)

var errDuplicateSource = errors.New("duplicate source")

func submittedSourceReference(task []byte, publication engine.ProductionPublication) (sourceReference, error) {
	issue := engine.TaskSourceIssue(task)
	switch {
	case publication.SourceIssue != "" && publication.SourceIssue != issue:
		return sourceReference{}, sourceReferenceError(
			"publication source_issue is not the task source: the task file must hold that issue URL and nothing else")
	case issue != "" && publication.SourceIssue == "":
		return sourceReference{}, sourceReferenceError(
			`the task source is one GitHub issue URL, so the publication file must name it: set "source_issue" to that URL under "recipe": "freeside.client-publication/v3" and remove "title" and "body"`)
	case issue == "":
		return sourceReference{omitted: sourceOmittedNotAnIssue}, nil
	}
	return sourceReference{issue: issue}, nil
}

func acceptedSourceReference(publication engine.ProductionPublication) sourceReference {
	if publication.SourceIssue != "" {
		return sourceReference{issue: publication.SourceIssue}
	}
	return sourceReference{omitted: sourceOmittedBeforeRule}
}

type submissionFile struct {
	digest domain.Digest
	body   []byte
}

type submitApplyRequest struct {
	SubmissionID          string
	ProjectID             domain.ProjectID
	SpecBody              []byte
	SpecDigest            domain.Digest
	PolicyBody            []byte
	PolicyDigest          domain.Digest
	Publication           engine.ProductionPublication
	PublicationDigest     domain.Digest
	PublicationBodyDigest domain.Digest
	WorkUnitDigest        domain.Digest
	Keys                  []domain.PolicyKey
	WorkUnit              *domain.WorkUnitDeclarationInput
	ResolvedPolicy        domain.ResolvedPolicy
	ImplementationRunID   domain.RunID
	SpecificationRunID    domain.RunID
	CampaignID            domain.CampaignID
	CompositionDigest     domain.Digest
	TaskLines             []domain.TaskLineChoice      `json:",omitempty"`
	Attachments           []signet.TaskAttachmentInput `json:",omitempty"`
	ReplaceTaskID         domain.TaskID                `json:",omitempty"`
}

func readSubmissionFile(path string) (submissionFile, error) {
	f, err := os.Open(path) //nolint:gosec // G304: operator-supplied submission path is this command's whole purpose; bytes are hashed, size-capped, and registered by digest
	if err != nil {
		return submissionFile{}, err
	}
	defer func() { _ = f.Close() }()
	body, err := io.ReadAll(io.LimitReader(f, maxSubmissionFileBytes+1))
	if err != nil {
		return submissionFile{}, err
	}
	if len(body) > maxSubmissionFileBytes {
		return submissionFile{}, fmt.Errorf("%s exceeds the %d-byte submission cap", path, maxSubmissionFileBytes)
	}
	if len(body) == 0 {
		return submissionFile{}, fmt.Errorf("%s is empty", path)
	}
	return submissionBytes(body), nil
}

func submissionBytes(body []byte) submissionFile {
	sum := sha256.Sum256(body)
	return submissionFile{
		digest: domain.Digest(contentaddr.Format(sum[:])),
		body:   body,
	}
}

func runSubmitCommand(ctx context.Context, cfg submitCommandConfig) (submitResult, error) {
	if cfg.RequireComposition && cfg.CompositionPath == "" && cfg.DBPath != "" {
		cfg.CompositionPath = filepath.Join(filepath.Dir(cfg.DBPath), deputyCompositionManifestName)
	}
	lines, err := domain.CanonicalTaskLineChoices(cfg.TaskLines)
	if err != nil {
		return submitResult{}, fmt.Errorf("submit: --task-line: %w", err)
	}
	cfg.TaskLines = lines
	cfg, err = prepareSubmission(cfg)
	if err != nil {
		return submitResult{}, err
	}
	switch {
	case cfg.DBPath == "":
		return submitResult{}, errors.New("submit: -db is required")
	case cfg.TaskPath == "":
		return submitResult{}, errors.New("submit: --task is required")
	case cfg.PolicyPath == "":
		return submitResult{}, errors.New("submit: --policy is required")
	case cfg.PublicationPath == "":
		return submitResult{}, errors.New("submit: --publication is required")
	case cfg.RequireComposition && cfg.CompositionPath == "":
		return submitResult{}, errors.New("submit: --composition-manifest is required")
	case cfg.ProjectID == "":
		return submitResult{}, errors.New("submit: --project is required")
	}

	spec, err := cfg.input("task", cfg.TaskPath)
	if err != nil {
		return submitResult{}, fmt.Errorf("submit: read specification: %w", err)
	}
	policyFile, err := cfg.input("policy", cfg.PolicyPath)
	if err != nil {
		return submitResult{}, fmt.Errorf("submit: read policy: %w", err)
	}
	publicationFile, err := cfg.input("publication", cfg.PublicationPath)
	if err != nil {
		return submitResult{}, fmt.Errorf("submit: read publication metadata: %w", err)
	}
	if err := strictjson.RejectDuplicateJSONKeys(publicationFile.body); err != nil {
		return submitResult{}, fmt.Errorf("submit: decode publication metadata: %w", err)
	}
	var publication engine.ProductionPublication
	if err := strictjson.Decode(
		publicationFile.body, &publication, strictjson.TolerateInvalidUTF8, strictjson.Limit(maxSubmissionFileBytes),
	); err != nil {
		if errors.Is(err, strictjson.ErrTrailingData) {
			return submitResult{}, errors.New("submit: decode publication metadata: trailing JSON value")
		}
		return submitResult{}, fmt.Errorf("submit: decode publication metadata: %w", err)
	}
	if err := publication.Validate(); err != nil {
		return submitResult{}, fmt.Errorf("submit: decode publication metadata: %w", err)
	}
	if _, err := submittedSourceReference(spec.body, publication); err != nil {
		if _, retainedErr := matchingRetainedSubmission(cfg); retainedErr != nil {
			return submitResult{}, fmt.Errorf("submit: %w", err)
		}
	}
	publicationBody, err := json.Marshal(publication)
	if err != nil {
		return submitResult{}, fmt.Errorf("submit: encode publication metadata: %w", err)
	}
	publicationFile = submissionBytes(publicationBody)
	publicationDigest := publicationFile.digest

	if err := strictjson.RejectDuplicateJSONKeys(policyFile.body); err != nil {
		return submitResult{}, fmt.Errorf("submit: decode resolved policy keys: %w", err)
	}
	var keys []domain.PolicyKey
	if err := strictjson.Decode(
		policyFile.body, &keys, strictjson.TolerateInvalidUTF8, strictjson.Limit(maxSubmissionFileBytes),
	); err != nil {
		if errors.Is(err, strictjson.ErrTrailingData) {
			return submitResult{}, errors.New("submit: decode resolved policy keys: trailing JSON value")
		}
		return submitResult{}, fmt.Errorf("submit: decode resolved policy keys: %w", err)
	}
	policyDigest, err := (domain.ResolvedPolicy{Keys: keys}).ComputeDigest()
	if err != nil {
		return submitResult{}, fmt.Errorf("submit: digest resolved policy keys: %w", err)
	}

	var (
		workUnit       *domain.WorkUnitDeclarationInput
		workUnitDigest domain.Digest
	)
	if cfg.WorkUnitPath != "" {
		workUnitFile, err := cfg.input("work-unit", cfg.WorkUnitPath)
		if err != nil {
			return submitResult{}, fmt.Errorf("submit: read work-unit declaration: %w", err)
		}
		if err := strictjson.RejectDuplicateJSONKeys(workUnitFile.body); err != nil {
			return submitResult{}, fmt.Errorf("submit: decode work-unit declaration: %w", err)
		}
		var declared submittedWorkUnit
		if err := strictjson.Decode(
			workUnitFile.body, &declared, strictjson.TolerateInvalidUTF8, strictjson.Limit(maxSubmissionFileBytes),
		); err != nil {
			if errors.Is(err, strictjson.ErrTrailingData) {
				return submitResult{}, errors.New("submit: decode work-unit declaration: trailing JSON value")
			}
			return submitResult{}, fmt.Errorf("submit: decode work-unit declaration: %w", err)
		}
		slices.Sort(declared.DependsOnIssues)
		declared.DependsOnIssues = slices.Compact(declared.DependsOnIssues)
		workUnit = &domain.WorkUnitDeclarationInput{
			CompletionCriterion: declared.CompletionCriterion,
			BoundIssue:          declared.BoundIssue,
			DependsOnIssues:     declared.DependsOnIssues,
			DeclaredPaths:       engine.DeclaredPathScope(keys),
			ContractSerialized:  declared.ContractSerialized,
		}
		canonicalBody, err := json.Marshal(declared)
		if err != nil {
			return submitResult{}, fmt.Errorf("submit: encode work-unit declaration: %w", err)
		}
		workUnitDigest = submissionBytes(canonicalBody).digest
	} else {
		if _, retainedErr := matchingRetainedSubmission(cfg); retainedErr != nil {
			return submitResult{}, fmt.Errorf("submit: %w", errWorkUnitRequired)
		}
	}

	implementationRunID := engine.ManualSubmissionRunID(
		"cli:"+cfg.SubmissionID, cfg.ProjectID, spec.digest, policyDigest, publicationFile.digest, workUnitDigest)
	specificationRunID, err := engine.SpecificationRunIDForImplementation(implementationRunID)
	if err != nil {
		return submitResult{}, fmt.Errorf("submit: %w", err)
	}
	campaignID, err := engine.ProductionCampaignIDForImplementation(implementationRunID)
	if err != nil {
		return submitResult{}, fmt.Errorf("submit: %w", err)
	}
	resolvedPolicy, err := domain.NewResolvedPolicy(specificationRunID, keys)
	if err != nil {
		return submitResult{}, fmt.Errorf("submit: validate resolved policy: %w", err)
	}
	if err := engine.SubmittedPathBoundary(resolvedPolicy); err != nil {
		return submitResult{}, fmt.Errorf("submit: %w", err)
	}
	var composition submissionFile
	launchComposition := false
	if cfg.CompositionPath != "" {
		composition, err = cfg.input("composition", cfg.CompositionPath)
		if err != nil {
			return submitResult{}, fmt.Errorf("submit: read composition manifest: %w", err)
		}
		if launchComposition, err = validateSubmissionComposition(composition.body, implementationRunID, compositionIdentity{
			SubmissionID: cfg.SubmissionID,
			SourceDigest: spec.digest, PolicyDigest: policyDigest,
			PublicationDigest: publicationDigest, WorkUnitDigest: workUnitDigest,
			CommitAuthor: publication.CommitAuthor,
		}, cfg.ProjectID, resolvedPolicy); err != nil {
			return submitResult{}, fmt.Errorf("submit: composition manifest: %w", err)
		}
	}
	if err := engine.SubmittedEgressPolicy(resolvedPolicy); err != nil {
		if _, retainedErr := matchingRetainedSubmission(cfg); retainedErr != nil {
			return submitResult{}, fmt.Errorf("submit: %w", err)
		}
	}
	if _, err := runnerio.ResolveLaunchSizes(resolvedPolicy.Keys, runnerio.LaunchBound{}); err != nil {
		return submitResult{}, fmt.Errorf("submit: %w", err)
	}
	policyBody, err := json.Marshal(resolvedPolicy.Keys)
	if err != nil {
		return submitResult{}, fmt.Errorf("submit: encode resolved policy keys: %w", err)
	}
	policy := submissionFile{digest: resolvedPolicy.Digest, body: policyBody}
	if _, err := specify.ParsePolicy(resolvedPolicy); err != nil {
		return submitResult{}, fmt.Errorf("submit: validate specification policy: %w", err)
	}
	if workUnit != nil {
		if _, err := domain.NewWorkUnitDeclaration(*workUnit, implementationRunID, cfg.ProjectID, time.Unix(1, 0)); err != nil {
			return submitResult{}, fmt.Errorf("submit: validate work-unit declaration: %w", err)
		}
	}
	if err := storeAttachmentFiles(cfg.DBPath, cfg.attachmentFiles); err != nil {
		return submitResult{}, fmt.Errorf("submit: store attachment bytes: %w", err)
	}
	retained, err := retainSubmission(cfg)
	if err != nil {
		return submitResult{}, err
	}
	if !reflect.DeepEqual(retained.SavedInputs, cfg.SavedInputs) {
		return runSubmitCommand(ctx, submitCommandConfig{DBPath: cfg.DBPath, RetrySubmissionID: cfg.SubmissionID})
	}
	for _, line := range workflowPolicyFileWarnings(keys) {
		_, _ = fmt.Fprintln(os.Stderr, line)
	}

	req := submitApplyRequest{
		SubmissionID: cfg.SubmissionID, ProjectID: cfg.ProjectID,
		SpecBody: spec.body, SpecDigest: spec.digest, PolicyBody: policy.body,
		PolicyDigest: policy.digest, Publication: publication, PublicationDigest: publicationDigest,
		PublicationBodyDigest: publicationFile.digest, WorkUnitDigest: workUnitDigest,
		Keys: keys, WorkUnit: workUnit, ResolvedPolicy: resolvedPolicy,
		ImplementationRunID: implementationRunID, SpecificationRunID: specificationRunID,
		CampaignID: campaignID, CompositionDigest: composition.digest,
		TaskLines: cfg.TaskLines, Attachments: cfg.Attachments, ReplaceTaskID: cfg.ReplaceTaskID,
	}
	handle, client, err := openCommandStore(ctx, cfg.DBPath, store.Options{}, storeMigrating)
	if err != nil {
		return submitResult{}, fmt.Errorf("submit: open store: %w", err)
	}
	if client != nil {
		defer client.Close()
		var result submitResult
		if err := client.call(ctx, "/submissions", req, &result); err != nil {
			return result, err
		}
		return result, replacementError(result)
	}
	defer func() { _ = handle.Close() }()
	if launchComposition {
		return submitResult{}, fmt.Errorf("submit: composition manifest %s is a deputy launch's, and no deputy serves %s: %w",
			cfg.CompositionPath, cfg.DBPath, domain.ErrParentKeyMismatch)
	}
	blobs, err := signet.NewBlobStore(cfg.DBPath + ".blobs")
	if err != nil {
		return submitResult{}, fmt.Errorf("submit: open blob store: %w", err)
	}
	result, err := applySubmission(ctx, handle.store, blobs, req)
	if err != nil {
		return result, err
	}
	return result, replacementError(result)
}

func workflowPolicyFileWarnings(keys []domain.PolicyKey) []string {
	var warnings []string
	for _, key := range keys {
		if !domain.IsWorkflowPolicyKey(key.Key) {
			continue
		}
		warnings = append(warnings, fmt.Sprintf(
			"freesided: warning: -policy sets %s=%q, but the Workflow settings pane decides that key for new work, so the file's value is ignored; set it in the Workflow pane instead",
			key.Key, key.Value,
		))
	}
	return warnings
}

func replacementError(result submitResult) error {
	if result.ReplacedTask != nil && result.ReplacedTask.Error != "" {
		return errors.New(result.ReplacedTask.Error)
	}
	return nil
}

func applySubmission(ctx context.Context, st *store.Store, blobs *signet.BlobStore, req submitApplyRequest) (submitResult, error) {
	return applyLaunchSubmission(ctx, st, blobs, req, nil, nil)
}

func applyLaunchSubmission(
	ctx context.Context, st *store.Store, blobs *signet.BlobStore, req submitApplyRequest, launch *deputyLaunch,
	gate engine.ProjectReadinessGate,
) (submitResult, error) {
	if err := validateSubmitApply(req); err != nil {
		return submitResult{}, fmt.Errorf("submit: invalid prepared request: %w", err)
	}
	cfg := submitCommandConfig{SubmissionID: req.SubmissionID, ProjectID: req.ProjectID}
	spec := submissionFile{digest: req.SpecDigest, body: req.SpecBody}
	publication := req.Publication
	publicationDigest := req.PublicationDigest
	workUnit := req.WorkUnit
	resolvedPolicy := req.ResolvedPolicy
	publicationFile := submissionFile{digest: req.PublicationBodyDigest}
	workUnitDigest := req.WorkUnitDigest
	policyDigest := resolvedPolicy.Digest
	implementationRunID := req.ImplementationRunID
	specificationRunID := req.SpecificationRunID
	campaignID := req.CampaignID
	composition := submissionFile{digest: req.CompositionDigest}
	reference, sourceErr := submittedSourceReference(spec.body, publication)
	if sourceErr != nil {
		reference = acceptedSourceReference(publication)
	}
	specArtifact, err := engine.SubmissionArtifact(
		domain.ArtifactKindSpecification, spec.digest, domain.EvidenceMediaTextMarkdown, int64(len(spec.body)))
	if err != nil {
		return submitResult{}, fmt.Errorf("submit: %w", err)
	}
	fingerprint, err := json.Marshal(struct {
		Project                                            domain.ProjectID
		Source, Policy, Publication, WorkUnit, Composition domain.Digest
		TaskLines                                          []domain.TaskLineChoice      `json:",omitempty"`
		Attachments                                        []signet.TaskAttachmentInput `json:",omitempty"`
		ReplaceTaskID                                      domain.TaskID                `json:",omitempty"`
	}{
		cfg.ProjectID, spec.digest, policyDigest, publicationFile.digest, workUnitDigest, composition.digest,
		req.TaskLines, req.Attachments, req.ReplaceTaskID,
	})
	if err != nil {
		return submitResult{}, err
	}
	manual := &domain.ManualSubmission{
		Identity: "cli:" + cfg.SubmissionID, ProjectID: cfg.ProjectID, SourceArtifactID: specArtifact.ID,
		SourceDigest: spec.digest, RequestDigest: domain.Digest(contentaddr.Sum(fingerprint)), ImplementationRunID: implementationRunID,
		TaskLines: req.TaskLines,
	}
	egressErr := engine.SubmittedEgressPolicy(resolvedPolicy)
	acceptedManual := false
	if egressErr != nil || sourceErr != nil || workUnit == nil {
		if err := st.Read(ctx, func(tx *store.ReadTx) error {
			original, err := tx.GetManualSubmission(ctx, manual.Identity)
			if errors.Is(err, store.ErrNotFound) {
				return nil
			}
			if err != nil {
				return err
			}
			if !original.SameRequest(*manual) {
				return store.ErrImmutableConflict
			}
			acceptedManual = true
			return nil
		}); err != nil {
			return submitResult{}, fmt.Errorf("submit: inspect saved submission: %w", err)
		}
	}
	if egressErr != nil && !acceptedManual {
		return submitResult{}, fmt.Errorf("submit: %w", egressErr)
	}
	if sourceErr != nil && !acceptedManual {
		return submitResult{}, fmt.Errorf("submit: %w", sourceErr)
	}
	if workUnit == nil && !acceptedManual {
		return submitResult{}, fmt.Errorf("submit: %w", errWorkUnitRequired)
	}
	attachments, err := signet.ResolveTaskAttachments(blobs, req.Attachments)
	if err != nil {
		return submitResult{}, fmt.Errorf("submit: %w", err)
	}
	if _, err := blobs.Put(spec.digest, bytes.NewReader(spec.body)); err != nil {
		return submitResult{}, fmt.Errorf("submit: store specification bytes: %w", err)
	}
	var (
		submitted      engine.SpecificationRun
		policyArtifact domain.Artifact
		replaced       *abandonResult
	)
	lookupComplete := errors.New("submission lookup complete")
	err = st.Write(ctx, func(tx *store.WriteTx) error {
		replaced = nil
		policyArtifact = domain.Artifact{}
		replay := false
		if original, err := tx.GetManualSubmission(ctx, manual.Identity); err == nil {
			if !original.SameRequest(*manual) {
				return store.ErrImmutableConflict
			}
			replay = true
		} else if !errors.Is(err, store.ErrNotFound) {
			return err
		}
		if !replay {
			if err := launch.admit(req.ProjectID, publication.CommitAuthor, composition.digest, resolvedPolicy); err != nil {
				return fmt.Errorf("submit: %w", err)
			}
			if req.ReplaceTaskID != "" {
				var err error
				if replaced, err = abandonReplacedTask(
					ctx, tx, req.ReplaceTaskID, cfg.ProjectID, specArtifact.ID, time.Now().UTC(),
				); err != nil {
					return err
				}
			}
			if err := refuseUnfinishedDuplicate(ctx, &tx.ReadTx, cfg.ProjectID, specArtifact.ID); err != nil {
				return err
			}
		}
		if err := engine.RegisterSubmissionArtifact(ctx, tx, specArtifact); err != nil {
			return err
		}
		policyKeys, err := engine.ResolveRunWorkflowPolicyKeys(
			ctx, &tx.ReadTx, cfg.ProjectID, req.Keys, specificationRunID,
		)
		if err != nil {
			return fmt.Errorf("resolve workflow policy: %w", err)
		}
		storedPolicy, err := domain.NewResolvedPolicy(specificationRunID, policyKeys)
		if err != nil {
			return fmt.Errorf("resolve stored policy: %w", err)
		}
		policyBytes, err := json.Marshal(storedPolicy.Keys)
		if err != nil {
			return fmt.Errorf("encode stored policy: %w", err)
		}
		if _, err := blobs.Put(storedPolicy.Digest, bytes.NewReader(policyBytes)); err != nil {
			return fmt.Errorf("store policy bytes: %w", err)
		}
		policyArtifact, err = engine.SubmissionArtifact(
			domain.ArtifactKindPolicy, storedPolicy.Digest, domain.EvidenceMediaApplicationJSON, int64(len(policyBytes)),
		)
		if err != nil {
			return err
		}
		if err := engine.RegisterSubmissionArtifact(ctx, tx, policyArtifact); err != nil {
			return err
		}
		var submitErr error
		submitted, submitErr = engine.SubmitSpecificationRunTx(ctx, tx, engine.SpecificationRunSpec{
			ManualSubmission:   manual,
			SpecificationRunID: specificationRunID, ImplementationRunID: implementationRunID,
			ProjectID: cfg.ProjectID, SourceArtifactID: specArtifact.ID, SourceBytes: spec.body,
			PolicyArtifactID: policyArtifact.ID, ResolvedPolicy: storedPolicy, Publication: publication,
			PublicationDigest: publicationDigest,
			WorkUnit:          workUnit, CampaignID: campaignID, AttemptNumber: 1,
		}, gate)
		if submitErr == nil && replay {
			return lookupComplete
		}
		if submitErr != nil {
			return submitErr
		}
		if err := recordSubmittedTaskLines(ctx, tx, submitted.Run.TaskID, req.TaskLines, "cli:"+cfg.SubmissionID); err != nil {
			return err
		}
		if err := tx.PutTaskAttachments(ctx, submitted.Run.TaskID, attachments); err != nil {
			return fmt.Errorf("record task attachments: %w", err)
		}
		return nil
	})
	if err != nil && !errors.Is(err, lookupComplete) {
		return submitResult{}, fmt.Errorf("submit: %w", err)
	}
	result := submitResult{
		SubmissionID: cfg.SubmissionID, TaskID: submitted.Run.TaskID,
		RunID: submitted.ImplementationRunID, SpecificationRunID: submitted.Run.ID,
		ProjectID:                     submitted.Run.ProjectID,
		InvocationID:                  submitted.ImplementationInvocationID,
		StageID:                       submitted.ImplementationStageID,
		ImplementationRunID:           submitted.ImplementationRunID,
		ImplementationInvocationID:    submitted.ImplementationInvocationID,
		ImplementationStageID:         submitted.ImplementationStageID,
		SpecificationInvocationID:     submitted.SpecificationInvocationID,
		SpecificationStageID:          submitted.SpecificationStageID,
		SourceDigest:                  spec.digest,
		SpecificationPolicyDigest:     submitted.Run.PolicyDigest,
		SourceArtifactID:              specArtifact.ID,
		SpecificationPolicyArtifactID: policyArtifact.ID,
		PublicationDigest:             publicationDigest,
		CompositionDigest:             composition.digest,
		CampaignID:                    submitted.Run.CampaignID,
		AttemptNumber:                 submitted.Run.AttemptNumber,
		SourceIssue:                   reference.issue,
		SourceReferenceOmitted:        reference.omitted,
	}
	if workUnit != nil {
		result.WorkUnitID = domain.WorkUnitIDForRun(submitted.ImplementationRunID)
	}
	if req.ReplaceTaskID != "" {
		if replaced == nil {
			if replaced, err = replayedReplacement(ctx, st, req.ReplaceTaskID); err != nil {
				return submitResult{}, fmt.Errorf("submit: replaced task %s: %w", req.ReplaceTaskID, err)
			}
		}
		if replaced.Episode == 0 {
			replaced.CleanupComplete = true
		} else {
			_ = finishAbandonedEpisode(ctx, st, replaced)
		}
		result.ReplacedTask = replaced
	}
	return result, nil
}

var errReplaceRefused = errors.New("replace refused")

func abandonReplacedTask(
	ctx context.Context, tx *store.WriteTx, taskID domain.TaskID, project domain.ProjectID, source domain.ArtifactID,
	now time.Time,
) (*abandonResult, error) {
	snapshot, err := tx.GetTaskSnapshot(ctx, taskID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, fmt.Errorf("%w: task %s does not exist", errReplaceRefused, taskID)
	}
	if err != nil {
		return nil, err
	}
	task := snapshot.Value
	switch {
	case task.ProjectID != project:
		return nil, fmt.Errorf("%w: task %s is in project %s, not %s", errReplaceRefused, taskID, task.ProjectID, project)
	case task.Source == nil || task.Source.WorkItemArtifactID != source:
		return nil, fmt.Errorf("%w: task %s does not hold this submission's source", errReplaceRefused, taskID)
	}
	if lifecycle := task.DisplayLifecycle(nil); lifecycle != nil {
		return nil, fmt.Errorf("%w: task %s is %s; submit without --replace under a new submission id",
			errReplaceRefused, taskID, *lifecycle)
	}
	result := &abandonResult{TaskID: taskID, RetiredItems: []domain.ItemID{}}
	start, items, err := replacedTaskOpenItems(ctx, &tx.ReadTx, task)
	if err != nil {
		return nil, err
	}
	if start == nil || len(items) == 0 {
		return nil, fmt.Errorf("%w: task %s has no execution failure open; abandon it with `freesided abandon` first if it should stop",
			errReplaceRefused, taskID)
	}
	open := make([]string, 0, len(items))
	onlyFailures := true
	for _, item := range items {
		open = append(open, fmt.Sprintf("%s (%s)", item.ID, item.Type))
		onlyFailures = onlyFailures && item.Type == domain.AttentionExecutionFailure
	}
	if !onlyFailures {
		return nil, fmt.Errorf("%w: task %s has items open other than execution failures: %s",
			errReplaceRefused, taskID, strings.Join(open, ", "))
	}
	result.Episode = start.Ordinal
	if result.Released, err = tx.AbandonTask(ctx, taskID, now); err != nil {
		return nil, err
	}
	return result, nil
}

func replacedTaskOpenItems(
	ctx context.Context, tx *store.ReadTx, task domain.Task,
) (*domain.TaskLifecycleFact, []domain.AttentionItem, error) {
	start := task.CurrentStart()
	if start == nil {
		return nil, nil, nil
	}
	items, err := engine.OpenTaskWorkflowItems(ctx, tx, task.ID, start.Ordinal)
	return start, items, err
}

func replayedReplacement(ctx context.Context, st *store.Store, taskID domain.TaskID) (*abandonResult, error) {
	result := &abandonResult{TaskID: taskID, RetiredItems: []domain.ItemID{}}
	err := st.Read(ctx, func(tx *store.ReadTx) error {
		task, err := tx.GetTask(ctx, taskID)
		if err != nil {
			return err
		}
		lifecycle, start := task.DisplayLifecycle(nil), task.CurrentStart()
		if lifecycle != nil && *lifecycle == domain.TaskAbandoned && start != nil {
			result.Episode = start.Ordinal
		}
		return nil
	})
	return result, err
}

func recordSubmittedTaskLines(
	ctx context.Context, tx *store.WriteTx, taskID domain.TaskID, lines []domain.TaskLineChoice, setBy string,
) error {
	if len(lines) == 0 {
		return nil
	}
	task, err := tx.GetTask(ctx, taskID)
	if err != nil {
		return err
	}
	for _, line := range lines {
		if _, err := tx.AppendTaskLine(ctx, domain.TaskLineInput{
			TaskID: taskID, Role: line.Role, Agent: line.Agent, Selection: line.Selection,
			Source: domain.TaskLineSourceCLISubmit, SetBy: setBy,
		}, task.CreatedAt); err != nil {
			return fmt.Errorf("record task line: %w", err)
		}
	}
	return nil
}

func validateSubmitApply(req submitApplyRequest) error {
	lines, err := domain.CanonicalTaskLineChoices(req.TaskLines)
	if err != nil {
		return err
	}
	if !slices.EqualFunc(lines, req.TaskLines, domain.TaskLineChoice.Same) {
		return errors.New("task lines are not in canonical role order")
	}
	if err := signet.CheckTaskAttachmentInputs(req.Attachments); err != nil {
		return err
	}
	if len(req.SpecBody) == 0 || len(req.SpecBody) > maxSubmissionFileBytes ||
		len(req.PolicyBody) == 0 || len(req.PolicyBody) > maxSubmissionFileBytes ||
		submissionBytes(req.SpecBody).digest != req.SpecDigest ||
		submissionBytes(req.PolicyBody).digest != req.PolicyDigest {
		return errors.New("input bytes do not match their digests or size limits")
	}
	if err := req.Publication.Validate(); err != nil {
		return err
	}
	publicationBody, err := json.Marshal(req.Publication)
	if err != nil {
		return err
	}
	if submissionBytes(publicationBody).digest != req.PublicationBodyDigest {
		return errors.New("publication digest does not match its body")
	}
	policy, err := domain.NewResolvedPolicy(req.SpecificationRunID, req.Keys)
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(policy, req.ResolvedPolicy) || req.PolicyDigest != policy.Digest {
		return errors.New("resolved policy does not match its keys and digest")
	}
	if err := engine.SubmittedPathBoundary(policy); err != nil {
		return err
	}
	wantSpec, err := engine.SpecificationRunIDForImplementation(req.ImplementationRunID)
	if err != nil || wantSpec != req.SpecificationRunID {
		return errors.New("specification run identity mismatch")
	}
	wantCampaign, err := engine.ProductionCampaignIDForImplementation(req.ImplementationRunID)
	if err != nil || wantCampaign != req.CampaignID {
		return errors.New("campaign identity mismatch")
	}
	if req.WorkUnit == nil {
		if req.WorkUnitDigest != "" {
			return errors.New("work-unit digest without declaration")
		}
	} else {
		declared := submittedWorkUnit{
			CompletionCriterion: req.WorkUnit.CompletionCriterion, BoundIssue: req.WorkUnit.BoundIssue,
			DependsOnIssues: req.WorkUnit.DependsOnIssues, ContractSerialized: req.WorkUnit.ContractSerialized,
		}
		body, err := json.Marshal(declared)
		if err != nil {
			return err
		}
		if submissionBytes(body).digest != req.WorkUnitDigest ||
			!slices.Equal(req.WorkUnit.DeclaredPaths, engine.DeclaredPathScope(req.Keys)) {
			return errors.New("work-unit declaration does not match its digest or policy paths")
		}
	}
	if req.SubmissionID == "" || req.PublicationDigest != req.PublicationBodyDigest ||
		engine.ManualSubmissionRunID("cli:"+req.SubmissionID, req.ProjectID, req.SpecDigest, policy.Digest, req.PublicationBodyDigest, req.WorkUnitDigest) != req.ImplementationRunID {
		return errors.New("manual submission identity mismatch")
	}
	return nil
}

func validateSubmissionComposition(
	body []byte, runID domain.RunID, identity compositionIdentity,
	project domain.ProjectID, policy domain.ResolvedPolicy,
) (launch bool, err error) {
	if err := strictjson.RejectDuplicateJSONKeys(body); err != nil {
		return false, err
	}
	var manifest compositionManifest
	if err := strictjson.Decode(
		body, &manifest, strictjson.RejectInvalidUTF8, strictjson.Limit(maxSubmissionFileBytes),
	); err != nil {
		return false, err
	}
	launch = manifest.Identity == (compositionIdentity{})
	if manifest.Version != compositionManifestVersion || manifest.Status != compositionPassed {
		return false, fmt.Errorf("manifest is not a passing %s composition: %w", compositionManifestVersion, domain.ErrParentKeyMismatch)
	}
	if launch {
		return true, validateLaunchComposition(manifest, identity, project, policy)
	}
	wantInvocation := domain.InvocationID("inv-implement-" + string(runID))
	if manifest.Identity.SubmissionID != identity.SubmissionID ||
		manifest.Identity.SourceDigest != identity.SourceDigest ||
		manifest.Identity.PolicyDigest != identity.PolicyDigest ||
		manifest.Identity.PublicationDigest != identity.PublicationDigest ||
		manifest.Identity.WorkUnitDigest != identity.WorkUnitDigest ||
		manifest.Identity.ImplementationRunID != runID ||
		manifest.Identity.ImplementationInvocationID != wantInvocation {
		return false, fmt.Errorf("passing manifest does not bind the submitted inputs, run %q, and invocation %q: %w",
			runID, wantInvocation, domain.ErrParentKeyMismatch)
	}
	return false, nil
}

func refuseUnfinishedDuplicate(
	ctx context.Context, tx *store.ReadTx, project domain.ProjectID, source domain.ArtifactID,
) error {
	tasks, err := tx.ListTasks(ctx)
	if err != nil {
		return err
	}
	for _, row := range tasks {
		task := row.Value
		if task.ProjectID != project || task.Source == nil || task.Source.WorkItemArtifactID != source ||
			task.DisplayLifecycle(nil) != nil {
			continue
		}
		_, items, err := replacedTaskOpenItems(ctx, tx, task)
		if err != nil {
			return err
		}
		replaceable := len(items) != 0 && !slices.ContainsFunc(items, func(item domain.AttentionItem) bool {
			return item.Type != domain.AttentionExecutionFailure
		})
		return duplicateSourceError{task: task.ID, replaceable: replaceable}
	}
	return nil
}

type duplicateSourceError struct {
	task        domain.TaskID
	replaceable bool
}

func (e duplicateSourceError) Error() string {
	if e.replaceable {
		return fmt.Sprintf("%s: task %s already holds this source and has only execution failures open; "+
			"replace it with `freesided submit --replace %s`, reattempt it with `freesided reattempt`, "+
			"or redeliver its own submission with --retry-submission-id", errDuplicateSource, e.task, e.task)
	}
	return fmt.Sprintf("%s: task %s already holds this source and is not finished; "+
		"reattempt it with `freesided reattempt`, abandon it with `freesided abandon`, "+
		"or redeliver its own submission with --retry-submission-id", errDuplicateSource, e.task)
}

func (e duplicateSourceError) Unwrap() error { return errDuplicateSource }

func validateLaunchComposition(
	manifest compositionManifest, identity compositionIdentity,
	project domain.ProjectID, policy domain.ResolvedPolicy,
) error {
	if manifest.SettingsDigest == "" || manifest.Project == "" || manifest.PublicationAuthor == nil {
		return fmt.Errorf("passing manifest binds no submission and no launch: %w", domain.ErrParentKeyMismatch)
	}
	if project != manifest.Project {
		return fmt.Errorf("project %s is not the run's project %s: %w", project, manifest.Project, domain.ErrParentKeyMismatch)
	}
	if identity.CommitAuthor != *manifest.PublicationAuthor {
		return fmt.Errorf("publication commit_author %s[bot] (%d) is not the run's App bot %s[bot] (%d): %w",
			identity.CommitAuthor.AppSlug, identity.CommitAuthor.BotUserID,
			manifest.PublicationAuthor.AppSlug, manifest.PublicationAuthor.BotUserID, domain.ErrParentKeyMismatch)
	}
	if _, err := admissionauth.ResolvedPathAllowlist(policy, policy.Digest, manifest.AllowedPaths); err != nil {
		return fmt.Errorf("paths policy against the run's allowed paths: %w", err)
	}
	return nil
}

type deputyLaunch struct {
	ManifestDigest domain.Digest
	Manifest       compositionManifest
}

func (l *deputyLaunch) admit(
	project domain.ProjectID, author engine.ProductionCommitAuthor, composition domain.Digest, policy domain.ResolvedPolicy,
) error {
	switch {
	case l == nil:
		return nil
	case l.ManifestDigest == "":
		return fmt.Errorf("this deputy's start-up check failed, so it accepts no new work: %w", domain.ErrParentKeyMismatch)
	case composition != l.ManifestDigest:
		return fmt.Errorf("new work must bind this deputy's launch manifest %s (submit --require-composition): %w",
			l.ManifestDigest, domain.ErrParentKeyMismatch)
	}
	if err := validateLaunchComposition(l.Manifest, compositionIdentity{CommitAuthor: author}, project, policy); err != nil {
		return fmt.Errorf("composition manifest: %w", err)
	}
	return nil
}

func (l *deputyLaunch) gateManualInitiator(
	lookup func(domain.ProjectID) (engine.ManualInitiator, bool), logger *slog.Logger,
) func(domain.ProjectID) (engine.ManualInitiator, bool) {
	if l == nil {
		return lookup
	}
	return func(project domain.ProjectID) (engine.ManualInitiator, bool) {
		initiator, ok := lookup(project)
		if !ok {
			return engine.ManualInitiator{}, false
		}
		policy, err := domain.NewResolvedPolicy("deputy-launch-admission", initiator.PolicyKeys)
		if err == nil {
			err = l.admit(project, initiator.CommitAuthor, l.ManifestDigest, policy)
		}
		if err != nil {
			if logger != nil {
				logger.Warn("paired-client submission refused by the deputy launch", "project", project, "error", err)
			}
			return engine.ManualInitiator{}, false
		}
		return initiator, true
	}
}
