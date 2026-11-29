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

// Artifact types the verifier emits. The verifier's evidence channel is
// its own account of the verification, never files gathered from the
// candidate workspace: under capture "none" these two artifacts are the
// entire channel, so a candidate-planted file has no path into
// evidence (§5.15: only verifier/daemon artifacts under an approved
// recipe enter evidence_snapshot).
const (
	// ArtifactTypeVerificationReport is the canonical JSON account:
	// head, recipe digest, per-step argv, room, and exit, outcome,
	// findings.
	ArtifactTypeVerificationReport = domain.ArtifactKindVerificationReport
	// ArtifactTypeCommandTranscript is the bounded combined output of
	// the recipe's commands.
	ArtifactTypeCommandTranscript = domain.ArtifactKindCommandTranscript
)

// Evidence is one emitted artifact with its content bytes. The caller
// persists the content (no blob store exists yet); the artifact's
// digest binds the two.
type Evidence struct {
	Artifact domain.Artifact
	Content  []byte
}

// Outcome is a verification's overall result. The zero value "" is
// invalid by design.
type Outcome string

const (
	// OutcomePassed: every recipe command that ran exited zero.
	OutcomePassed Outcome = "passed"
	// OutcomeFailed: a recipe command exited non-zero (or was killed,
	// e.g. by the per-command timeout); later commands did not run.
	OutcomeFailed Outcome = "failed"
)

// AllOutcomes lists every valid Outcome.
var AllOutcomes = []Outcome{OutcomePassed, OutcomeFailed}

// valid is the validity predicate; as a predicate it uses default.
func (o Outcome) valid() bool {
	switch o {
	case OutcomePassed, OutcomeFailed:
		return true
	default:
		return false
	}
}

// Step is one recipe command's account: what it did when it ran, or
// why it didn't.
type Step struct {
	Argv []string `json:"argv"`
	// Room is the execution class whose room ran the command. The
	// verifier always writes it. A report written before the field
	// existed has none, still parses, and keeps its artifact digest;
	// ParseReport reads its steps as project_image, the only room
	// there was.
	Room ExecutionClass `json:"room,omitempty"`
	// History records that the command asked for and got the
	// candidate's git history. Omitted otherwise, so a report from a
	// recipe that asks for none keeps its bytes.
	History bool `json:"history,omitempty"`
	// IsolationClass and ExecutionHostID are the placement of the room
	// that ran the command (PlacedRoom): the class its backend declares and
	// the host it ran on. Both are set or both omitted. They are omitted for
	// a command a plain Room ran and for one that didn't run, so a report
	// written before the fields existed keeps its bytes.
	IsolationClass  domain.RunnerBackendClass `json:"isolation_class,omitempty"`
	ExecutionHostID domain.ExecutionHostID    `json:"execution_host_id,omitempty"`
	// BuildCache names the build cache the command started with, or that
	// it started cold. Omitted for a command that didn't run and for one
	// whose room takes no cache, so a report written before the field
	// existed keeps its bytes.
	BuildCache *StepBuildCache `json:"build_cache,omitempty"`
	ExitCode   int             `json:"exit_code"`
	// OutputTruncated reports that this step's output was cut at a
	// byte cap, so the transcript is honest about being partial.
	OutputTruncated bool `json:"output_truncated"`
	// NotApplicable, when set, records that the command did not run
	// because no changed path can affect it (applicability.go): its exit
	// code is zero only because nothing ran, so a reader must check this
	// before reading the step as a pass. Omitted for a command that ran,
	// so a report written before the field existed keeps its bytes.
	NotApplicable *NotApplicableProof `json:"not_applicable,omitempty"`
}

// placement is the step's recorded placement, zero when it records none.
func (s Step) placement() Placement {
	return Placement{IsolationClass: s.IsolationClass, ExecutionHostID: s.ExecutionHostID}
}

// Report is the verification report's canonical JSON shape. It carries
// no timestamps, so the report bytes (and therefore the artifact
// digest) are a deterministic function of what was verified and what
// happened.
type Report struct {
	HeadSHA string `json:"head_sha"`
	BaseSHA string `json:"base_sha"`
	// EvaluatedSHA is the prospective merge of HeadSHA into BaseSHA
	// whose tree the recipe ran against. It is omitted when the head's
	// own tree was verified, so a report written before the field
	// existed still parses and keeps its artifact digest.
	EvaluatedSHA string `json:"evaluated_sha,omitempty"`
	// HistoryBaseSHA is the base a history command's range starts at:
	// the merge base of HeadSHA and BaseSHA. Set when any recipe command
	// the change set doesn't skip asks for history, whether or not a
	// failure stopped the run before it; omitted otherwise, so a report
	// from a recipe that asks for none keeps its bytes.
	HistoryBaseSHA string        `json:"history_base_sha,omitempty"`
	RecipePath     string        `json:"recipe_path"`
	RecipeDigest   domain.Digest `json:"recipe_digest"`
	Outcome        Outcome       `json:"outcome"`
	Steps          []Step        `json:"steps"`
	Findings       []Finding     `json:"findings"`
	// TranscriptTruncated reports that the transcript artifact was cut
	// at the transcript cap; the per-step flags cover only the room's
	// per-command cap, so without this a capped transcript would read
	// as complete.
	TranscriptTruncated bool `json:"transcript_truncated"`
}

// ParseReport accepts exactly the canonical artifact shape written by the
// verifier. The caller must separately bind these bytes to trusted evidence.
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
		// A skipped step ran nothing, so it has no exit, no output, and no
		// history; one that claims any of them, or whose proof is
		// malformed, is not the verifier's.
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
	// Read a pre-class step as the project image only after the canonical
	// check, which must compare the bytes as stored.
	for i := range rep.Steps {
		if rep.Steps[i].Room == "" {
			rep.Steps[i].Room = ClassProjectImage
		}
	}
	return rep, nil
}

// buildEvidence stamps the verifier's account as §5.15 evidence: both
// artifacts carry verifier provenance (producer class, invocation,
// head-bound head, recipe digest), and publish eligibility originates
// only in domain.NewArtifact against the approved-recipe set. Under an
// unapproved recipe the artifacts are emitted publish-ineligible, the
// fail-closed direction; forging the bit is structurally impossible
// from here.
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
			// Identity = type + invocation + content digest (§5.15 rule
			// 4's effectively-once discipline). The invocation must be
			// part of the name: two runs can emit byte-identical content
			// (a quiet transcript) while their provenance differs, and
			// the store persists immutably by ID, so a purely
			// content-derived name would make the later run's evidence
			// unstorable. Within one invocation the name stays
			// deterministic, so a replayed put is idempotent.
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
			// §5.15 rule 3 facts the daemon already knows at emission: the
			// validated media type and the exact byte length of the content
			// the digest names. Availability is a read-time fact the sync
			// projection recomputes from the blob store; a producer stamps
			// available because its bytes are stored before the item syncs.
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

// contentDigest is the sha256 content address of evidence bytes.
func contentDigest(content []byte) domain.Digest {
	sum := sha256.Sum256(content)
	return domain.Digest(contentaddr.Format(sum[:]))
}
