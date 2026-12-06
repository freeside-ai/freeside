package verify

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
)

const (
	ArtifactTypeVerificationReport = domain.ArtifactKindVerificationReport
	ArtifactTypeCommandTranscript  = domain.ArtifactKindCommandTranscript
)

type Evidence struct {
	Artifact domain.Artifact
	Content  []byte
}

type Outcome string

const (
	OutcomePassed Outcome = "passed"
	OutcomeFailed Outcome = "failed"
)

var AllOutcomes = []Outcome{OutcomePassed, OutcomeFailed}

func (o Outcome) valid() bool {
	switch o {
	case OutcomePassed, OutcomeFailed:
		return true
	default:
		return false
	}
}

type Step struct {
	Argv            []string                  `json:"argv"`
	Room            ExecutionClass            `json:"room,omitempty"`
	History         bool                      `json:"history,omitempty"`
	IsolationClass  domain.RunnerBackendClass `json:"isolation_class,omitempty"`
	ExecutionHostID domain.ExecutionHostID    `json:"execution_host_id,omitempty"`
	BuildCache      *StepBuildCache           `json:"build_cache,omitempty"`
	ExitCode        int                       `json:"exit_code"`
	OutputTruncated bool                      `json:"output_truncated"`
	NotApplicable   *NotApplicableProof       `json:"not_applicable,omitempty"`
}

func (s Step) placement() Placement {
	return Placement{IsolationClass: s.IsolationClass, ExecutionHostID: s.ExecutionHostID}
}

type Report struct {
	HeadSHA             string        `json:"head_sha"`
	BaseSHA             string        `json:"base_sha"`
	EvaluatedSHA        string        `json:"evaluated_sha,omitempty"`
	HistoryBaseSHA      string        `json:"history_base_sha,omitempty"`
	RecipePath          string        `json:"recipe_path"`
	RecipeDigest        domain.Digest `json:"recipe_digest"`
	Outcome             Outcome       `json:"outcome"`
	Steps               []Step        `json:"steps"`
	Findings            []Finding     `json:"findings"`
	TranscriptTruncated bool          `json:"transcript_truncated"`
}

func ParseReport(raw []byte) (Report, error) {
	var rep Report
	if err := strictjson.Decode(raw, &rep, strictjson.RejectInvalidUTF8, strictjson.NoLimit); err != nil {
		return Report{}, fmt.Errorf("parse verification report: %w", err)
	}
	if !rep.Outcome.valid() || rep.HeadSHA == "" || rep.RecipeDigest == "" {
		return Report{}, fmt.Errorf("verification report lacks a valid outcome, head, or recipe")
	}
	for i, finding := range rep.Findings {
		if !finding.Kind.valid() {
			return Report{}, fmt.Errorf("verification report finding %d has unknown kind %q", i, finding.Kind)
		}
	}
	if rep.EvaluatedSHA != "" && (rep.BaseSHA == "" || rep.EvaluatedSHA == rep.HeadSHA || rep.EvaluatedSHA == rep.BaseSHA) {
		return Report{}, fmt.Errorf("verification report's evaluated commit is not a merge of its head into its base")
	}
	for i, step := range rep.Steps {
		if len(step.Argv) == 0 || step.Argv[0] == "" {
			return Report{}, fmt.Errorf("verification report has an empty command")
		}
		if step.History && rep.HistoryBaseSHA == "" {
			return Report{}, fmt.Errorf("verification report step %d had history but the report names no history base", i)
		}
		if step.Room != "" && !step.Room.valid() {
			return Report{}, fmt.Errorf("verification report step %d names unknown room %q", i, step.Room)
		}
		if placed := step.placement(); placed != (Placement{}) && (!placed.valid() || step.NotApplicable != nil) {
			return Report{}, fmt.Errorf("verification report step %d names a partial or unknown placement, or one for a command that didn't run", i)
		}
		if cache := step.BuildCache; cache != nil && (!cache.valid() || step.NotApplicable != nil) {
			return Report{}, fmt.Errorf("verification report step %d names a malformed build cache, or one for a command that didn't run", i)
		}
		if skip := step.NotApplicable; skip != nil &&
			(step.ExitCode != 0 || step.OutputTruncated || step.History || !skip.valid()) {
			return Report{}, fmt.Errorf("verification report step %d is not applicable but claims a run or a malformed proof", i)
		}
	}
	canonical, err := json.MarshalIndent(rep, "", "  ")
	if err != nil {
		return Report{}, err
	}
	if !bytes.Equal(append(canonical, '\n'), raw) {
		return Report{}, fmt.Errorf("verification report is not canonical")
	}
	for i := range rep.Steps {
		if rep.Steps[i].Room == "" {
			rep.Steps[i].Room = ClassProjectImage
		}
	}
	return rep, nil
}

func buildEvidence(opts Options, recipeDigest domain.Digest, rep Report, transcript []byte) ([]Evidence, error) {
	reportBytes, err := json.MarshalIndent(rep, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("marshal verification report: %w", err)
	}
	reportBytes = append(reportBytes, '\n')
	var out []Evidence
	for _, e := range []struct {
		artifactType domain.ArtifactKind
		mediaType    domain.EvidenceMediaType
		content      []byte
	}{
		{ArtifactTypeVerificationReport, domain.EvidenceMediaApplicationJSON, reportBytes},
		{ArtifactTypeCommandTranscript, domain.EvidenceMediaTextPlain, transcript},
	} {
		digest := contentDigest(e.content)
		artifact, err := domain.NewArtifact(domain.ArtifactInput{
			ID:     domain.ArtifactID(string(e.artifactType) + ":" + string(opts.InvocationID) + ":" + string(digest)),
			Type:   e.artifactType,
			Digest: digest,
			Provenance: domain.Provenance{
				ProducerClass:            domain.ProducerVerifier,
				ProducerInvocationID:     opts.InvocationID,
				HeadBinding:              domain.HeadBound,
				SourceHeadSHA:            opts.HeadSHA,
				VerificationRecipeDigest: &recipeDigest,
				SensitivityClass:         domain.SensitivityNormal,
			},
			Metadata: domain.EvidenceMetadata{
				MediaType:    e.mediaType,
				SizeBytes:    int64(len(e.content)),
				CreatedAt:    opts.Now,
				Source:       domain.EvidenceSourceRun,
				Availability: domain.EvidenceAvailable,
			},
		}, opts.ApprovedRecipes)
		if err != nil {
			return nil, err
		}
		out = append(out, Evidence{Artifact: artifact, Content: e.content})
	}
	return out, nil
}

func contentDigest(content []byte) domain.Digest {
	sum := sha256.Sum256(content)
	return domain.Digest(contentaddr.Format(sum[:]))
}
