package cordonhost

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/freeside-ai/freeside/daemon/internal/cordon"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/export"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
)

var (
	ErrBuildMismatch = errors.New("cordonhost: the client and the launcher are different builds")
	ErrNoAnswer      = errors.New("cordonhost: the launcher gave no answer")
	ErrDesktopBusy   = fmt.Errorf("cordonhost: the host's desktop is in use: %w", ErrNoAnswer)
	ErrProtocol      = errors.New("cordonhost: protocol violation")
	ErrAnswerLost    = errors.New("cordonhost: the launcher's answer was lost after the request was sent")
)

type BuildMismatchError struct {
	Launcher string
	Client   string
}

func (e *BuildMismatchError) Error() string {
	return fmt.Sprintf("%v: the launcher is %q, the client %q", ErrBuildMismatch, e.Launcher, e.Client)
}

func (e *BuildMismatchError) Unwrap() error { return ErrBuildMismatch }

const maxFrame = 3 * runnerio.MaxFailureTranscriptBytes

const maxText = 4096

const MaxCheckOutputBytes = runnerio.MaxFailureTranscriptBytes

const MaxLiveTranscriptReadBytes = 1 << 20

type kind string

const (
	kindHello               kind = "hello"
	kindLaunch              kind = "launch"
	kindCheck               kind = "check"
	kindCancel              kind = "cancel"
	kindRecord              kind = "record"
	kindRecorded            kind = "recorded"
	kindStarted             kind = "started"
	kindRequestCancellation kind = "request_cancellation"
	kindRecover             kind = "recover"
	kindRecoverCheck        kind = "recover_check"
	kindReleaseFinished     kind = "release_finished"
	kindExport              kind = "export"
	kindFull                kind = "full"
	kindProbeBeforeJob      kind = "probe_before_job"
	kindDeviceHold          kind = "device_hold"
	kindLeftovers           kind = "leftovers"
	kindMessage             kind = "message"
	kindReadTranscript      kind = "read_transcript"
	kindAntigravityCall     kind = "antigravity_call"
	kindAntigravityWriter   kind = "antigravity_writer"
	kindReply               kind = "reply"
	kindMaintenance         kind = "maintenance"
	kindMaintenanceResult   kind = "maintenance_result"
)

var allKinds = []kind{
	kindHello, kindLaunch, kindCheck, kindCancel, kindRecord, kindRecorded, kindStarted, kindRequestCancellation,
	kindRecover, kindRecoverCheck, kindReleaseFinished, kindExport, kindFull, kindProbeBeforeJob, kindDeviceHold, kindLeftovers, kindMessage,
	kindReadTranscript, kindAntigravityCall, kindAntigravityWriter, kindReply, kindMaintenance, kindMaintenanceResult,
}

func (k kind) valid() bool {
	switch k {
	case kindHello, kindLaunch, kindCheck, kindCancel, kindRecord, kindRecorded, kindStarted, kindRequestCancellation,
		kindRecover, kindRecoverCheck, kindReleaseFinished, kindExport, kindFull, kindProbeBeforeJob, kindDeviceHold, kindLeftovers,
		kindMessage, kindReadTranscript, kindAntigravityCall, kindAntigravityWriter, kindReply, kindMaintenance, kindMaintenanceResult:
		return true
	default:
		return false
	}
}

type frame struct {
	Maintenance       *maintenanceBody          `json:"maintenance,omitempty"`
	MaintenanceResult *maintenanceResultBody    `json:"maintenance_result,omitempty"`
	Kind              kind                      `json:"kind"`
	Hello             *helloBody                `json:"hello,omitempty"`
	Launch            *launchBody               `json:"launch,omitempty"`
	Check             *checkBody                `json:"check,omitempty"`
	Recover           *exportRequestBody        `json:"recover,omitempty"`
	RecoverCheck      *recoverCheckBody         `json:"recover_check,omitempty"`
	Export            *exportRequestBody        `json:"export,omitempty"`
	ReadTranscript    *transcriptReadBody       `json:"read_transcript,omitempty"`
	Antigravity       *antigravityCallBody      `json:"antigravity,omitempty"`
	Writer            *antigravityWriterBody    `json:"antigravity_writer,omitempty"`
	RunID             string                    `json:"run_id,omitempty"`
	RunIDs            []string                  `json:"run_ids,omitempty"`
	RunnerClass       domain.RunnerBackendClass `json:"runner_class,omitempty"`
	Record            *recordBody               `json:"record,omitempty"`
	Recorded          *recordedBody             `json:"recorded,omitempty"`
	Message           *messageBody              `json:"message,omitempty"`
	Reply             *replyBody                `json:"reply,omitempty"`
}

type helloBody struct {
	MaintenanceVersion int                    `json:"maintenance_version,omitempty"`
	MaintenanceHost    domain.ExecutionHostID `json:"maintenance_host,omitempty"`
	Challenge          string                 `json:"challenge,omitempty"`
	LauncherBuild      string                 `json:"launcher_build"`
	Launcher           string                 `json:"launcher,omitempty"`
	Configurations     []configurationBody    `json:"configurations,omitempty"`
	Account            *Account               `json:"account,omitempty"`
	Facts              *factsBody             `json:"facts,omitempty"`
	MemoryPressure     *int                   `json:"memory_pressure,omitempty"`
}

type configurationBody struct {
	RunnerClass domain.RunnerBackendClass `json:"runner_class"`
	Digest      domain.Digest             `json:"digest"`
}

type Account struct {
	Name string `json:"name"`
	UID  int    `json:"uid"`
}

type factsBody struct {
	ScreenRecording bool `json:"screen_recording"`
	Accessibility   bool `json:"accessibility"`
	DesktopSession  bool `json:"desktop_session"`
	Console         bool `json:"console"`
	Covered         bool `json:"covered"`
}

type launchBody struct {
	RunnerClass  domain.RunnerBackendClass   `json:"runner_class,omitempty"`
	RunID        string                      `json:"run_id"`
	Repository   string                      `json:"repository"`
	BaseRef      string                      `json:"base_ref"`
	BaseSHA      string                      `json:"base_sha"`
	Prompt       []byte                      `json:"prompt"`
	Instructions runnerio.VendorInstructions `json:"instructions"`
	Args         []string                    `json:"args"`
	Token        []byte                      `json:"token"`
	RequireProof bool                        `json:"require_proof"`
	Inputs       []inputBody                 `json:"inputs,omitempty"`
	AskUsage     bool                        `json:"ask_usage,omitempty"`
}

type inputBody struct {
	Name      domain.TaskAttachmentName `json:"name"`
	Digest    domain.Digest             `json:"digest"`
	SizeBytes int64                     `json:"size_bytes"`
}

type checkBody struct {
	RunnerClass    domain.RunnerBackendClass `json:"runner_class,omitempty"`
	RunID          string                    `json:"run_id"`
	Repository     string                    `json:"repository"`
	BaseRef        string                    `json:"base_ref"`
	BaseSHA        string                    `json:"base_sha"`
	Argv           []string                  `json:"argv"`
	MaxOutputBytes int64                     `json:"max_output_bytes"`
	RequireProof   bool                      `json:"require_proof"`
}

func wireClass(class domain.RunnerBackendClass) domain.RunnerBackendClass {
	if class == domain.BackendCordonedHostProcess {
		return ""
	}
	return class
}

func requestClass(wire domain.RunnerBackendClass) domain.RunnerBackendClass {
	if wire == "" {
		return domain.BackendCordonedHostProcess
	}
	return wire
}

type transcriptReadBody struct {
	RunID    string `json:"run_id"`
	Offset   int64  `json:"offset"`
	MaxBytes int    `json:"max_bytes"`
}

type antigravityCallBody struct {
	Home         string                      `json:"home"`
	Operation    cordon.AntigravityOperation `json:"operation"`
	RequireProof bool                        `json:"require_proof"`
}

type antigravityWriterBody struct {
	Launch         runnerio.ACPWriterLaunch `json:"launch"`
	Prompt         []byte                   `json:"prompt"`
	Home           string                   `json:"home"`
	RequireProof   bool                     `json:"require_proof"`
	Inputs         []inputBody              `json:"inputs,omitempty"`
	ProtectedPaths []string                 `json:"protected_paths"`
}

type antigravityAnswerBody struct {
	ExitCode  int    `json:"exit_code"`
	Stdout    []byte `json:"stdout"`
	Truncated bool   `json:"truncated"`
	SignedOut bool   `json:"signed_out"`
}

type recoverCheckBody struct {
	RunID          string `json:"run_id"`
	MaxOutputBytes int64  `json:"max_output_bytes"`
}

type messageBody struct {
	RunID     string `json:"run_id"`
	Ordinal   int64  `json:"ordinal"`
	CommandID string `json:"command_id"`
	Text      string `json:"text"`
}

type exportRequestBody struct {
	RunID      string                  `json:"run_id"`
	Transcript export.EvidenceSource   `json:"transcript"`
	Sources    []export.EvidenceSource `json:"sources"`

	Writer *runnerio.ACPWriterLaunch `json:"acp_writer,omitempty"`
}

type recordBody struct {
	Backend             domain.RunnerBackendClass `json:"backend"`
	Outcome             domain.ConformanceOutcome `json:"outcome"`
	ConfigurationDigest domain.Digest             `json:"configuration_digest"`
	Capabilities        domain.CapabilitySnapshot `json:"capabilities"`
	ProvedAt            time.Time                 `json:"proved_at"`
}

type recordedBody struct {
	Error string `json:"error"`
}

type replyBody struct {
	Error          *wireError             `json:"error,omitempty"`
	End            *endBody               `json:"end,omitempty"`
	CheckEnd       *checkEndBody          `json:"check_end,omitempty"`
	Started        *bool                  `json:"started,omitempty"`
	Export         *exportReplyBody       `json:"export,omitempty"`
	DeviceHold     *deviceHoldBody        `json:"device_hold,omitempty"`
	Leftovers      *leftoversBody         `json:"leftovers,omitempty"`
	LiveTranscript *liveTranscriptBody    `json:"live_transcript,omitempty"`
	Antigravity    *antigravityAnswerBody `json:"antigravity,omitempty"`
}

type liveTranscriptBody struct {
	Bytes []byte `json:"bytes"`
}

type deviceHoldBody struct {
	Reason  cordon.HoldReason `json:"reason,omitempty"`
	Devices []string          `json:"devices,omitempty"`
}

type leftoversBody struct {
	Complete bool     `json:"complete"`
	Runs     []string `json:"runs"`
	Marked   []string `json:"marked"`
	Running  []string `json:"running"`
}

type exportReplyBody struct {
	BaseSHA string                      `json:"base_sha"`
	Writer  *runnerio.ACPWriterEvidence `json:"acp_writer,omitempty"`
}

type endBody struct {
	Outcome    cordon.RecoveryOutcome `json:"outcome,omitempty"`
	EndedBy    cordon.EndedBy         `json:"ended_by"`
	ExitCode   int                    `json:"exit_code"`
	Reason     string                 `json:"reason,omitempty"`
	Transcript *failureBody           `json:"transcript,omitempty"`
	Stderr     *failureBody           `json:"stderr,omitempty"`

	Writer *runnerio.ACPWriterEvidence `json:"acp_writer,omitempty"`
}

type checkEndBody struct {
	EndedBy   cordon.EndedBy `json:"ended_by"`
	ExitCode  int            `json:"exit_code"`
	Output    []byte         `json:"output"`
	Truncated bool           `json:"truncated"`
	Reason    string         `json:"reason,omitempty"`
}

type failureBody struct {
	Bytes []byte `json:"bytes"`
}

func fieldsOf(k kind) []string {
	switch k {
	case kindMaintenance:
		return []string{"maintenance"}
	case kindMaintenanceResult:
		return []string{"maintenance_result"}
	case kindHello:
		return []string{"hello"}
	case kindLaunch:
		return []string{"launch"}
	case kindCheck:
		return []string{"check"}
	case kindRecover:
		return []string{"recover"}
	case kindRecoverCheck:
		return []string{"recover_check"}
	case kindExport:
		return []string{"export"}
	case kindReadTranscript:
		return []string{"read_transcript"}
	case kindAntigravityCall:
		return []string{"antigravity", "runner_class"}
	case kindAntigravityWriter:
		return []string{"antigravity_writer"}
	case kindStarted, kindRequestCancellation, kindDeviceHold:
		return []string{"run_id"}
	case kindReleaseFinished:
		return []string{"run_ids"}
	case kindRecord:
		return []string{"record"}
	case kindRecorded:
		return []string{"recorded"}
	case kindReply:
		return []string{"reply"}
	case kindFull, kindProbeBeforeJob:
		return []string{"runner_class"}
	case kindMessage:
		return []string{"message"}
	case kindCancel, kindLeftovers:
		return nil
	}
	return nil
}

func (f frame) present() []string {
	var names []string
	for _, field := range []struct {
		name string
		set  bool
	}{
		{"maintenance", f.Maintenance != nil},
		{"maintenance_result", f.MaintenanceResult != nil},
		{"hello", f.Hello != nil},
		{"launch", f.Launch != nil},
		{"check", f.Check != nil},
		{"recover", f.Recover != nil},
		{"recover_check", f.RecoverCheck != nil},
		{"export", f.Export != nil},
		{"read_transcript", f.ReadTranscript != nil},
		{"antigravity", f.Antigravity != nil},
		{"antigravity_writer", f.Writer != nil},
		{"run_id", f.RunID != ""},
		{"run_ids", f.RunIDs != nil},
		{"runner_class", f.RunnerClass != ""},
		{"record", f.Record != nil},
		{"recorded", f.Recorded != nil},
		{"message", f.Message != nil},
		{"reply", f.Reply != nil},
	} {
		if field.set {
			names = append(names, field.name)
		}
	}
	return names
}

func (f frame) validate() error {
	if !f.Kind.valid() {
		return fmt.Errorf("%w: kind %q", ErrProtocol, f.Kind)
	}
	if got, want := f.present(), fieldsOf(f.Kind); !slices.Equal(got, want) {
		return fmt.Errorf("%w: a %s frame carries %v, not %v", ErrProtocol, f.Kind, got, want)
	}
	return nil
}

func writeFrame(w io.Writer, f frame) error {
	body, err := json.Marshal(f)
	if err != nil {
		return fmt.Errorf("cordonhost: encode a %s frame: %w", f.Kind, err)
	}
	defer clear(body)
	if len(body) > maxFrame {
		return fmt.Errorf("%w: a %s frame of %d bytes", ErrProtocol, f.Kind, len(body))
	}
	buf := make([]byte, 4+len(body))
	defer clear(buf)
	binary.BigEndian.PutUint32(buf, uint32(len(body))) //nolint:gosec // G115: bounded by maxFrame above
	copy(buf[4:], body)
	_, err = w.Write(buf)
	return err
}

func readFrame(r io.Reader, lenient bool) (frame, error) {
	var size [4]byte
	if _, err := io.ReadFull(r, size[:]); err != nil {
		return frame{}, err
	}
	n := binary.BigEndian.Uint32(size[:])
	if n == 0 || n > maxFrame {
		return frame{}, fmt.Errorf("%w: a frame of %d bytes", ErrProtocol, n)
	}
	body := make([]byte, n)
	defer clear(body)
	if _, err := io.ReadFull(r, body); err != nil {
		return frame{}, fmt.Errorf("%w: a short frame: %w", ErrProtocol, err)
	}
	var f frame
	decode := strictjson.Decode
	if lenient {
		decode = strictjson.DecodeAllowingUnknownFields
	}
	if err := decode(body, &f, strictjson.RejectInvalidUTF8, strictjson.Limit(maxFrame)); err != nil {
		return frame{}, fmt.Errorf("%w: %w", ErrProtocol, err)
	}
	if lenient {
		if f.Kind != kindHello && f.Kind != kindReply {
			return frame{}, fmt.Errorf("%w: a %s frame where a hello belongs", ErrProtocol, f.Kind)
		}
		return f, nil
	}
	if f.Kind == kindMaintenance || f.Kind == kindMaintenanceResult {
		canonical, err := json.Marshal(f)
		if err != nil || !slices.Equal(canonical, body) {
			return frame{}, ErrProtocol
		}
	}
	if err := f.validate(); err != nil {
		return frame{}, err
	}
	return f, nil
}

type errorCode string

const (
	codeDetached         errorCode = "detached"
	codeBlocked          errorCode = "blocked"
	codeRunEndUnproven   errorCode = "run_end_unproven"
	codeNoRun            errorCode = "no_run"
	codeConformance      errorCode = "conformance"
	codeCanceled         errorCode = "canceled"
	codeWorktreeReplaced errorCode = "worktree_replaced"
	codeLinkedFile       errorCode = "linked_file"
	codeNotExportable    errorCode = "not_exportable"
	codeNoEndRecord      errorCode = "no_end_record"
	codeScanRefused      errorCode = "scan_refused"
	codeBuildMismatch    errorCode = "build_mismatch"
	codeDesktopBusy      errorCode = "desktop_busy"
	codeBinaryReplaced   errorCode = "binary_replaced"
	codeRunEnded         errorCode = "run_ended"
	codeInputClosed      errorCode = "input_closed"
	codeNotStreamed      errorCode = "not_streamed"
	codeNotTaken         errorCode = "not_taken"
	codeNotStarted       errorCode = "not_started"
	codeSignedOut        errorCode = "antigravity_signed_out"
	codeWriterUnproven   errorCode = "acp_writer_unproven"
	codeWriterConfigured errorCode = "acp_writer_configuration"
	codeInternal         errorCode = "internal"
)

var allErrorCodes = []errorCode{
	codeDetached, codeBlocked, codeRunEndUnproven, codeNoRun, codeConformance, codeCanceled,
	codeWorktreeReplaced, codeLinkedFile, codeNotExportable, codeNoEndRecord, codeScanRefused,
	codeBuildMismatch, codeDesktopBusy, codeBinaryReplaced, codeRunEnded, codeInputClosed, codeNotStreamed,
	codeNotTaken, codeNotStarted, codeSignedOut, codeWriterUnproven, codeWriterConfigured, codeInternal,
}

func (c errorCode) valid() bool {
	switch c {
	case codeDetached, codeBlocked, codeRunEndUnproven, codeNoRun, codeConformance, codeCanceled,
		codeWorktreeReplaced, codeLinkedFile, codeNotExportable, codeNoEndRecord, codeScanRefused,
		codeBuildMismatch, codeDesktopBusy, codeBinaryReplaced, codeRunEnded, codeInputClosed, codeNotStreamed,
		codeNotTaken, codeNotStarted, codeSignedOut, codeWriterUnproven, codeWriterConfigured, codeInternal:
		return true
	default:
		return false
	}
}

type wireError struct {
	Code             errorCode      `json:"code"`
	Message          string         `json:"message"`
	Check            string         `json:"check,omitempty"`
	Reason           string         `json:"reason,omitempty"`
	RunID            string         `json:"run_id,omitempty"`
	EndedBy          cordon.EndedBy `json:"ended_by,omitempty"`
	RecordNotWritten bool           `json:"record_not_written,omitempty"`

	Writer *runnerio.ACPWriterEvidence `json:"acp_writer,omitempty"`
}

var writerExportRefusals = []errorCode{
	codeScanRefused, codeWriterConfigured, codeWorktreeReplaced, codeLinkedFile, codeNotExportable,
}

func encodeError(err error) *wireError {
	w := &wireError{Code: codeInternal, Message: boundText(err.Error())}
	var blocked *cordon.BlockedError
	var failed *cordon.ConformanceFailure
	var scan *cordon.ScanRefusalError
	var unproven *cordon.UnprovenWriterError
	var refused *cordon.WriterExportError
	switch {
	case errors.Is(err, cordon.ErrDetached):
		w.Code = codeDetached
	case errors.As(err, &blocked):
		w.Code, w.RunID, w.EndedBy = codeBlocked, blocked.RunID, blocked.EndedBy
	case errors.Is(err, cordon.ErrRunEndUnproven):
		w.Code = codeRunEndUnproven
	case errors.Is(err, cordon.ErrNoRun):
		w.Code = codeNoRun
	case errors.As(err, &failed):
		w.Code, w.Check, w.Reason = codeConformance, boundText(failed.Check), boundText(failed.Reason)
	case errors.As(err, &scan):
		w.Code, w.Message = codeScanRefused, ""
	case errors.As(err, &unproven):
		w.Code, w.Writer = codeWriterUnproven, unproven.Evidence
	case errors.Is(err, runnerio.ErrACPWriterUnproven):
		w.Code = codeWriterUnproven
	case errors.Is(err, cordon.ErrWriterConfiguration):
		w.Code = codeWriterConfigured
	case errors.Is(err, cordon.ErrCanceled):
		w.Code = codeCanceled
	case errors.Is(err, cordon.ErrWorktreeReplaced):
		w.Code = codeWorktreeReplaced
	case errors.Is(err, export.ErrLinkedFile):
		w.Code = codeLinkedFile
	case errors.Is(err, cordon.ErrNotExportable):
		w.Code = codeNotExportable
	case errors.Is(err, cordon.ErrNoEndRecord):
		w.Code = codeNoEndRecord
	case errors.Is(err, ErrBuildMismatch):
		w.Code = codeBuildMismatch
	case errors.Is(err, ErrDesktopBusy):
		w.Code = codeDesktopBusy
	case errors.Is(err, cordon.ErrBinaryReplaced):
		w.Code = codeBinaryReplaced
	case errors.Is(err, cordon.ErrRunEnded):
		w.Code = codeRunEnded
	case errors.Is(err, cordon.ErrInputClosed):
		w.Code = codeInputClosed
	case errors.Is(err, cordon.ErrNotStreamed):
		w.Code = codeNotStreamed
	case errors.Is(err, cordon.ErrNotTaken):
		w.Code = codeNotTaken
	case errors.Is(err, cordon.ErrNotStarted):
		w.Code = codeNotStarted
	case errors.Is(err, cordon.ErrAntigravitySignedOut):
		w.Code = codeSignedOut
	}
	if errors.As(err, &refused) && slices.Contains(writerExportRefusals, w.Code) {
		w.Writer = refused.Evidence
	}
	w.RecordNotWritten = errors.Is(err, cordon.ErrConformanceRecord)
	return w
}

func decodeError(w *wireError, runID string) error {
	if !w.Code.valid() || !shortText(w.Message) || !shortText(w.Check) || !shortText(w.Reason) {
		return fmt.Errorf("%w: a malformed refusal", ErrProtocol)
	}
	if w.EndedBy != "" && !slices.Contains(cordon.AllEndedBy, w.EndedBy) {
		return fmt.Errorf("%w: a refusal ended by %q", ErrProtocol, w.EndedBy)
	}
	refusedExport := slices.Contains(writerExportRefusals, w.Code)
	if w.Writer != nil && (w.Code != codeWriterUnproven && !refusedExport || w.Writer.Validate() != nil) {
		return fmt.Errorf("%w: a refusal coded %q with a malformed ACP writer's evidence", ErrProtocol, w.Code)
	}
	host := fmt.Errorf("the launcher refused: %s", w.Message)
	var err error
	switch w.Code {
	case codeDetached:
		err = fmt.Errorf("%w: %w", cordon.ErrDetached, host)
	case codeBlocked:
		if w.RunID != runID || runID == "" {
			return fmt.Errorf("%w: a blocked refusal for run %q, not %q", ErrProtocol, w.RunID, runID)
		}
		err = &cordon.BlockedError{RunID: w.RunID, EndedBy: w.EndedBy, Err: fmt.Errorf("%w: %w", cordon.ErrRunEndUnproven, host)}
	case codeRunEndUnproven:
		err = fmt.Errorf("%w: %w", cordon.ErrRunEndUnproven, host)
	case codeNoRun:
		err = fmt.Errorf("%w: %w", cordon.ErrNoRun, host)
	case codeConformance:
		if w.Check == "" {
			return fmt.Errorf("%w: a conformance refusal names no check", ErrProtocol)
		}
		err = &cordon.ConformanceFailure{Check: w.Check, Reason: w.Reason}
	case codeCanceled:
		err = fmt.Errorf("%w: %w: %w", cordon.ErrCanceled, cordon.ErrNotExportable, host)
	case codeWorktreeReplaced:
		err = fmt.Errorf("%w: %w", cordon.ErrWorktreeReplaced, host)
	case codeLinkedFile:
		err = fmt.Errorf("%w: %w", export.ErrLinkedFile, host)
	case codeNotExportable:
		err = fmt.Errorf("%w: %w", cordon.ErrNotExportable, host)
	case codeNoEndRecord:
		err = fmt.Errorf("%w: %w", cordon.ErrNoEndRecord, host)
	case codeScanRefused:
		err = &cordon.ScanRefusalError{Reason: "output scan refused the export on the execution host"}
	case codeBuildMismatch:
		err = fmt.Errorf("%w: %w", ErrBuildMismatch, host)
	case codeDesktopBusy:
		err = fmt.Errorf("%w: %w", ErrDesktopBusy, host)
	case codeBinaryReplaced:
		err = fmt.Errorf("%w: %w", cordon.ErrBinaryReplaced, host)
	case codeRunEnded:
		err = fmt.Errorf("%w: %w", cordon.ErrRunEnded, host)
	case codeInputClosed:
		err = fmt.Errorf("%w: %w", cordon.ErrInputClosed, host)
	case codeNotStreamed:
		err = fmt.Errorf("%w: %w", cordon.ErrNotStreamed, host)
	case codeNotTaken:
		err = fmt.Errorf("%w: %w", cordon.ErrNotTaken, host)
	case codeNotStarted:
		err = fmt.Errorf("%w: %w", cordon.ErrNotStarted, host)
	case codeSignedOut:
		err = fmt.Errorf("%w: %w", cordon.ErrAntigravitySignedOut, host)
	case codeWriterUnproven:
		err = fmt.Errorf("%w: %w", runnerio.ErrACPWriterUnproven, host)
		if w.Writer != nil {
			err = &cordon.UnprovenWriterError{Evidence: w.Writer, Err: err}
		}
	case codeWriterConfigured:
		err = fmt.Errorf("%w: %w", cordon.ErrWriterConfiguration, host)
	case codeInternal:
		err = host
	}
	if err == nil {
		return fmt.Errorf("%w: a refusal coded %q", ErrProtocol, w.Code)
	}
	if w.Writer != nil && refusedExport {
		err = &cordon.WriterExportError{Evidence: w.Writer, Err: err}
	}
	if w.RecordNotWritten {
		err = errors.Join(err, fmt.Errorf("%w: on the launcher", cordon.ErrConformanceRecord))
	}
	return err
}

func boundText(s string) string {
	s = strings.ToValidUTF8(s, "?")
	if len(s) <= maxText {
		return s
	}
	cut := maxText
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

func shortText(s string) bool { return len(s) <= maxText }

func liveTranscriptRead(runID string, offset int64, maxBytes int) error {
	if !cordon.ValidRunID(runID) {
		return fmt.Errorf("cordonhost: run id %q is not one plain path component", runID)
	}
	if offset < 0 || maxBytes < 1 || maxBytes > MaxLiveTranscriptReadBytes {
		return fmt.Errorf("cordonhost: a live transcript read of %d bytes at %d is outside 1 to %d bytes at 0 or later",
			maxBytes, offset, MaxLiveTranscriptReadBytes)
	}
	return nil
}

func checkOutputBound(n int64) error {
	if n <= 0 || n > MaxCheckOutputBytes {
		return fmt.Errorf("cordonhost: a check's output bound of %d bytes is outside 1 to %d", n, MaxCheckOutputBytes)
	}
	return nil
}
