package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/gitrun"
	"github.com/freeside-ai/freeside/daemon/internal/inference"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
)

const productionAuthoringCheckpointKind = "production_authoring_checkpoint"

const productionAuthoringCheckpointVersion = "1"

const maxAuthorOutcomeInputBytes = 16 << 10

type productionAuthoringCheckpoint struct {
	Version        string        `json:"version"`
	RunID          domain.RunID  `json:"run_id"`
	HeadSHA        string        `json:"head_sha"`
	BaseSHA        string        `json:"base_sha"`
	ArtifactDigest domain.Digest `json:"artifact_digest,omitempty"`
	Fallback       bool          `json:"fallback"`
	Reason         string        `json:"reason,omitempty"`
}

func productionAuthoringCheckpointKey(runID domain.RunID, headSHA, baseSHA string) string {
	return "production-authoring/" + string(runID) + "/" + headSHA + "/" + baseSHA
}

func (w *productionPublicationWorkflow) reconcilePublicationAuthoring(
	ctx context.Context,
	task productionPublicationTask,
	binding productionBinding,
	checkpoint productionVerificationCheckpoint,
	reviewInstructions exec.ReviewInstructionBinding,
	checkoutDir string,
	report []byte,
) error {
	if !authoredPublicationRecipe(task.Publication.Recipe) {
		return nil
	}
	key := productionAuthoringCheckpointKey(task.RunID, task.HeadSHA, binding.admission.Base.BaseSHA)
	base := productionAuthoringCheckpoint{
		Version: productionAuthoringCheckpointVersion, RunID: task.RunID,
		HeadSHA: task.HeadSHA, BaseSHA: binding.admission.Base.BaseSHA,
	}
	if _, found, err := w.loadAuthoringCheckpoint(ctx, key, base); err != nil {
		return err
	} else if found {
		return nil
	}
	if w.inference == nil || !w.inference.SupportsSite(inference.PublicationAuthorExplainSiteID) {
		return w.recordAuthoringFallback(ctx, key, base, "publication author site unavailable")
	}
	input, err := w.buildPublicationAuthorInput(ctx, task, binding, checkpoint, reviewInstructions, checkoutDir, report)
	if err != nil {
		if errors.Is(err, errSourceIssueCheckpoint) {
			return err
		}
		return w.recordAuthoringFallback(ctx, key, base, "resolve author input failed")
	}
	if err := w.claimProviderDispatch(ctx, task.RunID); err != nil {
		return err
	}
	authored, err := w.inference.AuthorPublication(ctx, input)
	if err != nil {
		return w.recordAuthoringFallback(ctx, key, base, "author call failed")
	}
	if authored.Fallback {
		reason := authored.InputRefusalReason
		if reason == "" {
			reason = authored.OutputRefusalReason
		}
		if reason == "" {
			reason = "author returned a fallback"
		}
		return w.recordAuthoringFallback(ctx, key, base, reason)
	}
	artifact, err := domain.NewPublicationAuthoring(domain.PublicationAuthoringInput{
		RunID: task.RunID, Title: authored.Title, Body: authored.Body,
		ReviewerNotes: authored.ReviewerNotes, EvidenceRefs: authored.EvidenceRefs,
		OutcomeSummary: authored.OutcomeSummary,
		Producer: domain.PublicationProducer{
			Site:        inference.PublicationAuthorExplainSiteID,
			Producer:    authored.Producer,
			InputDigest: domain.Digest(authored.InputDigest),
		},
		SensitivityClass: authored.TargetClass,
		CreatedAt:        w.attentionCreatedAt(),
	})
	if err != nil {
		return w.recordAuthoringFallback(ctx, key, base, "build authored artifact failed")
	}
	if err := screenAuthoredText(artifact); err != nil {
		return w.recordAuthoringFallback(ctx, key, base, "authored artifact screen failed: "+err.Error())
	}
	if !validAuthoredPublicationTitle(artifact.Title) {
		return w.recordAuthoringFallback(ctx, key, base, "authored title is not one non-empty trimmed line")
	}
	success := base
	success.ArtifactDigest = artifact.Digest
	return w.storeAuthoredArtifact(ctx, key, success, artifact)
}

const (
	authorInputStageVisibility      = "read target visibility"
	authorInputStageInstructions    = "read instruction snapshot"
	authorInputStageDiff            = "render candidate diff"
	authorInputStageReviewOutcome   = "summarize review outcome"
	authorInputStageSourceIssue     = "read source issue"
	authorInputStageSourceIssueText = "read source issue text"
)

type authorInputError struct {
	stage string
	err   error
}

func authorInputFailure(stage string, err error) error {
	return &authorInputError{stage: stage, err: err}
}

func (e *authorInputError) Error() string { return e.stage + ": " + e.err.Error() }

func (e *authorInputError) Unwrap() error { return e.err }

func (w *productionPublicationWorkflow) buildPublicationAuthorInput(
	ctx context.Context,
	task productionPublicationTask,
	binding productionBinding,
	checkpoint productionVerificationCheckpoint,
	reviewInstructions exec.ReviewInstructionBinding,
	checkoutDir string,
	report []byte,
) (inference.PublicationAuthorInput, error) {
	class, err := w.publisher.RepositoryClass(ctx, publish.Candidate{Repo: binding.admission.Base.Repo})
	if err != nil {
		return inference.PublicationAuthorInput{}, authorInputFailure(authorInputStageVisibility, err)
	}
	recipes, err := w.recipes(ctx, task.RunID, binding.checksOnly())
	if err != nil {
		return inference.PublicationAuthorInput{}, err
	}
	visibility := repositoryVisibilityForClass(class)

	instructions, err := w.readArtifactText(reviewInstructions.ResultDigest)
	if err != nil {
		return inference.PublicationAuthorInput{}, authorInputFailure(authorInputStageInstructions, err)
	}
	diff, err := authoredCandidateDiff(ctx, w.workDir, checkoutDir, binding.admission.Base.BaseSHA, task.HeadSHA)
	if err != nil {
		return inference.PublicationAuthorInput{}, authorInputFailure(authorInputStageDiff, err)
	}

	reviewOutcome, err := w.authoredReviewOutcome(ctx, task.RunID)
	if err != nil {
		return inference.PublicationAuthorInput{}, authorInputFailure(authorInputStageReviewOutcome, err)
	}

	sourceIssueRef, sourceIssueNumber, sameRepo, err := w.authorSourceIssue(ctx, task, binding)
	if err != nil {
		return inference.PublicationAuthorInput{}, authorInputFailure(authorInputStageSourceIssue, err)
	}
	var issueText publish.IssueText
	if sameRepo {
		issueText, err = w.publicationSourceIssueText(ctx, task, binding, sourceIssueNumber)
		if err != nil {
			return inference.PublicationAuthorInput{}, authorInputFailure(authorInputStageSourceIssueText, err)
		}
	}

	baseSHA := binding.admission.Base.BaseSHA
	return inference.PublicationAuthorInput{
		Project:     string(task.ProjectID),
		RootLineage: string(task.RunID),

		TargetRepository: binding.admission.Base.Repo,
		TargetVisibility: visibility,

		SourceIssueRef:   sourceIssueRef,
		SourceIssueTitle: issueText.Title,
		SourceIssueBody:  issueText.Body,
		SourceVisibility: visibility,

		Diff:                diff,
		VerificationOutcome: boundValidText(string(report), maxAuthorOutcomeInputBytes),
		ReviewOutcome:       reviewOutcome,

		PRTemplate:          trustedControlFile(readPRTemplate(ctx, w.workDir, checkoutDir, baseSHA), baseSHA),
		InstructionSnapshot: trustedControlFile(instructions, baseSHA),

		Evidence:        checkpoint.Artifacts,
		ApprovedRecipes: recipes,
	}, nil
}

func (w *productionPublicationWorkflow) authorSourceIssue(
	ctx context.Context, task productionPublicationTask, binding productionBinding,
) (ref string, number int, sameRepo bool, err error) {
	var source *domain.SpecificationSource
	if err := w.store.Read(ctx, func(tx *store.ReadTx) error {
		fetched, err := tx.GetTask(ctx, binding.run.TaskID)
		if err != nil {
			return err
		}
		source = fetched.Source
		return nil
	}); err != nil {
		return "", 0, false, err
	}
	if source != nil && source.Kind == domain.SpecificationSourceIssueSubject && source.IssueSubject != nil {
		subject := source.IssueSubject
		if subject.RepositoryID == binding.admission.Base.RepositoryID {
			return fmt.Sprintf("https://github.com/%s/issues/%d", binding.admission.Base.Repo, subject.IssueNumber),
				subject.IssueNumber, true, nil
		}
		return fmt.Sprintf("https://github.com/%s/issues/%d", subject.Repo, subject.IssueNumber), 0, false, nil
	}
	ownerRepo, number, ok := parseSourceIssueURL(task.Publication.SourceIssue)
	if ok && ownerRepo == binding.admission.Base.Repo {
		return task.Publication.SourceIssue, number, true, nil
	}
	return task.Publication.SourceIssue, 0, false, nil
}

func (w *productionPublicationWorkflow) authoredReviewOutcome(
	ctx context.Context, runID domain.RunID,
) (string, error) {
	record, _, err := w.latestReviewState(ctx, runID)
	if err != nil {
		return "", err
	}
	if record == nil {
		return "The routed review returned a clean pass.", nil
	}
	return fmt.Sprintf(
		"Round %d %s review by %s/%s completed at %s.",
		record.Round, record.Outcome, record.Provider(), record.ModelConfiguration(),
		record.CompletedAt.UTC().Format(time.RFC3339),
	), nil
}

func (w *productionPublicationWorkflow) publicationTitleBody(
	ctx context.Context,
	task productionPublicationTask,
	binding productionBinding,
	checkpoint productionVerificationCheckpoint,
) (string, string, error) {
	renderV1 := func() (string, string, error) {
		return publicationMetadata(task.Publication, task.ProducingInvocationID, checkpoint.Imported.Claims)
	}
	if !authoredPublicationRecipe(task.Publication.Recipe) {
		return renderV1()
	}
	key := productionAuthoringCheckpointKey(task.RunID, task.HeadSHA, binding.admission.Base.BaseSHA)
	want := productionAuthoringCheckpoint{
		Version: productionAuthoringCheckpointVersion, RunID: task.RunID,
		HeadSHA: task.HeadSHA, BaseSHA: binding.admission.Base.BaseSHA,
	}
	authoring, found, err := w.loadAuthoringCheckpoint(ctx, key, want)
	if err != nil || !found || authoring.Fallback || authoring.ArtifactDigest == "" {
		return renderV1()
	}
	if title, body, ok := w.renderStoredAuthoring(ctx, task, binding, authoring.ArtifactDigest); ok {
		return title, body, nil
	}
	return renderV1()
}

func (w *productionPublicationWorkflow) renderStoredAuthoring(
	ctx context.Context,
	task productionPublicationTask,
	binding productionBinding,
	digest domain.Digest,
) (string, string, bool) {
	var artifact domain.PublicationAuthoring
	if err := w.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		artifact, err = tx.GetPublicationAuthoring(ctx, digest)
		return err
	}); err != nil {
		return "", "", false
	}
	if artifact.RunID != task.RunID {
		return "", "", false
	}
	if screenAuthoredText(artifact) != nil || !validAuthoredPublicationTitle(artifact.Title) {
		return "", "", false
	}
	class, err := w.publisher.RepositoryClass(ctx, publish.Candidate{Repo: binding.admission.Base.Repo})
	if err != nil {
		if artifact.SensitivityClass != domain.SensitivityNormal {
			return "", "", false
		}
		class = artifact.SensitivityClass
	}
	if artifact.SensitivityClass.MoreRestrictiveThan(class) {
		return "", "", false
	}
	title, body := renderAuthoredPublication(task.Publication.Recipe, artifact)
	if err := publish.ValidateCandidateBody(body); err != nil {
		return "", "", false
	}
	return title, body, true
}

func (w *productionPublicationWorkflow) loadAuthoringCheckpoint(
	ctx context.Context, key string, want productionAuthoringCheckpoint,
) (productionAuthoringCheckpoint, bool, error) {
	var checkpoint productionAuthoringCheckpoint
	var found bool
	err := w.store.Read(ctx, func(tx *store.ReadTx) error {
		entry, err := tx.GetInbox(ctx, key)
		if errors.Is(err, store.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		if entry.Kind != productionAuthoringCheckpointKind {
			return fmt.Errorf("authoring checkpoint kind %q: %w", entry.Kind, domain.ErrParentKeyMismatch)
		}
		if err := strictjson.Decode(
			entry.Payload, &checkpoint, strictjson.TolerateInvalidUTF8, strictjson.NoLimit,
		); err != nil {
			return fmt.Errorf("decode authoring checkpoint: %w", errors.Join(err, domain.ErrParentKeyMismatch))
		}
		if err := validateAuthoringCheckpoint(checkpoint, want); err != nil {
			return err
		}
		found = true
		return nil
	})
	if err != nil {
		return productionAuthoringCheckpoint{}, false, err
	}
	return checkpoint, found, nil
}

func validateAuthoringCheckpoint(got, want productionAuthoringCheckpoint) error {
	switch {
	case got.Version != productionAuthoringCheckpointVersion:
		return fmt.Errorf("authoring checkpoint version %q: %w", got.Version, domain.ErrParentKeyMismatch)
	case got.RunID != want.RunID:
		return fmt.Errorf("authoring checkpoint run %q: %w", got.RunID, domain.ErrParentKeyMismatch)
	case got.HeadSHA != want.HeadSHA:
		return fmt.Errorf("authoring checkpoint head %q: %w", got.HeadSHA, domain.ErrParentKeyMismatch)
	case got.BaseSHA != want.BaseSHA:
		return fmt.Errorf("authoring checkpoint base %q: %w", got.BaseSHA, domain.ErrParentKeyMismatch)
	case got.Fallback != (got.ArtifactDigest == ""):
		return fmt.Errorf("authoring checkpoint fallback/artifact state inconsistent: %w",
			domain.ErrParentKeyMismatch)
	}
	return nil
}

func (w *productionPublicationWorkflow) recordAuthoringFallback(
	ctx context.Context, key string, checkpoint productionAuthoringCheckpoint, reason string,
) error {
	checkpoint.Fallback = true
	checkpoint.Reason = reason
	return w.putAuthoringCheckpoint(ctx, key, checkpoint)
}

func (w *productionPublicationWorkflow) storeAuthoredArtifact(
	ctx context.Context, key string, checkpoint productionAuthoringCheckpoint, artifact domain.PublicationAuthoring,
) error {
	payload, err := json.Marshal(checkpoint)
	if err != nil {
		return err
	}
	return w.store.Write(ctx, func(tx *store.WriteTx) error {
		if err := tx.PutPublicationAuthoring(ctx, artifact); err != nil {
			return err
		}
		return recordAuthoringInbox(ctx, tx, key, payload)
	})
}

func (w *productionPublicationWorkflow) putAuthoringCheckpoint(
	ctx context.Context, key string, checkpoint productionAuthoringCheckpoint,
) error {
	payload, err := json.Marshal(checkpoint)
	if err != nil {
		return err
	}
	return w.store.Write(ctx, func(tx *store.WriteTx) error {
		return recordAuthoringInbox(ctx, tx, key, payload)
	})
}

func recordAuthoringInbox(ctx context.Context, tx *store.WriteTx, key string, payload []byte) error {
	entry, _, err := tx.RecordInbox(ctx, key, productionAuthoringCheckpointKind, payload)
	if err != nil {
		return err
	}
	if entry.Kind != productionAuthoringCheckpointKind || !bytes.Equal(entry.Payload, payload) {
		return fmt.Errorf("production authoring checkpoint disagrees with stored row: %w",
			domain.ErrImmutableTransition)
	}
	return nil
}

func (w *productionPublicationWorkflow) readArtifactText(digest domain.Digest) (string, error) {
	if digest == "" {
		return "", nil
	}
	rc, err := w.artifacts.Open(digest)
	if err != nil {
		return "", err
	}
	defer func() { _ = rc.Close() }()
	data, err := io.ReadAll(rc)
	if err != nil {
		return "", err
	}
	if got := domain.Digest(contentaddr.Sum(data)); got != digest {
		return "", fmt.Errorf("artifact %q bytes hash to %q: %w", digest, got, domain.ErrParentKeyMismatch)
	}
	return string(data), nil
}

func repositoryVisibilityForClass(class domain.SensitivityClass) inference.RepositoryVisibility {
	if class == domain.SensitivityNormal {
		return inference.RepositoryPublic
	}
	return inference.RepositoryPrivate
}

func validAuthoredPublicationTitle(title string) bool {
	return title != "" && title == strings.TrimSpace(title) && !strings.ContainsAny(title, "\r\n")
}

func trustedControlFile(content, baseSHA string) inference.ControlFile {
	return inference.ControlFile{
		Content:           content,
		Digest:            contentaddr.Sum([]byte(content)),
		TrustedBaseCommit: baseSHA,
	}
}

func PublicationPRTemplatePaths() []string {
	return []string{
		".github/PULL_REQUEST_TEMPLATE.md",
		".github/pull_request_template.md",
		"PULL_REQUEST_TEMPLATE.md",
		"pull_request_template.md",
		"docs/PULL_REQUEST_TEMPLATE.md",
		"docs/pull_request_template.md",
	}
}

func readPRTemplate(ctx context.Context, workDir, checkoutDir, baseSHA string) string {
	if checkoutDir == "" || baseSHA == "" {
		return ""
	}
	scratch, err := os.MkdirTemp(workDir, ".author-template-")
	if err != nil {
		return ""
	}
	defer os.RemoveAll(scratch) //nolint:errcheck // daemon-owned scratch
	runner, err := gitrun.New(gitrun.Options{Scratch: scratch})
	if err != nil {
		return ""
	}
	if _, err := runner.PinCheckout(ctx, checkoutDir); err != nil {
		return ""
	}
	for _, rel := range PublicationPRTemplatePaths() {
		data, err := runner.Run(ctx, nil, "cat-file", "blob", baseSHA+":"+rel)
		if err == nil && utf8.Valid(data) {
			return string(data)
		}
	}
	return ""
}

func authoredCandidateDiff(ctx context.Context, workDir, candidateRoot, baseSHA, headSHA string) (string, error) {
	scratch, err := os.MkdirTemp(workDir, ".author-diff-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(scratch) //nolint:errcheck // daemon-owned scratch
	runner, err := gitrun.New(gitrun.Options{Scratch: scratch})
	if err != nil {
		return "", err
	}
	if _, err := runner.PinCheckout(ctx, candidateRoot); err != nil {
		return "", fmt.Errorf("bind author-diff candidate checkout: %w", err)
	}
	diff, err := runner.Run(
		ctx, nil, "diff", "--no-color", "--no-ext-diff", "--no-textconv", baseSHA, headSHA, "--",
	)
	if err != nil {
		return "", fmt.Errorf("render author diff: %w", err)
	}
	return string(diff), nil
}

func boundValidText(s string, max int) string {
	s = strings.ToValidUTF8(s, "")
	if len(s) <= max {
		return s
	}
	cut := max
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}
