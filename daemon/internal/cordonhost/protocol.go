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
	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
	"github.com/freeside-ai/freeside/daemon/internal/ward"
)

var (
	// ErrBuildMismatch is a client and a launcher of different builds
	// refusing each other at the hello. The protocol's version is the
	// build's, so neither reads anything the other sends after it.
	ErrBuildMismatch = errors.New("cordonhost: the client and the launcher are different builds")
	// ErrNoAnswer is a suite the launcher didn't answer for: the connection
	// failed before its reply, so the pass or probe may not have ended.
	ErrNoAnswer = errors.New("cordonhost: the launcher gave no answer")
	// ErrDesktopBusy is the launcher's refusal of a pass while a launch or
	// another pass uses the host's desktop. It wraps ErrNoAnswer, since the
	// pass didn't begin and runs once the desktop is free.
	ErrDesktopBusy = fmt.Errorf("cordonhost: the host's desktop is in use: %w", ErrNoAnswer)
	// ErrProtocol is a frame that breaks the protocol: too large, not
	// strict JSON, the wrong kind, or a field its kind doesn't carry.
	ErrProtocol = errors.New("cordonhost: protocol violation")
)

// BuildMismatchError is an ErrBuildMismatch from a launcher whose hello named
// its build. A launcher that refused with a code instead named none, and its
// refusal is a plain ErrBuildMismatch.
type BuildMismatchError struct {
	// Launcher is the launcher's own text, bounded; nothing decides by it.
	// It's empty when the hello named no build.
	Launcher string
	Client   string
}

func (e *BuildMismatchError) Error() string {
	return fmt.Sprintf("%v: the launcher is %q, the client %q", ErrBuildMismatch, e.Launcher, e.Client)
}

func (e *BuildMismatchError) Unwrap() error { return ErrBuildMismatch }

// maxFrame bounds one frame. The largest is a failed run's end, which
// carries the transcript and stderr, each bounded at
// ward.MaxFailureTranscriptBytes and base64 in the JSON.
const maxFrame = 3 * ward.MaxFailureTranscriptBytes

// maxText bounds a host's error text, reason, and every short string.
const maxText = 4096

// MaxCheckOutputBytes bounds a check's MaxOutputBytes on a host: the
// output crosses in its end's one frame, so it shares the bound a failed
// run's transcript has.
const MaxCheckOutputBytes = ward.MaxFailureTranscriptBytes

// MaxLiveTranscriptReadBytes bounds one read of a running writer's
// transcript: the stage driver's pull cap, well under maxFrame once the
// bytes are base64 in the JSON.
const MaxLiveTranscriptReadBytes = 1 << 20

// kind is a frame's kind. A connection carries one operation: the
// client's hello and the launcher's, then the client's request, then the
// launcher's reply, with record and recorded frames between them while the
// launcher's suite writes a conformance record, and a launch's or a
// check's cancel. A reply that carries an export is followed by the
// export's stream.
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
	kindReply               kind = "reply"
)

// allKinds is the single registration point for kind.
var allKinds = []kind{
	kindHello, kindLaunch, kindCheck, kindCancel, kindRecord, kindRecorded, kindStarted, kindRequestCancellation,
	kindRecover, kindRecoverCheck, kindReleaseFinished, kindExport, kindFull, kindProbeBeforeJob, kindDeviceHold, kindLeftovers, kindMessage,
	kindReadTranscript, kindReply,
}

func (k kind) valid() bool {
	switch k {
	case kindHello, kindLaunch, kindCheck, kindCancel, kindRecord, kindRecorded, kindStarted, kindRequestCancellation,
		kindRecover, kindRecoverCheck, kindReleaseFinished, kindExport, kindFull, kindProbeBeforeJob, kindDeviceHold, kindLeftovers,
		kindMessage, kindReadTranscript, kindReply:
		return true
	default:
		return false
	}
}

// frame is one message. Each kind carries exactly the fields fieldsOf
// names; validate refuses any other.
type frame struct {
	Kind         kind               `json:"kind"`
	Hello        *helloBody         `json:"hello,omitempty"`
	Launch       *launchBody        `json:"launch,omitempty"`
	Check        *checkBody         `json:"check,omitempty"`
	Recover      *exportRequestBody `json:"recover,omitempty"`
	RecoverCheck *recoverCheckBody  `json:"recover_check,omitempty"`
	Export       *exportRequestBody `json:"export,omitempty"`
	// ReadTranscript is a read of a running writer's transcript.
	ReadTranscript *transcriptReadBody `json:"read_transcript,omitempty"`
	RunID          string              `json:"run_id,omitempty"`
	RunIDs         []string            `json:"run_ids,omitempty"`
	// RunnerClass is the class whose suite a full pass or a pre-job probe
	// runs.
	RunnerClass domain.RunnerBackendClass `json:"runner_class,omitempty"`
	Record      *recordBody               `json:"record,omitempty"`
	Recorded    *recordedBody             `json:"recorded,omitempty"`
	Message     *messageBody              `json:"message,omitempty"`
	Reply       *replyBody                `json:"reply,omitempty"`
}

// helloBody is each side's first frame. The client's carries its build;
// the launcher's adds what a daemon needs to know about the host before it
// sends anything: each class it launches, with the configuration digest that
// class's records are bound to, the run account, and the facts its backends'
// approval check reads (nil when they can't be read, which refuses every
// launch), and the host's memory pressure level (nil when it can't be read,
// which withholds new launches and refuses nothing). To a client of another
// build the launcher's carries its build alone.
type helloBody struct {
	Build string `json:"build"`
	// Launcher names the launcher's process (Hello.Launcher).
	Launcher       string              `json:"launcher,omitempty"`
	Configurations []configurationBody `json:"configurations,omitempty"`
	Account        *Account            `json:"account,omitempty"`
	Facts          *factsBody          `json:"facts,omitempty"`
	MemoryPressure *int                `json:"memory_pressure,omitempty"`
}

type configurationBody struct {
	RunnerClass domain.RunnerBackendClass `json:"runner_class"`
	Digest      domain.Digest             `json:"digest"`
}

// Account is the run account a launcher serves as.
type Account struct {
	Name string `json:"name"`
	UID  int    `json:"uid"`
}

type factsBody struct {
	ScreenRecording bool `json:"screen_recording"`
	Accessibility   bool `json:"accessibility"`
	DesktopSession  bool `json:"desktop_session"`
	Console         bool `json:"console"`
	// Covered is false from a launcher that doesn't know it.
	Covered bool `json:"covered"`
}

// launchBody is a launch's request. The token is its one crossing of the
// connection; the base follows the frame as a seed stream (seed.go).
// RunnerClass is the launch's class, omitted for the cordoned class, so a
// cordoned launch's frame is what it was before the field. A launcher that
// predates the field refuses a frame that carries it, since a launch frame
// decodes strictly (readFrame), so an uncordoned launch never runs as
// cordoned there.
type launchBody struct {
	RunnerClass  domain.RunnerBackendClass `json:"runner_class,omitempty"`
	RunID        string                    `json:"run_id"`
	Repository   string                    `json:"repository"`
	BaseRef      string                    `json:"base_ref"`
	BaseSHA      string                    `json:"base_sha"`
	Prompt       []byte                    `json:"prompt"`
	Args         []string                  `json:"args"`
	Token        []byte                    `json:"token"`
	RequireProof bool                      `json:"require_proof"`
}

// checkBody is a check's request. It carries no token: a check gets
// none. The base follows the frame as a seed stream, as a launch's does, and
// RunnerClass crosses as a launch's does.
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

// wireClass is class as a launch's or a check's frame carries it: the
// cordoned class is omitted. requestClass reads it back.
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

// transcriptReadBody asks for up to MaxBytes of a running writer's
// transcript from Offset.
type transcriptReadBody struct {
	RunID    string `json:"run_id"`
	Offset   int64  `json:"offset"`
	MaxBytes int    `json:"max_bytes"`
}

type recoverCheckBody struct {
	RunID          string `json:"run_id"`
	MaxOutputBytes int64  `json:"max_output_bytes"`
}

// messageBody is an operator's message to a run's agent: the request
// cordon.Backend.SendMessage takes. The launcher answers with an empty
// reply once the run took it, or with the backend's refusal. Text is the
// operator's own words; neither side logs it or puts it in an error.
type messageBody struct {
	RunID     string `json:"run_id"`
	Ordinal   int64  `json:"ordinal"`
	CommandID string `json:"command_id"`
	Text      string `json:"text"`
}

// exportRequestBody is an export's request, and a recovery's, which
// exports a clean end.
type exportRequestBody struct {
	RunID      string                  `json:"run_id"`
	Transcript export.EvidenceSource   `json:"transcript"`
	Sources    []export.EvidenceSource `json:"sources"`
}

// recordBody is a conformance record the launcher's suite writes, without
// the store's generation, which no input path sets.
type recordBody struct {
	Backend             domain.RunnerBackendClass `json:"backend"`
	Outcome             domain.ConformanceOutcome `json:"outcome"`
	ConfigurationDigest domain.Digest             `json:"configuration_digest"`
	Capabilities        domain.CapabilitySnapshot `json:"capabilities"`
	ProvedAt            time.Time                 `json:"proved_at"`
}

// recordedBody answers a record: Error is empty once the client's recorder
// kept it.
type recordedBody struct {
	Error string `json:"error"`
}

// replyBody ends an operation: an error, a run's end, a check's end,
// Started's answer, a device hold, what is left on the host, or an export.
// An export reply, and a recovery's that exported, carries Export, and the
// export's stream follows the frame.
type replyBody struct {
	Error    *wireError       `json:"error,omitempty"`
	End      *endBody         `json:"end,omitempty"`
	CheckEnd *checkEndBody    `json:"check_end,omitempty"`
	Started  *bool            `json:"started,omitempty"`
	Export   *exportReplyBody `json:"export,omitempty"`
	// DeviceHold answers device_hold.
	DeviceHold *deviceHoldBody `json:"device_hold,omitempty"`
	// Leftovers answers leftovers.
	Leftovers *leftoversBody `json:"leftovers,omitempty"`
	// LiveTranscript answers read_transcript.
	LiveTranscript *liveTranscriptBody `json:"live_transcript,omitempty"`
}

// liveTranscriptBody is a read of a running writer's transcript: the
// agent's own untrusted bytes, at most the request's MaxBytes, which the
// daemon scans before any leave it.
type liveTranscriptBody struct {
	Bytes []byte `json:"bytes"`
}

// deviceHoldBody is what holds a Simulator run's end. Both fields are empty
// when nothing does.
type deviceHoldBody struct {
	Reason  cordon.HoldReason `json:"reason,omitempty"`
	Devices []string          `json:"devices,omitempty"`
}

// leftoversBody is what is left on the host (cordon.Leftovers). Every list
// is present, and complete is named for what clears lost, so a reply that
// left a field out doesn't read as nothing left.
type leftoversBody struct {
	Complete bool     `json:"complete"`
	Runs     []string `json:"runs"`
	Marked   []string `json:"marked"`
	Running  []string `json:"running"`
}

// exportReplyBody is what the launcher says of an export besides its
// bytes: the commit the run was seeded from, which the stage driver checks
// against the run's admission. Everything else the client reads from the
// bytes it received.
type exportReplyBody struct {
	BaseSHA string `json:"base_sha"`
}

// endBody is a launch's or a recovery's end. Outcome is a recovery's
// alone. Transcript and Stderr come only with a failed end, each absent
// when the host's file was absent or larger than
// ward.MaxFailureTranscriptBytes.
type endBody struct {
	Outcome    cordon.RecoveryOutcome `json:"outcome,omitempty"`
	EndedBy    cordon.EndedBy         `json:"ended_by"`
	ExitCode   int                    `json:"exit_code"`
	Reason     string                 `json:"reason,omitempty"`
	Transcript *failureBody           `json:"transcript,omitempty"`
	Stderr     *failureBody           `json:"stderr,omitempty"`
}

// checkEndBody is a check's or a check recovery's end. Output is the end
// of the command's output, the command's own untrusted bytes, at most the
// request's MaxOutputBytes. Reason comes with a lost end alone.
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

// fieldsOf names the fields each kind carries, in frame's order.
func fieldsOf(k kind) []string {
	switch k {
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
		{"hello", f.Hello != nil},
		{"launch", f.Launch != nil},
		{"check", f.Check != nil},
		{"recover", f.Recover != nil},
		{"recover_check", f.RecoverCheck != nil},
		{"export", f.Export != nil},
		{"read_transcript", f.ReadTranscript != nil},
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

// validate checks the frame's shape: a known kind with exactly its fields.
// What the fields say is checked where they are read.
func (f frame) validate() error {
	if !f.Kind.valid() {
		return fmt.Errorf("%w: kind %q", ErrProtocol, f.Kind)
	}
	if got, want := f.present(), fieldsOf(f.Kind); !slices.Equal(got, want) {
		return fmt.Errorf("%w: a %s frame carries %v, not %v", ErrProtocol, f.Kind, got, want)
	}
	return nil
}

// writeFrame writes f as its 4-byte big-endian length and its JSON. The
// encoded bytes are cleared once written, since a launch's holds its token.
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

// readFrame reads one frame and checks its shape. A hello decodes allowing
// unknown fields (lenient), so a peer of another build is still read far
// enough to refuse by its build. The read bytes are cleared once decoded.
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
		// A peer of another build may send a frame this build reads as a
		// different shape; only its kind and build are read.
		if f.Kind != kindHello && f.Kind != kindReply {
			return frame{}, fmt.Errorf("%w: a %s frame where a hello belongs", ErrProtocol, f.Kind)
		}
		return f, nil
	}
	if err := f.validate(); err != nil {
		return frame{}, err
	}
	return f, nil
}

// errorCode classifies a refusal so the client returns the error the
// backend would have.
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
	codeInternal         errorCode = "internal"
)

// allErrorCodes is the single registration point for errorCode.
var allErrorCodes = []errorCode{
	codeDetached, codeBlocked, codeRunEndUnproven, codeNoRun, codeConformance, codeCanceled,
	codeWorktreeReplaced, codeLinkedFile, codeNotExportable, codeNoEndRecord, codeScanRefused,
	codeBuildMismatch, codeDesktopBusy, codeBinaryReplaced, codeRunEnded, codeInputClosed, codeNotStreamed,
	codeNotTaken, codeNotStarted, codeInternal,
}

func (c errorCode) valid() bool {
	switch c {
	case codeDetached, codeBlocked, codeRunEndUnproven, codeNoRun, codeConformance, codeCanceled,
		codeWorktreeReplaced, codeLinkedFile, codeNotExportable, codeNoEndRecord, codeScanRefused,
		codeBuildMismatch, codeDesktopBusy, codeBinaryReplaced, codeRunEnded, codeInputClosed, codeNotStreamed,
		codeNotTaken, codeNotStarted, codeInternal:
		return true
	default:
		return false
	}
}

// wireError is a refusal on the wire. Check and Reason are a conformance
// failure's; RunID and EndedBy a blocked launch's. RecordNotWritten adds
// cordon.ErrConformanceRecord to whatever the code says, as a pass whose
// record failed joins it to its own outcome.
type wireError struct {
	Code             errorCode      `json:"code"`
	Message          string         `json:"message"`
	Check            string         `json:"check,omitempty"`
	Reason           string         `json:"reason,omitempty"`
	RunID            string         `json:"run_id,omitempty"`
	EndedBy          cordon.EndedBy `json:"ended_by,omitempty"`
	RecordNotWritten bool           `json:"record_not_written,omitempty"`
}

// encodeError classifies a backend's error for the wire, most specific
// first: a blocked launch wraps the unproven end, and a canceled run's
// refusal wraps ErrNotExportable. A scan refusal crosses without its
// reason, which names an item of the export.
func encodeError(err error) *wireError {
	w := &wireError{Code: codeInternal, Message: boundText(err.Error())}
	var blocked *cordon.BlockedError
	var failed *cordon.ConformanceFailure
	var scan *cordon.ScanRefusalError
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
	}
	w.RecordNotWritten = errors.Is(err, cordon.ErrConformanceRecord)
	return w
}

// decodeError is the error the client returns for a launcher's refusal of
// runID's operation (empty for one that names no run). It wraps what the
// backend's own error would, so the gate maps it the same way.
func decodeError(w *wireError, runID string) error {
	if !w.Code.valid() || !shortText(w.Message) || !shortText(w.Check) || !shortText(w.Reason) {
		return fmt.Errorf("%w: a malformed refusal", ErrProtocol)
	}
	if w.EndedBy != "" && !slices.Contains(cordon.AllEndedBy, w.EndedBy) {
		return fmt.Errorf("%w: a refusal ended by %q", ErrProtocol, w.EndedBy)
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
		// The reason is the daemon's own sentence: the host's could name
		// anything.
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
	case codeInternal:
		err = host
	}
	if err == nil {
		return fmt.Errorf("%w: a refusal coded %q", ErrProtocol, w.Code)
	}
	if w.RecordNotWritten {
		err = errors.Join(err, fmt.Errorf("%w: on the launcher", cordon.ErrConformanceRecord))
	}
	return err
}

// boundText is s cut to maxText bytes of valid UTF-8, for text the
// launcher sends.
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

// liveTranscriptRead refuses a live transcript read a reply can't carry.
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

// checkOutputBound refuses a check's output bound a reply can't carry.
func checkOutputBound(n int64) error {
	if n <= 0 || n > MaxCheckOutputBytes {
		return fmt.Errorf("cordonhost: a check's output bound of %d bytes is outside 1 to %d", n, MaxCheckOutputBytes)
	}
	return nil
}
