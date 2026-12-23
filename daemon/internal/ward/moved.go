package ward

import (
	"context"
	"io/fs"
	"os"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/reviewjournal"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
)

const (
	ReviewFindingsJSONSchema = reviewjournal.ReviewFindingsJSONSchema
	reviewFindingsJSONSchema = reviewjournal.ReviewFindingsJSONSchema

	MaxReviewEventsBytes = reviewjournal.MaxReviewEventsBytes
	MaxReviewResultBytes = reviewjournal.MaxReviewResultBytes

	codexProductionReviewPromptVersion = reviewjournal.CodexProductionReviewPromptVersion
	maxCodexReviewPromptBytes          = reviewjournal.MaxCodexReviewPromptBytes
	codexReviewAccessFailureExitStatus = reviewjournal.CodexReviewAccessFailureExitStatus

	CodexHomeTarget                 = reviewjournal.CodexHomeTarget
	CodexAuthFileTarget             = reviewjournal.CodexAuthFileTarget
	CodexInstructionTarget          = reviewjournal.CodexInstructionTarget
	codexReviewSnapshotTarget       = reviewjournal.CodexReviewSnapshotTarget
	codexReviewSnapshotAuthName     = reviewjournal.CodexReviewSnapshotAuthName
	codexReviewSnapshotInstrName    = reviewjournal.CodexReviewSnapshotInstrName
	codexReviewSnapshotAuthSource   = reviewjournal.CodexReviewSnapshotAuthSource
	codexReviewSnapshotInstrSource  = reviewjournal.CodexReviewSnapshotInstrSource
	codexReviewOutputDir            = reviewjournal.CodexReviewOutputDir
	codexReviewResultPath           = reviewjournal.CodexReviewResultPath
	codexReviewEventsPath           = reviewjournal.CodexReviewEventsPath
	codexReviewStatusPath           = reviewjournal.CodexReviewStatusPath
	codexReviewSchemaPath           = reviewjournal.CodexReviewSchemaPath
	claudeReviewConfigTarget        = reviewjournal.ClaudeReviewConfigTarget
	claudeReviewHome                = reviewjournal.ClaudeReviewHome
	claudeReviewSnapshotTokenName   = reviewjournal.ClaudeReviewSnapshotTokenName
	claudeReviewSnapshotInstrName   = reviewjournal.ClaudeReviewSnapshotInstrName
	claudeReviewSnapshotTokenSource = reviewjournal.ClaudeReviewSnapshotTokenSource
	claudeReviewSnapshotInstrSource = reviewjournal.ClaudeReviewSnapshotInstrSource
)

var (
	ErrCodexReviewOutcomeNotFound = reviewjournal.ErrCodexReviewOutcomeNotFound
	ErrCodexReviewRequestRejected = reviewjournal.ErrCodexReviewRequestRejected
	ErrCodexReviewOutcomeRejected = reviewjournal.ErrCodexReviewOutcomeRejected
	ErrCodexReviewOperational     = reviewjournal.ErrCodexReviewOperational
)

type (
	CodexReviewCollection           = reviewjournal.CodexReviewCollection
	CodexReviewRetainedCollection   = reviewjournal.CodexReviewRetainedCollection
	CodexReviewInstructionArtifacts = reviewjournal.CodexReviewInstructionArtifacts
	CodexReviewSourceOutcome        = reviewjournal.CodexReviewSourceOutcome
	RoutedReviewProvider            = reviewjournal.RoutedReviewProvider
)

func (c CodexReviewConfig) Configuration() reviewjournal.ReviewConfiguration {
	return reviewjournal.ReviewConfiguration{
		WorkspaceTarget: c.WorkspaceTarget, ProviderEndpoints: c.ProviderEndpoints,
		ApprovedImage: c.ApprovedImage, ObserverImage: c.ObserverImage,
		Model: c.Model, ReasoningEffort: c.ReasoningEffort,
		AccessTokenLifetimeFloor:    c.AccessTokenLifetimeFloor,
		AccessTokenRefreshThreshold: c.AccessTokenRefreshThreshold,
	}
}

func LookupRoutedReviewProvider(client domain.HarnessClientKind) (RoutedReviewProvider, bool) {
	return reviewjournal.LookupRoutedReviewProvider(client)
}

func CodexReviewConfigurationDigest(
	cfg CodexReviewConfig, workspaceSizeMB int64, authMode CodexAuthMode,
	authIdentityID domain.AuthIdentityID, costOwner string,
) (domain.Digest, error) {
	return reviewjournal.CodexReviewConfigurationDigest(
		cfg.Configuration(), workspaceSizeMB, authMode, authIdentityID, costOwner)
}

func ClaudeReviewConfigurationDigest(
	cfg CodexReviewConfig, workspaceSizeMB int64, authMode CodexAuthMode,
	authIdentityID domain.AuthIdentityID, costOwner string,
) (domain.Digest, error) {
	return reviewjournal.ClaudeReviewConfigurationDigest(
		cfg.Configuration(), workspaceSizeMB, authMode, authIdentityID, costOwner)
}

func ProductionReviewPromptIdentity() (name string, digest domain.Digest) {
	return reviewjournal.ProductionReviewPromptIdentity()
}

func ValidateCodexReviewModelConfiguration(model, reasoningEffort string) error {
	return reviewjournal.ValidateCodexReviewModelConfiguration(model, reasoningEffort)
}

func CodexReviewResultEvidence(
	result exec.ReviewResult, collectionEvidence domain.Digest,
) (domain.Digest, error) {
	return reviewjournal.CodexReviewResultEvidence(result, collectionEvidence)
}

func ClaudeReviewPromptWithInputsAt(req exec.ReviewRequest, inputDir string) string {
	return reviewjournal.ClaudeReviewPromptWithInputsAt(req, inputDir)
}

func CodexReviewPromptWithInputsAt(req exec.ReviewRequest, inputDir string) string {
	return reviewjournal.CodexReviewPromptWithInputsAt(req, inputDir)
}

func NormalizeCodexReview(
	id domain.InvocationID, req exec.ReviewRequest, collection CodexReviewCollection, now func() time.Time,
) CodexReviewSourceOutcome {
	return reviewjournal.NormalizeCodexReview(id, req, collection, now)
}

func NormalizeClaudeReview(
	id domain.InvocationID, req exec.ReviewRequest, collection CodexReviewCollection, now func() time.Time,
) CodexReviewSourceOutcome {
	return reviewjournal.NormalizeClaudeReview(id, req, collection, now)
}

func CodexReviewUsage(events []byte, observedAt time.Time) []exec.UsageMeasurement {
	return reviewjournal.CodexReviewUsage(events, observedAt)
}

func ClaudeReviewUsage(events []byte, observedAt time.Time) []exec.UsageMeasurement {
	return reviewjournal.ClaudeReviewUsage(events, observedAt)
}

func CodexReviewTerminalFailure(events []byte) string {
	return reviewjournal.CodexReviewTerminalFailure(events)
}

func CodexReviewFinalMessage(events []byte) []byte {
	return reviewjournal.CodexReviewFinalMessage(events)
}

func ClaudeReviewStructuredOutput(events []byte) []byte {
	return reviewjournal.ClaudeReviewStructuredOutput(events)
}

func ReconstructReviewInstructions(
	ctx context.Context, artifacts CodexReviewInstructionArtifacts, binding exec.ReviewInstructionBinding,
) ([]byte, domain.ReviewFailureClass, error) {
	return reviewjournal.ReconstructReviewInstructions(ctx, artifacts, binding)
}

func SameReviewInstructionBinding(a, b exec.ReviewInstructionBinding) bool {
	return reviewjournal.SameReviewInstructionBinding(a, b)
}

func DecodeRetainedCodexReview(binding domain.ReviewRequestRecord, requestBody []byte, requestDigest, state string, body []byte, bodyDigest string, journalBindingBody []byte, journalBindingDigest string) (CodexReviewSourceOutcome, error) {
	return reviewjournal.DecodeRetainedCodexReview(binding, requestBody, requestDigest, state, body, bodyDigest, journalBindingBody, journalBindingDigest)
}

func DecodeRetainedCodexReviewRequestFacts(binding domain.ReviewRequestRecord, body []byte, digest string) (domain.ReviewRequestRecord, error) {
	return reviewjournal.DecodeRetainedCodexReviewRequestFacts(binding, body, digest)
}

func collectionEvidence(provider reviewProvider, c CodexReviewRetainedCollection) domain.Digest {
	return reviewjournal.CollectionEvidence(provider, c)
}

func classifyCodexInstructionMaterializationFailure(err error) domain.ReviewFailureClass {
	return reviewjournal.ClassifyCodexInstructionMaterializationFailure(err)
}

func classifyReviewTerminalFailure(
	provider reviewProvider, result, events []byte,
) (domain.ReviewFailureClass, string) {
	return reviewjournal.ClassifyReviewTerminalFailure(provider, result, events)
}

func RejectDuplicateJSONKeys(out []byte) error { return strictjson.RejectDuplicateJSONKeys(out) }

const (
	BackendName                   = runnerio.BackendName
	InputFilesTarget              = runnerio.InputFilesTarget
	MaxPromptFileBytes            = runnerio.MaxPromptFileBytes
	PromptFileTarget              = runnerio.PromptFileTarget
	PromptFilePath                = runnerio.PromptFilePath
	instructionCompositionVersion = runnerio.InstructionCompositionVersion
	instructionSourceAbsent       = runnerio.InstructionSourceAbsent
	instructionFileName           = runnerio.InstructionFileName
	MinSetupTokenBytes            = runnerio.MinSetupTokenBytes
	MaxSetupTokenBytes            = runnerio.MaxSetupTokenBytes
	setupTokenPrefix              = runnerio.SetupTokenPrefix
	maxCodexAuthSnapshotBytes     = runnerio.MaxCodexAuthSnapshotBytes
	codexAuthRefreshEndpoint      = runnerio.CodexAuthRefreshEndpoint
	codexAuthRefreshClientID      = runnerio.CodexAuthRefreshClientID
	redactedCodexAccessSnapshot   = runnerio.RedactedCodexAccessSnapshot
	MaxFailureTranscriptBytes     = runnerio.MaxFailureTranscriptBytes
	WriterTranscriptPath          = runnerio.WriterTranscriptPath
	ClaudeConfigRootTarget        = runnerio.ClaudeConfigRootTarget
	ClaudeContinuityTarget        = runnerio.ClaudeContinuityTarget
	ClaudeSessionScratchTarget    = runnerio.ClaudeSessionScratchTarget
	WriterAgentUID                = runnerio.WriterAgentUID
	WriterAgentGID                = runnerio.WriterAgentGID
	WriterNoncePlaceholder        = runnerio.WriterNoncePlaceholder
	minContainerMemoryMiB         = runnerio.MinContainerMemoryMiB
	PolicyWriterCPUs              = runnerio.PolicyWriterCPUs
	PolicyWriterMemoryMiB         = runnerio.PolicyWriterMemoryMiB
	PolicyVerificationCPUs        = runnerio.PolicyVerificationCPUs
	PolicyVerificationMemoryMiB   = runnerio.PolicyVerificationMemoryMiB
	RuntimeNone                   = runnerio.RuntimeNone
)

const (
	CheckCredentialSeparation   = runnerio.CheckCredentialSeparation
	CheckControlPlaneIsolation  = runnerio.CheckControlPlaneIsolation
	CheckWriterTermination      = runnerio.CheckWriterTermination
	CheckExporterAllowlist      = runnerio.CheckExporterAllowlist
	CheckInExporterVerification = runnerio.CheckInExporterVerification
	CheckExportVerification     = runnerio.CheckExportVerification
	CheckTeardown               = runnerio.CheckTeardown
	CheckWriterVolumeExclusion  = runnerio.CheckWriterVolumeExclusion
	CheckCredentialContainment  = runnerio.CheckCredentialContainment
	CheckSameVMRefutation       = runnerio.CheckSameVMRefutation
	CheckPreJobProbe            = runnerio.CheckPreJobProbe
	CheckNetworklessExport      = runnerio.CheckNetworklessExport
	CheckAgentEgress            = runnerio.CheckAgentEgress
	CheckWorkspaceSeeding       = runnerio.CheckWorkspaceSeeding
	CheckObservedBaseIdentity   = runnerio.CheckObservedBaseIdentity
	CheckAuthStoreMutationLease = runnerio.CheckAuthStoreMutationLease
	CheckRecovery               = runnerio.CheckRecovery

	CodexAuthSubscription = runnerio.CodexAuthSubscription
	CodexAuthAPIKey       = runnerio.CodexAuthAPIKey
	CodexAuthSetupToken   = runnerio.CodexAuthSetupToken
	CodexAuthCLIHeld      = runnerio.CodexAuthCLIHeld

	RecoveryExported = runnerio.RecoveryExported
	RecoveryFailed   = runnerio.RecoveryFailed
	RecoveryCanceled = runnerio.RecoveryCanceled
	RecoveryLoss     = runnerio.RecoveryLoss

	CredentialManifestOpaque     = runnerio.CredentialManifestOpaque
	CredentialManifestSetupToken = runnerio.CredentialManifestSetupToken

	LaunchStateNone        = runnerio.LaunchStateNone
	LaunchStateClaudeClean = runnerio.LaunchStateClaudeClean

	InvocationStartup  = runnerio.InvocationStartup
	InvocationRecovery = runnerio.InvocationRecovery
	InvocationResume   = runnerio.InvocationResume

	RepositoryInstructionsTrustedBase = runnerio.RepositoryInstructionsTrustedBase

	SeedBlank        = runnerio.SeedBlank
	SeedBaseCheckout = runnerio.SeedBaseCheckout

	LaunchWriter       = runnerio.LaunchWriter
	LaunchReview       = runnerio.LaunchReview
	LaunchVerification = runnerio.LaunchVerification
	LaunchConformance  = runnerio.LaunchConformance
)

var (
	ErrCredentialStoreAbsent        = runnerio.ErrCredentialStoreAbsent
	ErrEnrollmentExists             = runnerio.ErrEnrollmentExists
	ErrLeaseWindowEnded             = runnerio.ErrLeaseWindowEnded
	ErrNoModelReport                = runnerio.ErrNoModelReport
	ErrModelReportRefused           = runnerio.ErrModelReportRefused
	ErrModelReportMalformed         = runnerio.ErrModelReportMalformed
	ErrModelReportCarriesCredential = runnerio.ErrModelReportCarriesCredential

	ErrInputBlobMismatch      = runnerio.ErrInputBlobMismatch
	ErrInvalidCodexReviewSpec = runnerio.ErrInvalidCodexReviewSpec
	ErrOutputScanRefused      = runnerio.ErrOutputScanRefused
	ErrNoLiveWriter           = runnerio.ErrNoLiveWriter
	ErrWriterFailed           = runnerio.ErrWriterFailed
	ErrInvalidJournalRecord   = runnerio.ErrInvalidJournalRecord
	ErrJournalRecordNotFound  = runnerio.ErrJournalRecordNotFound
	ErrConformance            = runnerio.ErrConformance
	errContentEvidence        = runnerio.ErrContentEvidence
	ErrInvalidHandoffSpec     = runnerio.ErrInvalidHandoffSpec
	ErrInvalidContainerSize   = runnerio.ErrInvalidContainerSize
	ErrLaunchSizePolicy       = runnerio.ErrLaunchSizePolicy

	AllChecks                       = runnerio.AllChecks
	AllCodexAuthModes               = runnerio.AllCodexAuthModes
	AllRecoveryOutcomes             = runnerio.AllRecoveryOutcomes
	AllCredentialManifestPolicies   = runnerio.AllCredentialManifestPolicies
	AllLaunchStatePolicies          = runnerio.AllLaunchStatePolicies
	AllInvocationBoundaries         = runnerio.AllInvocationBoundaries
	AllRepositoryInstructionSources = runnerio.AllRepositoryInstructionSources
	AllSeedModes                    = runnerio.AllSeedModes
	AllLaunchClasses                = runnerio.AllLaunchClasses

	runIDPattern             = runnerio.RunIDPattern
	digestPinnedImagePattern = runnerio.DigestPinnedImagePattern
	commitSHAPattern         = runnerio.CommitSHAPattern
	sha256HexPattern         = runnerio.SHA256HexPattern
)

type (
	InputFile                   = runnerio.InputFile
	InputBlobSource             = runnerio.InputBlobSource
	PromptFile                  = runnerio.PromptFile
	HandoffJournalInstructions  = runnerio.HandoffJournalInstructions
	SetupToken                  = runnerio.SetupToken
	CodexAuthMode               = runnerio.CodexAuthMode
	CodexAccessSnapshot         = runnerio.CodexAccessSnapshot
	codexAuthFile               = runnerio.CodexAuthFile
	OutputScanRefusal           = runnerio.OutputScanRefusal
	FailureEvidence             = runnerio.FailureEvidence
	MemoryPressure              = runnerio.MemoryPressure
	StallReport                 = runnerio.StallReport
	WriterSilence               = runnerio.WriterSilence
	Check                       = runnerio.Check
	ConformanceFailure          = runnerio.ConformanceFailure
	RecoveryOutcome             = runnerio.RecoveryOutcome
	RecoveryResult              = runnerio.RecoveryResult
	CredentialMount             = runnerio.CredentialMount
	CredentialManifestPolicy    = runnerio.CredentialManifestPolicy
	LaunchStatePolicy           = runnerio.LaunchStatePolicy
	AgentSpec                   = runnerio.AgentSpec
	InvocationBoundary          = runnerio.InvocationBoundary
	RepositoryInstructionSource = runnerio.RepositoryInstructionSource
	InvocationInstructionPolicy = runnerio.InvocationInstructionPolicy
	VendorInstructions          = runnerio.VendorInstructions
	SeedMode                    = runnerio.SeedMode
	WorkspaceSeed               = runnerio.WorkspaceSeed
	AuthStoreLeaseClaim         = runnerio.AuthStoreLeaseClaim
	HandoffSpec                 = runnerio.HandoffSpec
	HandoffResult               = runnerio.HandoffResult
	AuthStoreObservation        = runnerio.AuthStoreObservation
	EgressObservation           = runnerio.EgressObservation
	WorkspaceObservation        = runnerio.WorkspaceObservation
	LaunchClass                 = runnerio.LaunchClass
	ContainerSize               = runnerio.ContainerSize
	LaunchSizes                 = runnerio.LaunchSizes
	LaunchBound                 = runnerio.LaunchBound
	ModelReport                 = runnerio.ModelReport
	LineupProbeUsage            = runnerio.ProbeUsage
	UsageCollector              = runnerio.UsageCollector
	UsageCollectionRequest      = runnerio.UsageCollectionRequest
	UsageCollection             = runnerio.UsageCollection
	UsageThrottleError          = runnerio.UsageThrottleError
	EnrollmentBootstrap         = runnerio.EnrollmentBootstrap
	SetupTokenRead              = runnerio.SetupTokenRead
	SetupTokenIntegrity         = runnerio.SetupTokenIntegrity
)

func validateInputFiles(files []InputFile) error { return runnerio.ValidateInputFiles(files) }

func NewPromptFile(body []byte) *PromptFile { return runnerio.NewPromptFile(body) }

func ValidateClaudeHostInstructions(host VendorInstructions) error {
	return runnerio.ValidateClaudeHostInstructions(host)
}

func ComposeClaudeInstructions(baseDir string, host VendorInstructions) ([]byte, error) {
	return runnerio.ComposeClaudeInstructions(baseDir, host)
}

func composeClaudeBundle(baseDir string, host VendorInstructions) ([]byte, HandoffJournalInstructions, error) {
	return runnerio.ComposeClaudeBundle(baseDir, host)
}

func walkRoot(root *os.Root, visit func(string, fs.DirEntry) (bool, error)) error {
	return runnerio.WalkRoot(root, visit)
}

func NewSetupToken(value []byte) (SetupToken, error) { return runnerio.NewSetupToken(value) }

func NewCodexAccessSnapshot(body []byte) (CodexAccessSnapshot, error) {
	return runnerio.NewCodexAccessSnapshot(body)
}

func inspectCodexAuthSnapshot(mode CodexAuthMode, body []byte) (*time.Time, error) {
	return runnerio.InspectCodexAuthSnapshot(mode, body)
}

func inspectCodexHostAuth(mode CodexAuthMode, body []byte) (codexAuthFile, *time.Time, error) {
	return runnerio.InspectCodexHostAuth(mode, body)
}

func HandoffCheckFailureOf(err error) *domain.HandoffCheckFailure {
	return runnerio.HandoffCheckFailureOf(err)
}

func failf(c Check, format string, args ...any) error { return runnerio.Failf(c, format, args...) }

func failw(c Check, cause error, format string, args ...any) error {
	return runnerio.Failw(c, cause, format, args...)
}

func evidencef(c Check, format string, args ...any) error {
	return runnerio.Evidencef(c, format, args...)
}

func ClaudeInvocationInstructionPolicy() InvocationInstructionPolicy {
	return runnerio.ClaudeInvocationInstructionPolicy()
}

func VendorInstructionsFromStageInputs(inputs exec.StageInputs) (VendorInstructions, error) {
	return runnerio.VendorInstructionsFromStageInputs(inputs)
}

func DefaultLaunchSize(class LaunchClass) ContainerSize { return runnerio.DefaultLaunchSize(class) }

func ResolveLaunchSizes(keys []domain.PolicyKey, bound LaunchBound) (LaunchSizes, error) {
	return runnerio.ResolveLaunchSizes(keys, bound)
}

func VMOverheadMiB(runtimeVersion string) (int, bool) { return runnerio.VMOverheadMiB(runtimeVersion) }

func cleanAbs(p string) bool { return runnerio.CleanAbs(p) }

func copyPathSafe(p string) bool { return runnerio.CopyPathSafe(p) }

func cliSafe(s string) bool { return runnerio.CLISafe(s) }

func carriesAnySecretRun(text []byte, secrets [][]byte) bool {
	return runnerio.CarriesAnySecretRun(text, secrets)
}

func lineupProbeValue(v string) bool { return runnerio.LaunchOptionValue(v) }

func firstLine(b []byte) string { return runnerio.FirstLine(b) }

func lastLines(b []byte) string { return runnerio.LastLines(b) }
