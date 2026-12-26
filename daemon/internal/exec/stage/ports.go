package stage

import (
	"context"
	"errors"
	"io"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/acp"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/export"
	"github.com/freeside-ai/freeside/daemon/internal/importer"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
)

type Provider interface {
	HandoffSpec(context.Context, ProviderHandoffInput) (runnerio.HandoffSpec, error)
	RenderPrompt(ProviderPromptInputs) (string, error)
	PromptDelivery() PromptDelivery
	RunID(domain.InvocationID) string
	Workspace(domain.InvocationID) string
	PrepareFailedStatus() int
}

type PromptDelivery string

const (
	PromptFileV8           PromptDelivery = "file_v8"
	PromptCodexCordonV1    PromptDelivery = "codex_cordon_v1"
	PromptAntigravityACPV1 PromptDelivery = runnerio.AntigravityACPPromptDelivery
)

var AllPromptDeliveries = []PromptDelivery{PromptFileV8, PromptCodexCordonV1, PromptAntigravityACPV1}

func (d PromptDelivery) valid() bool {
	switch d {
	case PromptFileV8, PromptCodexCordonV1, PromptAntigravityACPV1:
		return true
	default:
		return false
	}
}

type NamedProvider interface {
	DisplayName() string
}

type ExportCompletionValidator interface {
	ValidateExportCompletion(evidenceDir string, evidence export.EvidenceManifest) error
}

type HarnessAuthority interface {
	AdmittedHarness(context.Context, domain.InvocationID, exec.StartSpec) (domain.HarnessClientKind, error)
}

type UsageExtractor interface {
	ExtractUsage(
		evidenceDir string,
		evidence export.EvidenceManifest,
		observedAt time.Time,
	) ([]exec.UsageMeasurement, *exec.ClaudeUsageCapture, error)
}

type QuotaRefusalClassifier interface {
	ClassifyQuotaRefusal(transcript []byte) *domain.QuotaRefusal
}

type FailureUsageExtractor interface {
	ExtractFailureUsage(transcript []byte, observedAt time.Time) []exec.UsageMeasurement
}

type TurnUsageExtractor interface {
	ExtractTurnUsage(turns []acp.TurnResult, observedAt time.Time) []exec.UsageMeasurement
}

type ProviderHandoffInput struct {
	InvocationID   domain.InvocationID
	RunID          string
	Spec           exec.StartSpec
	Seed           string
	Prompt         string
	PromptDelivery PromptDelivery
	Instructions   runnerio.VendorInstructions
	Preparation    []string
}

type CredentialMountPolicy struct {
	Target   string
	Manifest runnerio.CredentialManifestPolicy
	Writable bool
}

type ProviderPromptInputs struct {
	Delivery       PromptDelivery
	RunnerClass    domain.RunnerBackendClass
	Specification  []byte
	PromptPackage  []byte
	Policy         []byte
	PriorArtifacts [][]byte
	Attachments    []domain.StageInputAttachment
	ProtectedPaths []string
	Instructions   runnerio.VendorInstructions
}

func InputFilesFor(spec exec.StartSpec) []runnerio.InputFile {
	if spec.StageInputs == nil || len(spec.StageInputs.Attachments) == 0 {
		return nil
	}
	files := make([]runnerio.InputFile, len(spec.StageInputs.Attachments))
	for i, a := range spec.StageInputs.Attachments {
		files[i] = runnerio.InputFile{Name: a.Name, Digest: a.Digest, SizeBytes: a.SizeBytes}
	}
	return files
}

type WardLauncher interface {
	Handoff(ctx context.Context, hs runnerio.HandoffSpec) (*runnerio.HandoffResult, error)
}

type Gate interface {
	HandoffStarted(ctx context.Context, runID string) (bool, error)
	RequestCancellation(ctx context.Context, runID string) error
	Recover(ctx context.Context, runID string, hs runnerio.HandoffSpec) (*runnerio.RecoveryResult, error)
	AuthenticateReleasedExport(ctx context.Context, runID, exportDir string) error
	ReleaseFinishedHandoffs(ctx context.Context, runIDs []string)
	ReadLiveTranscript(ctx context.Context, runID string, offset int64, maxBytes int) ([]byte, error)
}

type CordonGate interface {
	PreJob(ctx context.Context, id domain.InvocationID) error
	Launch(ctx context.Context, launch CordonLaunch) (CordonEnd, error)
	Export(ctx context.Context, req CordonExportRequest) (CordonExport, error)
	Started(ctx context.Context, runID string) (bool, error)
	RequestCancellation(ctx context.Context, runID string) error
	Recover(ctx context.Context, req CordonExportRequest) (CordonRecovery, error)
	AuthenticateReleasedExport(ctx context.Context, runID, dir string, writer *runnerio.ACPWriterLaunch) error
	ReleaseFinished(ctx context.Context, runIDs []string)
	SendMessage(ctx context.Context, runID string, ordinal int64, commandID, text string) error
	ReadLiveTranscript(ctx context.Context, runID string, offset int64, maxBytes int) ([]byte, error)
}

var (
	ErrCordonNoRun       = errors.New("cordon run not found")
	ErrCordonDetached    = errors.New("cordon detached")
	ErrCordonHostLost    = errors.New("cordon host declared lost")
	ErrCordonEndUnproven = errors.New("cordon run end unproven")
	ErrCordonCanceled    = errors.New("cordon run canceled")
	ErrCordonRunEnded    = errors.New("cordon run ended")
	ErrCordonInputClosed = errors.New("cordon run input closed")
	ErrCordonNotStreamed = errors.New("cordon run input not streamed")
	ErrCordonNotTaken    = errors.New("cordon run did not take the message")
	ErrCordonNotStarted  = errors.New("cordon run not started")
)

type CordonExportRefusal struct {
	Reason string
	Err    error
	Writer *runnerio.ACPWriterEvidence
}

func (e *CordonExportRefusal) Error() string { return "cordon export refused: " + e.Reason }

func (e *CordonExportRefusal) Unwrap() error { return e.Err }

type CordonLaunch struct {
	InvocationID   domain.InvocationID
	RunID          string
	Base           domain.BaseRevision
	Prompt         []byte
	Instructions   runnerio.VendorInstructions
	Args           []string
	Inputs         []runnerio.InputFile
	AskUsage       bool
	Writer         *runnerio.ACPWriterLaunch
	ProtectedPaths []string
}

type CordonExportRequest struct {
	RunID      string
	Transcript export.EvidenceSource
	Sources    []export.EvidenceSource
	Writer     *runnerio.ACPWriterLaunch
}

type CordonExport struct {
	Dir               string
	Manifest          export.Manifest
	Evidence          export.EvidenceManifest
	EvidencePresent   bool
	CommitPlanPresent bool
	BaseSHA           string
}

type CordonEndedBy string

const (
	CordonEndedByExited   CordonEndedBy = "exited"
	CordonEndedByCanceled CordonEndedBy = "canceled"
	CordonEndedByStalled  CordonEndedBy = "stalled"
	CordonEndedByLost     CordonEndedBy = "lost"
)

var AllCordonEndedBy = []CordonEndedBy{
	CordonEndedByExited, CordonEndedByCanceled, CordonEndedByStalled, CordonEndedByLost,
}

func (e CordonEndedBy) valid() bool {
	switch e {
	case CordonEndedByExited, CordonEndedByCanceled, CordonEndedByStalled, CordonEndedByLost:
		return true
	default:
		return false
	}
}

type CordonEnd struct {
	EndedBy  CordonEndedBy
	ExitCode int
	Failure  *runnerio.FailureEvidence
	Writer   *runnerio.ACPWriterEvidence
}

type CordonRecoveryOutcome string

const (
	CordonRecoveryExported CordonRecoveryOutcome = "exported"
	CordonRecoveryFailed   CordonRecoveryOutcome = "failed"
	CordonRecoveryCanceled CordonRecoveryOutcome = "canceled"
	CordonRecoveryLost     CordonRecoveryOutcome = "lost"
)

var AllCordonRecoveryOutcomes = []CordonRecoveryOutcome{
	CordonRecoveryExported, CordonRecoveryFailed, CordonRecoveryCanceled, CordonRecoveryLost,
}

func (o CordonRecoveryOutcome) valid() bool {
	switch o {
	case CordonRecoveryExported, CordonRecoveryFailed, CordonRecoveryCanceled, CordonRecoveryLost:
		return true
	default:
		return false
	}
}

type CordonRecovery struct {
	Outcome CordonRecoveryOutcome
	End     CordonEnd
	Reason  string
	Export  CordonExport
}

type CordonLaunchProvider interface {
	CordonLaunch(ctx context.Context, in ProviderHandoffInput) (CordonLaunch, CordonExportRequest, error)
}

type Seeder interface {
	FetchBase(ctx context.Context, repo, baseRef, baseSHA, dir string) error
	FetchBaseWorktree(ctx context.Context, repo, baseRef, baseSHA, dir string) error
}

type ExportRecorder interface {
	RecordExecutionExport(
		ctx context.Context,
		export domain.ExecutionExport,
		replay ExecutionReplay,
	) error
	LookupExecutionExport(
		ctx context.Context, id domain.InvocationID,
	) (domain.ExecutionExport, bool, error)
	LookupExecutionExportRecord(
		ctx context.Context, id domain.InvocationID,
	) (domain.ExecutionExport, bool, error)
}

type ImportStartRecorder interface {
	RecordCurrentImportStart(context.Context, domain.CurrentImportStart) error
	LookupCurrentImportStart(
		context.Context, domain.InvocationID,
	) (domain.CurrentImportStart, bool, error)
}

type LaunchPromptRecorder interface {
	RecordLaunchPromptBinding(context.Context, domain.LaunchPromptBinding) error
	ReplaceLaunchPromptBinding(context.Context, domain.LaunchPromptBinding) error
	LookupLaunchPromptBinding(
		context.Context, domain.InvocationID,
	) (domain.LaunchPromptBinding, bool, error)
}

type OutcomeRecorder interface {
	RecordExecutionOutcome(context.Context, domain.ExecutionOutcome) error
	LookupExecutionOutcome(
		context.Context, domain.InvocationID,
	) (domain.ExecutionOutcome, bool, error)
	LookupExecutionOutcomeRecord(
		context.Context, domain.InvocationID,
	) (domain.ExecutionOutcome, bool, error)
	RecordExportRejection(context.Context, domain.ExportRejection) error
	LookupExportRejection(
		context.Context, domain.InvocationID,
	) (domain.ExportRejection, bool, error)
}

var ErrAuthorityUnavailable = errors.New("stage admission authority is unavailable")

type AdmissionAuthority interface {
	AuthenticateAdmission(context.Context, domain.InvocationID, exec.StartSpec) error
	AuthenticateStart(context.Context, domain.InvocationID, exec.StartSpec) error
	AuthenticateCollect(context.Context, domain.InvocationID, exec.StartSpec) error
	AuthenticateImport(context.Context, domain.InvocationID, exec.StartSpec) error
	ImportOptions(context.Context, domain.InvocationID, exec.StartSpec, importer.Options) (importer.Options, error)
	ImportOptionsRecord(context.Context, domain.InvocationID, exec.StartSpec, importer.Options) (importer.Options, error)
	ProtectedPatterns(context.Context, domain.InvocationID, exec.StartSpec) ([]string, error)
}

type Artifacts interface {
	PutBlob(ctx context.Context, digest domain.Digest, body []byte) error
	PutBlobBatch(ctx context.Context, visit func(put func(domain.Digest, io.Reader) error) error) error
	RecordClaims(ctx context.Context, id domain.InvocationID, claims []domain.AgentClaim) error
	LookupClaims(ctx context.Context, id domain.InvocationID) (claims []domain.AgentClaim, found bool, err error)
}
