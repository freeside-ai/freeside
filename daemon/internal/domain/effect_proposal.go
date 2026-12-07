package domain

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
)

var EffectProposalRecipeDigest = Digest(contentaddr.Sum([]byte("freeside/effect-proposal/v1")))

const (
	EffectProposalEncodingVersion     = 1
	MaxEffectProposalBytes            = 128 << 10
	MaxTaskProposalCostUnits          = 1_000_000
	MaxTaskProposalComponentCount     = 32
	MaxTaskProposalPathCount          = 4096
	MaxProposalOccurrenceIDBytes      = 512
	MaxImagePolicyAdoptionAuthorities = 32
)

type TaskProposalParameters struct {
	SubjectHandle     OpaqueSubjectHandle `json:"subject_handle"`
	Intent            TaskProposalIntent  `json:"intent"`
	ExpectedCostUnits int                 `json:"expected_cost_units"`
	Scope             TaskProposalScope   `json:"scope"`
}

type TaskProposalScope struct {
	ComponentCount      int  `json:"component_count"`
	DeclaredPathCount   int  `json:"declared_path_count"`
	TouchesControlPlane bool `json:"touches_control_plane"`
}

func (s TaskProposalScope) Validate() error {
	if s.ComponentCount < 1 || s.ComponentCount > MaxTaskProposalComponentCount ||
		s.DeclaredPathCount < 1 || s.DeclaredPathCount > MaxTaskProposalPathCount {
		return ErrProposalParameterTooLarge
	}
	return nil
}

func GateTaskProposalScope(scope TaskProposalScope, declaration WorkUnitDeclaration) error {
	if scope.DeclaredPathCount != len(declaration.DeclaredPaths) {
		return ErrEffectProposalInconsistent
	}
	return nil
}

func (p TaskProposalParameters) Validate() error {
	if p.SubjectHandle == "" {
		return fmt.Errorf("task proposal subject_handle: %w", ErrEmptyID)
	}
	if !p.Intent.valid() {
		return fmt.Errorf("task proposal intent %q: %w", p.Intent, ErrEffectProposalInconsistent)
	}
	if p.ExpectedCostUnits < 1 || p.ExpectedCostUnits > MaxTaskProposalCostUnits {
		return fmt.Errorf("task proposal expected_cost_units %d: %w", p.ExpectedCostUnits, ErrProposalParameterTooLarge)
	}
	if err := p.Scope.Validate(); err != nil {
		return fmt.Errorf("task proposal scope: %w", err)
	}
	return nil
}

type ImagePolicyAdoptionParameters struct {
	ProjectID           ProjectID              `json:"project_id"`
	RefusalRecordID     Digest                 `json:"refusal_record_id"`
	RecipeDigest        *Digest                `json:"recipe_digest"`
	RegistryAuthorities []string               `json:"registry_authorities"`
	SwiftManifests      *SwiftManifestAdoption `json:"swift_manifests,omitempty"`
}

type SwiftManifestAdoption struct {
	PackageDir            string `json:"package_dir"`
	PackageSwiftSHA256    string `json:"package_swift_sha256"`
	PackageResolvedSHA256 string `json:"package_resolved_sha256"`
}

func (m SwiftManifestAdoption) Validate() error {
	if !ValidProjectSwiftPackageDir(m.PackageDir) {
		return fmt.Errorf("swift manifest adoption package_dir %q: %w", m.PackageDir, ErrEffectProposalInconsistent)
	}
	if !projectSHA256Pattern.MatchString(m.PackageSwiftSHA256) {
		return fmt.Errorf("swift manifest adoption package_swift_sha256 %q: %w",
			m.PackageSwiftSHA256, ErrEffectProposalInconsistent)
	}
	if !projectSHA256Pattern.MatchString(m.PackageResolvedSHA256) {
		return fmt.Errorf("swift manifest adoption package_resolved_sha256 %q: %w",
			m.PackageResolvedSHA256, ErrEffectProposalInconsistent)
	}
	return nil
}

func (p ImagePolicyAdoptionParameters) Validate() error {
	if p.ProjectID == "" {
		return fmt.Errorf("image policy adoption project_id: %w", ErrEmptyID)
	}
	if !contentaddr.Valid(string(p.RefusalRecordID)) {
		return fmt.Errorf("image policy adoption refusal_record_id %q: %w",
			p.RefusalRecordID, ErrEffectProposalInconsistent)
	}
	if p.RecipeDigest != nil && !contentaddr.Valid(string(*p.RecipeDigest)) {
		return fmt.Errorf("image policy adoption recipe_digest %q: %w",
			*p.RecipeDigest, ErrEffectProposalInconsistent)
	}
	if p.RegistryAuthorities == nil {
		return fmt.Errorf("image policy adoption registry_authorities is null: %w", ErrEffectProposalInconsistent)
	}
	if p.RecipeDigest == nil && len(p.RegistryAuthorities) == 0 && p.SwiftManifests == nil {
		return fmt.Errorf("image policy adoption proposes nothing: %w", ErrEffectProposalInconsistent)
	}
	if p.SwiftManifests != nil {
		if err := p.SwiftManifests.Validate(); err != nil {
			return fmt.Errorf("image policy adoption: %w", err)
		}
	}
	if len(p.RegistryAuthorities) > MaxImagePolicyAdoptionAuthorities {
		return fmt.Errorf("image policy adoption has %d registry authorities, limit %d: %w",
			len(p.RegistryAuthorities), MaxImagePolicyAdoptionAuthorities, ErrProposalParameterTooLarge)
	}
	for index, host := range p.RegistryAuthorities {
		if err := validateRegistryHost(host); err != nil {
			return fmt.Errorf("image policy adoption registry_authorities[%d]: %w", index, err)
		}
		if index > 0 && host <= p.RegistryAuthorities[index-1] {
			return fmt.Errorf("image policy adoption authority %q after %q is not strictly ascending: %w",
				host, p.RegistryAuthorities[index-1], ErrEffectProposalInconsistent)
		}
	}
	return nil
}

type EffectProposal struct {
	EncodingVersion      int                            `json:"encoding_version"`
	Kind                 EffectKind                     `json:"kind"`
	ResolvedPolicyRunID  RunID                          `json:"resolved_policy_run_id,omitempty"`
	ResolvedPolicyDigest Digest                         `json:"resolved_policy_digest,omitempty"`
	TaskProposal         *TaskProposalParameters        `json:"run_proposal"`
	ClosureProposal      *SourceIssueClosureParameters  `json:"source_issue_closure,omitempty"`
	FilingProposal       *FollowUpFilingParameters      `json:"follow_up_filing,omitempty"`
	AdoptionProposal     *ImagePolicyAdoptionParameters `json:"image_policy_adoption,omitempty"`
	CommentProposal      *IssueCommentParameters        `json:"issue_comment,omitempty"`
	Digest               Digest                         `json:"digest"`
}

type ProposalInstance struct {
	ID              ProposalInstanceID   `json:"id"`
	Admission       ProposalAdmissionKey `json:"admission"`
	ProposalBatchID ProposalBatchID      `json:"proposal_batch_id"`
	Proposal        EffectProposal       `json:"proposal"`
	CreatedAt       time.Time            `json:"created_at"`
}

func (i ProposalInstance) Validate() error {
	if i.ID == "" || i.ProposalBatchID == "" {
		return fmt.Errorf("proposal instance identity or batch: %w", ErrEmptyID)
	}
	if err := i.Admission.Validate(); err != nil {
		return fmt.Errorf("proposal instance %s admission: %w", i.ID, err)
	}
	if err := i.Proposal.Validate(); err != nil {
		return fmt.Errorf("proposal instance %s: %w", i.ID, err)
	}
	if i.CreatedAt.IsZero() {
		return fmt.Errorf("proposal instance %s created_at: %w", i.ID, ErrMissingTimestamp)
	}
	if i.CreatedAt.Location() != time.UTC {
		return fmt.Errorf("proposal instance %s created_at: %w", i.ID, ErrTimestampNotUTC)
	}
	return nil
}

func (i ProposalInstance) EvidenceArtifact() (Artifact, error) {
	artifact, _, err := i.EvidenceArtifactBody()
	return artifact, err
}

func (i ProposalInstance) EvidenceArtifactBody() (Artifact, []byte, error) {
	if err := i.Validate(); err != nil {
		return Artifact{}, nil, err
	}
	recipe := EffectProposalRecipeDigest
	body, err := json.Marshal(i.Proposal.canonical())
	if err != nil {
		return Artifact{}, nil, fmt.Errorf("proposal instance %s canonical body: %w", i.ID, err)
	}
	artifact, err := NewArtifact(ArtifactInput{
		ID:     ArtifactID("effect-proposal/" + string(i.ID) + "/" + contentaddr.Hex(string(i.Proposal.Digest))),
		Type:   ArtifactKindEvidence,
		Digest: i.Proposal.Digest,
		Provenance: Provenance{
			ProducerClass: ProducerDaemon, ProducerInvocationID: InvocationID("effect-proposal/" + string(i.ID)),
			HeadBinding: HeadIndependent, VerificationRecipeDigest: &recipe,
			SensitivityClass: SensitivityNormal,
		},
		Metadata: EvidenceMetadata{
			MediaType: EvidenceMediaApplicationJSON, SizeBytes: int64(len(body)),
			CreatedAt: i.CreatedAt, Source: EvidenceSourceRun, Availability: EvidenceAvailable,
		},
	}, map[Digest]bool{EffectProposalRecipeDigest: true})
	if err != nil {
		return Artifact{}, nil, err
	}
	return artifact, body, nil
}

type canonicalEffectProposal struct {
	EncodingVersion      int                            `json:"encoding_version"`
	Kind                 EffectKind                     `json:"kind"`
	ResolvedPolicyRunID  RunID                          `json:"resolved_policy_run_id,omitempty"`
	ResolvedPolicyDigest Digest                         `json:"resolved_policy_digest,omitempty"`
	TaskProposal         *TaskProposalParameters        `json:"run_proposal"`
	ClosureProposal      *SourceIssueClosureParameters  `json:"source_issue_closure,omitempty"`
	FilingProposal       *FollowUpFilingParameters      `json:"follow_up_filing,omitempty"`
	AdoptionProposal     *ImagePolicyAdoptionParameters `json:"image_policy_adoption,omitempty"`
	CommentProposal      *IssueCommentParameters        `json:"issue_comment,omitempty"`
}

func NewEffectProposal(
	kind EffectKind,
	parameters any,
	policy ResolvedPolicy,
) (EffectProposal, error) {
	if err := policy.Validate(); err != nil {
		return EffectProposal{}, fmt.Errorf("effect proposal resolved policy: %w", err)
	}
	var proposal EffectProposal
	switch kind {
	case EffectTaskProposal:
		params, ok := parameters.(TaskProposalParameters)
		if !ok {
			return EffectProposal{}, fmt.Errorf("effect kind %q requires TaskProposalParameters: %w", kind, ErrEffectProposalInconsistent)
		}
		proposal = EffectProposal{
			EncodingVersion: EffectProposalEncodingVersion,
			Kind:            kind, ResolvedPolicyRunID: policy.RunID,
			ResolvedPolicyDigest: policy.Digest, TaskProposal: &params,
		}
	case EffectSourceIssueClosure:
		input, ok := parameters.(SourceIssueClosureInput)
		if !ok {
			return EffectProposal{}, fmt.Errorf("effect kind %q requires SourceIssueClosureInput: %w", kind, ErrEffectProposalInconsistent)
		}
		params, err := input.parameters()
		if err != nil {
			return EffectProposal{}, err
		}
		proposal = EffectProposal{
			EncodingVersion: EffectProposalEncodingVersion,
			Kind:            kind, ResolvedPolicyRunID: policy.RunID,
			ResolvedPolicyDigest: policy.Digest, ClosureProposal: &params,
		}
	case EffectFollowUpFiling:
		input, ok := parameters.(FollowUpFilingInput)
		if !ok {
			return EffectProposal{}, fmt.Errorf("effect kind %q requires FollowUpFilingInput: %w", kind, ErrEffectProposalInconsistent)
		}
		params, err := input.parameters()
		if err != nil {
			return EffectProposal{}, err
		}
		proposal = EffectProposal{
			EncodingVersion: EffectProposalEncodingVersion,
			Kind:            kind, ResolvedPolicyRunID: policy.RunID,
			ResolvedPolicyDigest: policy.Digest, FilingProposal: &params,
		}
	case EffectIssueComment:
		input, ok := parameters.(IssueCommentInput)
		if !ok {
			return EffectProposal{}, fmt.Errorf("effect kind %q requires IssueCommentInput: %w", kind, ErrEffectProposalInconsistent)
		}
		params, err := input.parameters()
		if err != nil {
			return EffectProposal{}, err
		}
		proposal = EffectProposal{
			EncodingVersion: EffectProposalEncodingVersion,
			Kind:            kind, ResolvedPolicyRunID: policy.RunID,
			ResolvedPolicyDigest: policy.Digest, CommentProposal: &params,
		}
	case EffectImagePolicyAdoption:
		return EffectProposal{}, fmt.Errorf("effect kind %q binds no resolved policy; use NewImagePolicyAdoptionProposal: %w",
			kind, ErrEffectProposalInconsistent)
	}
	if proposal.Kind == "" {
		return EffectProposal{}, fmt.Errorf("effect kind %q: %w", kind, ErrInvalidEffectKind)
	}
	if err := gateEffectProposal(proposal, policy, false); err != nil {
		return EffectProposal{}, err
	}
	digest, err := proposal.ComputeDigest()
	if err != nil {
		return EffectProposal{}, err
	}
	proposal.Digest = digest
	return proposal, nil
}

func NewImagePolicyAdoptionProposal(parameters ImagePolicyAdoptionParameters) (EffectProposal, error) {
	parameters.RegistryAuthorities = slices.Clone(parameters.RegistryAuthorities)
	if err := parameters.Validate(); err != nil {
		return EffectProposal{}, err
	}
	proposal := EffectProposal{
		EncodingVersion: EffectProposalEncodingVersion,
		Kind:            EffectImagePolicyAdoption, AdoptionProposal: &parameters,
	}
	digest, err := proposal.ComputeDigest()
	if err != nil {
		return EffectProposal{}, err
	}
	proposal.Digest = digest
	return proposal, nil
}

func (p EffectProposal) Validate() error {
	if p.EncodingVersion != EffectProposalEncodingVersion {
		return fmt.Errorf("effect proposal encoding_version %d", p.EncodingVersion)
	}
	if !p.Kind.valid() {
		return fmt.Errorf("effect proposal kind %q: %w", p.Kind, ErrInvalidEffectKind)
	}
	if p.Kind.BindsResolvedPolicy() {
		if !contentaddr.Valid(string(p.ResolvedPolicyDigest)) {
			return fmt.Errorf("effect proposal resolved_policy_digest %q: %w", p.ResolvedPolicyDigest, ErrEffectProposalInconsistent)
		}
		if p.ResolvedPolicyRunID == "" {
			return fmt.Errorf("effect proposal resolved_policy_run_id: %w", ErrEmptyID)
		}
	} else if p.ResolvedPolicyRunID != "" || p.ResolvedPolicyDigest != "" {
		return fmt.Errorf("effect proposal kind %q binds no resolved policy: %w", p.Kind, ErrEffectProposalInconsistent)
	}
	switch p.Kind {
	case EffectTaskProposal:
		if p.TaskProposal == nil || p.ClosureProposal != nil || p.FilingProposal != nil || p.AdoptionProposal != nil ||
			p.CommentProposal != nil {
			return fmt.Errorf("effect proposal kind %q parameters: %w", p.Kind, ErrEffectProposalInconsistent)
		}
		if err := p.TaskProposal.Validate(); err != nil {
			return err
		}
	case EffectSourceIssueClosure:
		if p.ClosureProposal == nil || p.TaskProposal != nil || p.FilingProposal != nil || p.AdoptionProposal != nil ||
			p.CommentProposal != nil {
			return fmt.Errorf("effect proposal kind %q parameters: %w", p.Kind, ErrEffectProposalInconsistent)
		}
		if err := p.ClosureProposal.Validate(); err != nil {
			return err
		}
	case EffectFollowUpFiling:
		if p.FilingProposal == nil || p.TaskProposal != nil || p.ClosureProposal != nil || p.AdoptionProposal != nil ||
			p.CommentProposal != nil {
			return fmt.Errorf("effect proposal kind %q parameters: %w", p.Kind, ErrEffectProposalInconsistent)
		}
		if err := p.FilingProposal.Validate(); err != nil {
			return err
		}
	case EffectImagePolicyAdoption:
		if p.AdoptionProposal == nil || p.TaskProposal != nil || p.ClosureProposal != nil || p.FilingProposal != nil ||
			p.CommentProposal != nil {
			return fmt.Errorf("effect proposal kind %q parameters: %w", p.Kind, ErrEffectProposalInconsistent)
		}
		if err := p.AdoptionProposal.Validate(); err != nil {
			return err
		}
	case EffectIssueComment:
		if p.CommentProposal == nil || p.TaskProposal != nil || p.ClosureProposal != nil || p.FilingProposal != nil ||
			p.AdoptionProposal != nil {
			return fmt.Errorf("effect proposal kind %q parameters: %w", p.Kind, ErrEffectProposalInconsistent)
		}
		if err := p.CommentProposal.Validate(); err != nil {
			return err
		}
	}
	if !contentaddr.Valid(string(p.Digest)) {
		return fmt.Errorf("effect proposal digest %q: %w", p.Digest, ErrEffectProposalDigestMismatch)
	}
	computed, err := p.ComputeDigest()
	if err != nil {
		return err
	}
	if p.Digest != computed {
		return fmt.Errorf("effect proposal digest %q, content resolves to %q: %w", p.Digest, computed, ErrEffectProposalDigestMismatch)
	}
	return nil
}

func (p EffectProposal) canonical() canonicalEffectProposal {
	return canonicalEffectProposal{
		EncodingVersion: p.EncodingVersion, Kind: p.Kind,
		ResolvedPolicyRunID:  p.ResolvedPolicyRunID,
		ResolvedPolicyDigest: p.ResolvedPolicyDigest, TaskProposal: p.TaskProposal,
		ClosureProposal: p.ClosureProposal, FilingProposal: p.FilingProposal,
		AdoptionProposal: p.AdoptionProposal, CommentProposal: p.CommentProposal,
	}
}

func (p EffectProposal) ComputeDigest() (Digest, error) {
	body, err := json.Marshal(p.canonical())
	if err != nil {
		return "", fmt.Errorf("effect proposal canonical encoding: %w", err)
	}
	return Digest(contentaddr.Sum(body)), nil
}

func (p EffectProposal) Encode() ([]byte, error) {
	if err := p.Validate(); err != nil {
		return nil, err
	}
	body, err := json.Marshal(p)
	if err != nil {
		return nil, fmt.Errorf("effect proposal encode: %w", err)
	}
	return body, nil
}

func DecodeEffectProposal(body []byte) (EffectProposal, error) {
	var proposal EffectProposal
	if err := strictjson.Decode(body, &proposal, strictjson.RejectInvalidUTF8, MaxEffectProposalBytes); err != nil {
		return EffectProposal{}, fmt.Errorf("effect proposal decode: %w", err)
	}
	if err := proposal.Validate(); err != nil {
		return EffectProposal{}, err
	}
	return proposal, nil
}

func GateEffectProposal(
	proposal EffectProposal,
	policy ResolvedPolicy,
) error {
	return gateEffectProposal(proposal, policy, true)
}

func gateEffectProposal(
	proposal EffectProposal,
	policy ResolvedPolicy,
	validateDigest bool,
) error {
	if validateDigest {
		if err := proposal.Validate(); err != nil {
			return err
		}
	}
	if !proposal.Kind.BindsResolvedPolicy() {
		return fmt.Errorf("effect proposal kind %q binds no resolved policy: %w", proposal.Kind, ErrProposalPolicyMismatch)
	}
	if err := policy.Validate(); err != nil {
		return fmt.Errorf("effect proposal resolved policy: %w", err)
	}
	if proposal.ResolvedPolicyRunID != policy.RunID || proposal.ResolvedPolicyDigest != policy.Digest {
		return fmt.Errorf("effect proposal policy %q, current %q: %w", proposal.ResolvedPolicyDigest, policy.Digest, ErrProposalPolicyMismatch)
	}
	switch proposal.Kind {
	case EffectTaskProposal:
		if proposal.TaskProposal == nil {
			return ErrEffectProposalInconsistent
		}
		if err := proposal.TaskProposal.Validate(); err != nil {
			return err
		}
		return nil
	case EffectSourceIssueClosure:
		if proposal.ClosureProposal == nil {
			return ErrEffectProposalInconsistent
		}
		if err := proposal.ClosureProposal.Validate(); err != nil {
			return err
		}
		return nil
	case EffectFollowUpFiling:
		if proposal.FilingProposal == nil {
			return ErrEffectProposalInconsistent
		}
		if err := proposal.FilingProposal.Validate(); err != nil {
			return err
		}
		return nil
	case EffectIssueComment:
		if proposal.CommentProposal == nil {
			return ErrEffectProposalInconsistent
		}
		if err := proposal.CommentProposal.Validate(); err != nil {
			return err
		}
		return nil
	case EffectImagePolicyAdoption:
		return ErrProposalPolicyMismatch
	}
	return fmt.Errorf("effect proposal kind %q: %w", proposal.Kind, ErrInvalidEffectKind)
}

type ProposalAdmissionKey struct {
	Source              ProposalAdmissionSource `json:"source"`
	UpstreamEventID     string                  `json:"upstream_event_id,omitempty"`
	SubmissionCommandID string                  `json:"submission_command_id,omitempty"`
	InvocationID        InvocationID            `json:"invocation_id,omitempty"`
	ExportIdentity      Digest                  `json:"export_identity,omitempty"`
	EmissionOrdinal     int                     `json:"emission_ordinal,omitempty"`
	RefusalRecordID     Digest                  `json:"refusal_record_id,omitempty"`
}

func (k ProposalAdmissionKey) Validate() error {
	if !k.Source.valid() {
		return fmt.Errorf("proposal admission source %q: %w", k.Source, ErrInvalidProposalAdmissionSource)
	}
	switch k.Source {
	case ProposalSourceUpstreamEvent:
		if !validProposalOccurrenceID(k.UpstreamEventID) || k.SubmissionCommandID != "" || k.InvocationID != "" || k.ExportIdentity != "" || k.EmissionOrdinal != 0 ||
			k.RefusalRecordID != "" {
			return ErrProposalAdmissionKeyInconsistent
		}
	case ProposalSourceClientCommand:
		if !validProposalOccurrenceID(k.SubmissionCommandID) || k.UpstreamEventID != "" || k.InvocationID != "" || k.ExportIdentity != "" || k.EmissionOrdinal != 0 ||
			k.RefusalRecordID != "" {
			return ErrProposalAdmissionKeyInconsistent
		}
	case ProposalSourceRunEmission:
		exactlyOneIdentity := (k.InvocationID == "") != (k.ExportIdentity == "")
		if k.UpstreamEventID != "" || k.SubmissionCommandID != "" || !exactlyOneIdentity || k.EmissionOrdinal < 1 ||
			(k.InvocationID != "" && !validProposalOccurrenceID(string(k.InvocationID))) || k.RefusalRecordID != "" {
			return ErrProposalAdmissionKeyInconsistent
		}
		if k.ExportIdentity != "" && !contentaddr.Valid(string(k.ExportIdentity)) {
			return ErrProposalAdmissionKeyInconsistent
		}
	case ProposalSourceUpkeepRefusal:
		if !contentaddr.Valid(string(k.RefusalRecordID)) || k.UpstreamEventID != "" || k.SubmissionCommandID != "" ||
			k.InvocationID != "" || k.ExportIdentity != "" || k.EmissionOrdinal != 0 {
			return ErrProposalAdmissionKeyInconsistent
		}
	}
	return nil
}

func validProposalOccurrenceID(value string) bool {
	return value != "" && len(value) <= MaxProposalOccurrenceIDBytes && utf8.ValidString(value) && strings.TrimSpace(value) == value
}

func (k ProposalAdmissionKey) String() (string, error) {
	if err := k.Validate(); err != nil {
		return "", err
	}
	body, err := json.Marshal(k)
	if err != nil {
		return "", err
	}
	return "effect-proposal/" + contentaddr.Sum(body), nil
}
