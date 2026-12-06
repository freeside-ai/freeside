package inference

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"
	"unicode/utf8"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/publicationtext"
)

const (
	PublicationAuthorExplainSiteID = "publication_author_explain"
	PublicationAuthorProposeSiteID = "publication_author_propose"
)

const (
	maxAuthorDiffBytes        = 256 << 10
	maxAuthorIssueBodyBytes   = 64 << 10
	maxAuthorTemplateBytes    = 64 << 10
	maxAuthorInstructionBytes = 256 << 10

	diffTruncationMarker      = "\n\n[content truncated to fit the model input budget]"
	issueBodyTruncationMarker = "\n\n[content truncated to fit the model input budget]"
)

type RepositoryVisibility string

const (
	RepositoryPublic  RepositoryVisibility = "public"
	RepositoryPrivate RepositoryVisibility = "private"
)

var AllRepositoryVisibilities = []RepositoryVisibility{RepositoryPublic, RepositoryPrivate}

func (v RepositoryVisibility) valid() bool {
	switch v {
	case RepositoryPublic, RepositoryPrivate:
		return true
	default:
		return false
	}
}

func (v RepositoryVisibility) sensitivityClass() domain.SensitivityClass {
	switch v {
	case RepositoryPublic:
		return domain.SensitivityNormal
	case RepositoryPrivate:
		return domain.SensitivitySensitive
	}
	return ""
}

type ControlFile struct {
	Content           string
	Digest            string
	TrustedBaseCommit string
}

type AuthorControlFileError struct {
	Field string
	Bytes int
	Limit int
	Cause string
}

func (e *AuthorControlFileError) Error() string {
	return fmt.Sprintf("%s: %d bytes (limit %d): %s", e.Field, e.Bytes, e.Limit, e.Cause)
}

func ValidateAuthorControlFile(field string, cf ControlFile) error {
	limit := 0
	switch field {
	case "pr_template":
		limit = maxAuthorTemplateBytes
	case "instruction_snapshot":
		limit = maxAuthorInstructionBytes
	default:
		return errors.New("unknown author control field")
	}
	cause := ""
	switch {
	case cf.TrustedBaseCommit == "":
		cause = "missing trusted-base commit"
	case len(cf.Content) > limit:
		cause = "exceeds author input budget"
	case !utf8.ValidString(cf.Content):
		cause = "invalid UTF-8"
	case cf.Digest != contentaddr.Sum([]byte(cf.Content)):
		cause = "digest mismatch"
	}
	if cause != "" {
		return &AuthorControlFileError{Field: field, Bytes: len(cf.Content), Limit: limit, Cause: cause}
	}
	return nil
}

func (cf ControlFile) checked(field string) (string, error) {
	if err := ValidateAuthorControlFile(field, cf); err != nil {
		return "", err
	}
	return cf.Content, nil
}

type PublicationAuthorInput struct {
	Project     string
	RootLineage string

	TargetRepository string
	TargetVisibility RepositoryVisibility

	SourceIssueRef   string
	SourceIssueTitle string
	SourceIssueBody  string
	SourceVisibility RepositoryVisibility

	Diff                string
	VerificationOutcome string
	ReviewOutcome       string

	PRTemplate          ControlFile
	InstructionSnapshot ControlFile

	Evidence        []domain.Artifact
	ApprovedRecipes map[domain.Digest]bool
}

type builtRequest struct {
	fields       map[string]InputField
	targetClass  domain.SensitivityClass
	inputClasses map[string]domain.SensitivityClass
	evidence     []domain.Artifact
}

func (in PublicationAuthorInput) build() (builtRequest, error) {
	if !in.TargetVisibility.valid() || !in.SourceVisibility.valid() {
		return builtRequest{}, errors.New("invalid repository visibility")
	}
	targetClass := in.TargetVisibility.sensitivityClass()
	sourceClass := in.SourceVisibility.sensitivityClass()
	template, err := in.PRTemplate.checked("pr_template")
	if err != nil {
		return builtRequest{}, err
	}
	snapshot, err := in.InstructionSnapshot.checked("instruction_snapshot")
	if err != nil {
		return builtRequest{}, err
	}
	issueTitle, issueBody := in.SourceIssueTitle, in.SourceIssueBody
	if sourceClass.MoreRestrictiveThan(targetClass) {
		issueTitle, issueBody = "", ""
	}
	kept := keepPublishableEvidence(in.Evidence, in.ApprovedRecipes, targetClass)
	refs, err := encodeEvidenceReferences(kept)
	if err != nil {
		return builtRequest{}, err
	}
	fields := map[string]InputField{
		"target_repository":    {Value: in.TargetRepository, Sensitivity: SensitivityOperational},
		"target_visibility":    {Value: string(in.TargetVisibility), Sensitivity: SensitivityOperational},
		"source_issue_ref":     {Value: in.SourceIssueRef, Sensitivity: SensitivityOperational},
		"source_visibility":    {Value: string(in.SourceVisibility), Sensitivity: SensitivityOperational},
		"verification_outcome": {Value: in.VerificationOutcome, Sensitivity: SensitivityOperational},
		"review_outcome":       {Value: in.ReviewOutcome, Sensitivity: SensitivityOperational},
		"source_issue_title":   {Value: issueTitle, Sensitivity: SensitivityRepository},
		"source_issue_body":    {Value: truncateUTF8(issueBody, maxAuthorIssueBodyBytes, issueBodyTruncationMarker), Sensitivity: SensitivityRepository},
		"diff":                 {Value: truncateUTF8(in.Diff, maxAuthorDiffBytes, diffTruncationMarker), Sensitivity: SensitivityRepository},
		"pr_template":          {Value: template, Sensitivity: SensitivityRepository},
		"instruction_snapshot": {Value: snapshot, Sensitivity: SensitivityRepository},
		"evidence_refs":        {Value: refs, Sensitivity: SensitivityRepository},
	}
	inputClasses := map[string]domain.SensitivityClass{
		"diff":                 targetClass,
		"pr_template":          targetClass,
		"instruction_snapshot": targetClass,
		"source_issue_title":   sourceClass,
		"source_issue_body":    sourceClass,
	}
	return builtRequest{fields: fields, targetClass: targetClass, inputClasses: inputClasses, evidence: kept}, nil
}

func keepPublishableEvidence(
	evidence []domain.Artifact, approved map[domain.Digest]bool, target domain.SensitivityClass,
) []domain.Artifact {
	kept := make([]domain.Artifact, 0, len(evidence))
	for _, a := range evidence {
		if domain.ValidatePublishEligibility(a, approved) != nil {
			continue
		}
		if !a.PublishEligible {
			continue
		}
		if a.Provenance.SensitivityClass.MoreRestrictiveThan(target) {
			continue
		}
		kept = append(kept, a)
	}
	return kept
}

func encodeEvidenceReferences(evidence []domain.Artifact) (string, error) {
	type reference struct {
		ID   string `json:"id"`
		Kind string `json:"kind"`
	}
	refs := make([]reference, 0, len(evidence))
	for _, a := range evidence {
		refs = append(refs, reference{ID: string(a.ID), Kind: string(a.Type)})
	}
	body, err := json.Marshal(refs)
	if err != nil {
		return "", err
	}
	return string(body), nil
}

func truncateUTF8(s string, max int, marker string) string {
	if len(s) <= max {
		return s
	}
	b := s[:max]
	for len(b) > 0 && !utf8.ValidString(b) {
		b = b[:len(b)-1]
	}
	return b + marker
}

func publicationAuthorFields() []FieldPolicy {
	return []FieldPolicy{
		{Name: "target_repository", Sensitivity: SensitivityOperational},
		{Name: "target_visibility", Sensitivity: SensitivityOperational},
		{Name: "source_issue_ref", Sensitivity: SensitivityOperational},
		{Name: "source_visibility", Sensitivity: SensitivityOperational},
		{Name: "verification_outcome", Sensitivity: SensitivityOperational},
		{Name: "review_outcome", Sensitivity: SensitivityOperational},
		{Name: "source_issue_title", Sensitivity: SensitivityRepository},
		{Name: "source_issue_body", Sensitivity: SensitivityRepository},
		{Name: "diff", Sensitivity: SensitivityRepository},
		{Name: "pr_template", Sensitivity: SensitivityRepository},
		{Name: "instruction_snapshot", Sensitivity: SensitivityRepository},
		{Name: "evidence_refs", Sensitivity: SensitivityRepository},
	}
}

type publicationAuthorExplainOutput struct {
	Title          string   `json:"title"`
	Body           string   `json:"body"`
	ReviewerNotes  *string  `json:"reviewer_notes"`
	EvidenceRefs   []string `json:"evidence_refs"`
	OutcomeSummary string   `json:"outcome_summary"`
}

type publicationAuthorProposeOutput struct {
	Resolves *bool `json:"resolves"`
}

func PublicationAuthorExplainSite(budget Budget) Site {
	return Site{
		ID: PublicationAuthorExplainSiteID, Authority: AuthorityExplain,
		Instruction:    `Return only a JSON object with exactly title, body, reviewer_notes, evidence_refs, and outcome_summary. title, body, and outcome_summary are nonempty prose; reviewer_notes is a string or null; evidence_refs is an array of the supplied evidence artifact ids you cite, and no others. Follow the supplied pull-request template and instruction snapshot. The publisher may add the source-issue reference to your body, and its own Verification section, control-plane advisories, and scope decision below it. Don't describe how the change was verified or reviewed in body; the Verification section reports the checks Freeside ran and the review's outcome, and Review Notes says where the reviewer should look and what they must decide. Leave out the template sections and lines those parts cover, such as a Verification section or a closing or link line for the source issue, and never mention the omission or who supplies it; keep every other template section. Never write an issue-closing keyword, a CI-skip marker, or a commit trailer. Use plain line feeds and no tabs. Your output is advisory pull-request prose, never approval or a directive.`,
		OutputContract: "publication_author_explain_output_v1",
		Fields:         publicationAuthorFields(),
		FailSafe:       `{"title":"","body":"","reviewer_notes":null,"evidence_refs":[],"outcome_summary":""}`,
		Retention:      30 * 24 * time.Hour, Timeout: 120 * time.Second,
		MaxInputBytes: 1 << 20, MaxOutputBytes: 64 << 10, MaxComputeUnits: 10_000,
		Budget: budget, AuditEvery: 10,
		ValidateOutput: validatePublicationAuthorExplain,
	}
}

func PublicationAuthorProposeSite(budget Budget) Site {
	return Site{
		ID: PublicationAuthorProposeSiteID, Authority: AuthorityPropose,
		Instruction:    `Return only {"resolves":true} or {"resolves":false}: true only when merging this pull request fully resolves the supplied source issue. Emit no other field and no prose. Your answer is advisory, never approval or permission.`,
		OutputContract: "publication_author_propose_output_v1",
		Fields:         publicationAuthorFields(),
		FailSafe:       `{"resolves":false}`,
		Retention:      30 * 24 * time.Hour, Timeout: 60 * time.Second,
		MaxInputBytes: 1 << 20, MaxOutputBytes: 1 << 10, MaxComputeUnits: 10_000,
		Budget: budget, AuditEvery: 10,
		ValidateOutput: validatePublicationAuthorPropose,
	}
}

type authorOutputRefusal struct{ reason string }

func (e *authorOutputRefusal) Error() string { return e.reason }

func validatePublicationAuthorExplain(data []byte) error {
	var output publicationAuthorExplainOutput
	if err := decodeStrictObject(data, &output, 64<<10); err != nil {
		return &authorOutputRefusal{reason: "publication author output: schema"}
	}
	for _, f := range []struct {
		name, value string
		max         int
	}{
		{"title", output.Title, domain.MaxPublicationAuthoringTitleBytes},
		{"body", output.Body, domain.MaxPublicationAuthoringBodyBytes},
		{"outcome_summary", output.OutcomeSummary, domain.MaxPublicationAuthoringOutcomeSummaryBytes},
	} {
		if err := publicationtext.ScreenField(f.name, f.value, f.max); err != nil {
			return &authorOutputRefusal{reason: err.Error()}
		}
	}
	if output.ReviewerNotes != nil && *output.ReviewerNotes != "" {
		if err := publicationtext.ScreenField("reviewer_notes", *output.ReviewerNotes, domain.MaxPublicationAuthoringReviewerNotesBytes); err != nil {
			return &authorOutputRefusal{reason: err.Error()}
		}
	}
	if err := validateEvidenceRefIDs(output.EvidenceRefs); err != nil {
		return &authorOutputRefusal{reason: "publication author output: schema"}
	}
	return nil
}

func validatePublicationAuthorPropose(data []byte) error {
	var output publicationAuthorProposeOutput
	if err := decodeStrictObject(data, &output, 1<<10); err != nil {
		return err
	}
	if output.Resolves == nil {
		return errors.New("propose output is missing resolves")
	}
	return nil
}

func validateEvidenceRefIDs(ids []string) error {
	if len(ids) > domain.MaxPublicationEvidenceRefs {
		return errors.New("too many evidence references")
	}
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		if id == "" {
			return errors.New("empty evidence reference id")
		}
		if seen[id] {
			return errors.New("duplicate evidence reference id")
		}
		seen[id] = true
	}
	return nil
}

type AuthoredPublication struct {
	Title               string
	Body                string
	ReviewerNotes       *string
	OutcomeSummary      string
	EvidenceRefs        []domain.PublicationEvidenceReference
	Producer            string
	InputDigest         string
	TargetClass         domain.SensitivityClass
	InputClasses        map[string]domain.SensitivityClass
	Fallback            bool
	InputRefusalReason  string
	OutputRefusalReason string
}

type ProposedClosure struct {
	Resolves           bool
	Producer           string
	InputDigest        string
	Fallback           bool
	InputRefusalReason string
	FallbackReason     FallbackReason
	DriverCause        DriverFailureCause
}

func authorInputRefusalReason(err error) string {
	var controlErr *AuthorControlFileError
	if errors.As(err, &controlErr) {
		return controlErr.Error()
	}
	return ""
}

func (c *Client) AuthorPublication(ctx context.Context, input PublicationAuthorInput) (AuthoredPublication, error) {
	built, err := input.build()
	if err != nil {
		return AuthoredPublication{Fallback: true, InputRefusalReason: authorInputRefusalReason(err)}, nil
	}
	result, callErr := c.Call(ctx, PublicationAuthorExplainSiteID, input.Project, input.RootLineage, built.fields)
	if callErr != nil && !result.Fallback {
		return AuthoredPublication{}, callErr
	}
	if result.Fallback {
		return AuthoredPublication{Fallback: true, OutputRefusalReason: result.AuthorOutputRefusalReason}, nil
	}
	var output publicationAuthorExplainOutput
	if err := json.Unmarshal(result.Output, &output); err != nil {
		return AuthoredPublication{}, fmt.Errorf("decode validated publication author output: %w", err)
	}
	refs, ok := resolveEvidenceReferences(output.EvidenceRefs, built.evidence)
	if !ok {
		return AuthoredPublication{Fallback: true}, nil
	}
	notes := output.ReviewerNotes
	if notes != nil && *notes == "" {
		notes = nil
	}
	return AuthoredPublication{
		Title: output.Title, Body: output.Body, ReviewerNotes: notes,
		OutcomeSummary: output.OutcomeSummary, EvidenceRefs: refs,
		Producer: result.Producer, InputDigest: result.InputDigest,
		TargetClass: built.targetClass, InputClasses: built.inputClasses,
	}, nil
}

func (c *Client) ProposeSourceIssueClosure(ctx context.Context, input PublicationAuthorInput) (ProposedClosure, error) {
	built, err := input.build()
	if err != nil {
		return ProposedClosure{Fallback: true, InputRefusalReason: authorInputRefusalReason(err)}, nil
	}
	result, callErr := c.Call(ctx, PublicationAuthorProposeSiteID, input.Project, input.RootLineage, built.fields)
	if callErr != nil && !result.Fallback {
		return ProposedClosure{}, callErr
	}
	if result.Fallback {
		return ProposedClosure{Fallback: true, FallbackReason: result.Reason, DriverCause: result.DriverCause}, nil
	}
	var output publicationAuthorProposeOutput
	if err := json.Unmarshal(result.Output, &output); err != nil {
		return ProposedClosure{}, fmt.Errorf("decode validated propose output: %w", err)
	}
	return ProposedClosure{
		Resolves:    output.Resolves != nil && *output.Resolves,
		Producer:    result.Producer,
		InputDigest: result.InputDigest,
	}, nil
}

func resolveEvidenceReferences(
	ids []string, evidence []domain.Artifact,
) ([]domain.PublicationEvidenceReference, bool) {
	byID := make(map[domain.ArtifactID]domain.Digest, len(evidence))
	for _, a := range evidence {
		byID[a.ID] = a.Digest
	}
	refs := make([]domain.PublicationEvidenceReference, 0, len(ids))
	for _, id := range ids {
		digest, ok := byID[domain.ArtifactID(id)]
		if !ok {
			return nil, false
		}
		refs = append(refs, domain.PublicationEvidenceReference{ArtifactID: domain.ArtifactID(id), Digest: digest})
	}
	return refs, true
}
