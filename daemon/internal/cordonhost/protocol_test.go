package cordonhost

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/freeside-ai/freeside/daemon/internal/cordon"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/export"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
)

func TestFramesCarryOnlyTheirKindsFields(t *testing.T) {
	t.Parallel()
	good := []frame{
		{Kind: kindMaintenance, Maintenance: &maintenanceBody{}},
		{Kind: kindMaintenanceResult, MaintenanceResult: &maintenanceResultBody{}},
		{Kind: kindHello, Hello: &helloBody{LauncherBuild: "b"}},
		{Kind: kindStarted, RunID: "run-1"},
		{Kind: kindDeviceHold, RunID: "run-1"},
		{Kind: kindLeftovers},
		{Kind: kindReadTranscript, ReadTranscript: &transcriptReadBody{RunID: "run-1", MaxBytes: 1}},
		{
			Kind: kindAntigravityCall, RunnerClass: domain.BackendCordonedHostProcess,
			Antigravity: &antigravityCallBody{Home: "cordon/agy", Operation: cordon.AntigravityModels},
		},
		{Kind: kindAntigravityWriter, Writer: &antigravityWriterBody{Home: "cordon/agy"}},
		{Kind: kindExport, Export: &exportRequestBody{RunID: "run-1"}},
		{Kind: kindCheck, Check: &checkBody{RunID: "run-1"}},
		{Kind: kindRecoverCheck, RecoverCheck: &recoverCheckBody{RunID: "run-1"}},
		{Kind: kindReleaseFinished, RunIDs: []string{"run-1"}},
		{Kind: kindCancel},
		{Kind: kindFull, RunnerClass: domain.BackendCordonedHostProcess},
		{Kind: kindMessage, Message: &messageBody{RunID: "run-1", Ordinal: 1, CommandID: "cmd-1", Text: "t"}},
		{Kind: kindReply, Reply: &replyBody{}},
	}
	for _, f := range good {
		var buf bytes.Buffer
		if err := writeFrame(&buf, f); err != nil {
			t.Fatal(err)
		}
		if _, err := readFrame(&buf, false); err != nil {
			t.Errorf("a %s frame: %v", f.Kind, err)
		}
	}
	bad := []frame{
		{Kind: kindMaintenance, Maintenance: &maintenanceBody{}, RunID: "run"},
		{Kind: kindMaintenanceResult, MaintenanceResult: &maintenanceResultBody{}, Reply: &replyBody{}},
		{Kind: "launch_now"},
		{Kind: kindStarted},
		{Kind: kindDeviceHold},
		{Kind: kindLeftovers, RunID: "run-1"},
		{Kind: kindStarted, RunID: "run-1", Export: &exportRequestBody{RunID: "run-1"}},
		{Kind: kindExport, RunID: "run-1"},
		{Kind: kindReadTranscript, RunID: "run-1"},
		{Kind: kindCancel, RunID: "run-1"},
		{Kind: kindCheck, RunID: "run-1"},
		{Kind: kindFull},
		{Kind: kindAntigravityCall, Antigravity: &antigravityCallBody{}},
		{Kind: kindRecoverCheck, Check: &checkBody{RunID: "run-1"}},
		{Kind: kindMessage},
		{Kind: kindMessage, RunID: "run-1", Message: &messageBody{RunID: "run-1", Ordinal: 1, CommandID: "cmd-1", Text: "t"}},
		{Kind: kindReply, Reply: &replyBody{}, Hello: &helloBody{LauncherBuild: "b"}},
	}
	for _, f := range bad {
		var buf bytes.Buffer
		if err := writeFrame(&buf, f); err != nil {
			t.Fatal(err)
		}
		if _, err := readFrame(&buf, false); !errors.Is(err, ErrProtocol) {
			t.Errorf("a %s frame carrying %v = %v, want ErrProtocol", f.Kind, f.present(), err)
		}
	}
}

func TestALaunchFrameNamesOnlyAnUncordonedClass(t *testing.T) {
	t.Parallel()
	for _, class := range []domain.RunnerBackendClass{"", domain.BackendUncordonedSimulatorHostProcess} {
		var buf bytes.Buffer
		if err := writeFrame(&buf, frame{Kind: kindLaunch, Launch: &launchBody{RunnerClass: class, RunID: "run-1"}}); err != nil {
			t.Fatal(err)
		}
		if named := bytes.Contains(buf.Bytes(), []byte(`"runner_class"`)); named != (class != "") {
			t.Errorf("class %q: the frame names runner_class = %v", class, named)
		}
		f, err := readFrame(&buf, false)
		if err != nil {
			t.Fatalf("class %q: %v", class, err)
		}
		if f.Launch.RunnerClass != class {
			t.Errorf("class %q decoded as %q", class, f.Launch.RunnerClass)
		}
	}
}

func TestEnumsRegisterEveryMember(t *testing.T) {
	t.Parallel()
	for _, k := range allKinds {
		if !k.valid() {
			t.Errorf("kind %q is registered but not valid", k)
		}
	}
	for _, c := range allErrorCodes {
		if !c.valid() {
			t.Errorf("error code %q is registered but not valid", c)
		}
	}
	if kind("").valid() || errorCode("").valid() {
		t.Error("an empty kind or error code is valid")
	}
}

func TestReadFrameRefusesOversizedAndUnknownFields(t *testing.T) {
	t.Parallel()
	var size [4]byte
	binary.BigEndian.PutUint32(size[:], maxFrame+1)
	if _, err := readFrame(bytes.NewReader(size[:]), false); !errors.Is(err, ErrProtocol) {
		t.Fatalf("an oversized frame = %v", err)
	}
	body := []byte(`{"kind":"cancel","extra":1}`)
	binary.BigEndian.PutUint32(size[:], uint32(len(body))) //nolint:gosec // G115: a short literal
	if _, err := readFrame(bytes.NewReader(append(size[:], body...)), false); !errors.Is(err, ErrProtocol) {
		t.Fatalf("an unknown field = %v", err)
	}
	body = []byte(`{"kind":"hello","hello":{"launcher_build":"other","new_field":true}}`)
	binary.BigEndian.PutUint32(size[:], uint32(len(body))) //nolint:gosec // G115: a short literal
	f, err := readFrame(bytes.NewReader(append(size[:], body...)), true)
	if err != nil || f.Hello.LauncherBuild != "other" {
		t.Fatalf("a newer hello = %+v, %v", f, err)
	}
}

func TestRefusalsCrossAsTheBackendsErrors(t *testing.T) {
	t.Parallel()
	blocked := &cordon.BlockedError{RunID: "run-1", EndedBy: cordon.EndedByStalled, Err: cordon.ErrRunEndUnproven}
	cases := map[string]struct {
		err   error
		match func(error) bool
	}{
		"detached": {cordon.ErrDetached, func(e error) bool { return errors.Is(e, cordon.ErrDetached) }},
		"unproven": {fmt.Errorf("x: %w", cordon.ErrRunEndUnproven), func(e error) bool { return errors.Is(e, cordon.ErrRunEndUnproven) }},
		"no run":   {cordon.ErrNoRun, func(e error) bool { return errors.Is(e, cordon.ErrNoRun) }},
		"canceled": {fmt.Errorf("%w: %w: run-1", cordon.ErrCanceled, cordon.ErrNotExportable), func(e error) bool {
			return errors.Is(e, cordon.ErrCanceled) && errors.Is(e, cordon.ErrNotExportable)
		}},
		"worktree replaced": {fmt.Errorf("%w: run/ is not a directory", cordon.ErrWorktreeReplaced), func(e error) bool {
			return errors.Is(e, cordon.ErrWorktreeReplaced)
		}},
		"linked file": {fmt.Errorf("cordon: export run-1: %w", export.ErrLinkedFile), func(e error) bool {
			return errors.Is(e, export.ErrLinkedFile) && !errors.Is(e, cordon.ErrNotExportable)
		}},
		"not exportable": {fmt.Errorf("%w: run-1 stalled", cordon.ErrNotExportable), func(e error) bool {
			return errors.Is(e, cordon.ErrNotExportable) && !errors.Is(e, cordon.ErrCanceled)
		}},
		"no end record": {fmt.Errorf("%w: run-1", cordon.ErrNoEndRecord), func(e error) bool { return errors.Is(e, cordon.ErrNoEndRecord) }},
		"scan refused": {&cordon.ScanRefusalError{Reason: `worktree file "secret-name" matched credential rule x`}, func(e error) bool {
			var scan *cordon.ScanRefusalError
			return errors.As(e, &scan) && errors.Is(e, runnerio.ErrOutputScanRefused) && !strings.Contains(e.Error(), "secret-name")
		}},
		"desktop busy": {ErrDesktopBusy, func(e error) bool {
			return errors.Is(e, ErrDesktopBusy) && errors.Is(e, ErrNoAnswer)
		}},
		"binary replaced": {fmt.Errorf("stage probe: %w: /x is gone", cordon.ErrBinaryReplaced), func(e error) bool {
			return errors.Is(e, cordon.ErrBinaryReplaced) && !errors.Is(e, cordon.ErrConformance) && strings.Contains(e.Error(), "/x is gone")
		}},
		"run ended":         {fmt.Errorf("%w: run-1", cordon.ErrRunEnded), onlyMessageRefusal(cordon.ErrRunEnded)},
		"input closed":      {fmt.Errorf("%w: run-1", cordon.ErrInputClosed), onlyMessageRefusal(cordon.ErrInputClosed)},
		"not streamed":      {fmt.Errorf("%w: run-1", cordon.ErrNotStreamed), onlyMessageRefusal(cordon.ErrNotStreamed)},
		"message not taken": {fmt.Errorf("%w: run-1", cordon.ErrNotTaken), onlyMessageRefusal(cordon.ErrNotTaken)},
		"signed out":        {fmt.Errorf("%w: no sign-in", cordon.ErrAntigravitySignedOut), func(e error) bool { return errors.Is(e, cordon.ErrAntigravitySignedOut) }},
		"writer unproven with its evidence": {
			&cordon.UnprovenWriterError{
				Evidence: writerEvidence(writerRequest("run-1").Launch, cordon.ACPWriterEnd(cordon.EndedByExited, 0)),
				Err:      runnerio.ErrACPWriterUnproven,
			}, func(e error) bool {
				launch := writerRequest("run-1").Launch
				return errors.Is(e, runnerio.ErrACPWriterUnproven) && cordon.UnprovenWriterEvidence(&launch, e) != nil
			},
		},
		"writer export refused with its evidence": {
			&cordon.WriterExportError{
				Evidence: writerEvidence(writerRequest("run-1").Launch, cordon.ACPWriterEnd(cordon.EndedByExited, 0)),
				Err:      &cordon.ScanRefusalError{Reason: "x"},
			}, func(e error) bool {
				launch := writerRequest("run-1").Launch
				return errors.Is(e, runnerio.ErrOutputScanRefused) && cordon.WriterExportEvidence(&launch, e) != nil
			},
		},
		"writer configuration": {fmt.Errorf("%w: .agents", cordon.ErrWriterConfiguration), func(e error) bool {
			return errors.Is(e, cordon.ErrWriterConfiguration)
		}},
		"writer unproven": {fmt.Errorf("%w: signed out", runnerio.ErrACPWriterUnproven), func(e error) bool {
			return errors.Is(e, runnerio.ErrACPWriterUnproven)
		}},
		"not started": {fmt.Errorf("%w: run-1", cordon.ErrNotStarted), onlyMessageRefusal(cordon.ErrNotStarted)},
		"build":       {ErrBuildMismatch, func(e error) bool { return errors.Is(e, ErrBuildMismatch) }},
		"record":      {fmt.Errorf("%w: disk", cordon.ErrConformanceRecord), func(e error) bool { return errors.Is(e, cordon.ErrConformanceRecord) }},
		"internal":    {errors.New("anything"), func(e error) bool { return strings.Contains(e.Error(), "anything") }},
		"blocked": {blocked, func(e error) bool {
			var b *cordon.BlockedError
			return errors.As(e, &b) && b.RunID == "run-1" && b.EndedBy == cordon.EndedByStalled && errors.Is(e, cordon.ErrRunEndUnproven)
		}},
		"conformance and record": {
			errors.Join(&cordon.ConformanceFailure{Check: "read /x", Reason: "succeeded"}, cordon.ErrConformanceRecord),
			func(e error) bool {
				var f *cordon.ConformanceFailure
				return errors.As(e, &f) && f.Check == "read /x" && f.Reason == "succeeded" && errors.Is(e, cordon.ErrConformanceRecord)
			},
		},
	}
	for name, tc := range cases {
		if got := decodeError(encodeError(tc.err), "run-1"); !tc.match(got) {
			t.Errorf("%s: %v crossed as %v", name, tc.err, got)
		}
	}
	if err := decodeError(encodeError(blocked), "run-2"); !errors.Is(err, ErrProtocol) {
		t.Fatalf("another run's blocked refusal = %v, want ErrProtocol", err)
	}
	if err := decodeError(&wireError{Code: "teapot"}, ""); !errors.Is(err, ErrProtocol) {
		t.Fatalf("an unknown code = %v, want ErrProtocol", err)
	}
	if got := encodeError(errors.New(strings.Repeat("é", maxText))).Message; len(got) > maxText {
		t.Fatalf("a long message crossed at %d bytes", len(got))
	}
}

var messageRefusals = []error{cordon.ErrRunEnded, cordon.ErrInputClosed, cordon.ErrNotStreamed, cordon.ErrNotTaken, cordon.ErrNotStarted}

func onlyMessageRefusal(want error) func(error) bool {
	return func(e error) bool {
		for _, refusal := range messageRefusals {
			if errors.Is(e, refusal) != errors.Is(want, refusal) {
				return false
			}
		}
		return true
	}
}

func TestAMessageAtItsBoundsFitsAFrame(t *testing.T) {
	t.Parallel()
	want := messageBody{
		RunID: "run-1", Ordinal: 1,
		CommandID: strings.Repeat("<", domain.MaxOperatorMessageCommandIDBytes),
		Text:      strings.Repeat("<", cordon.MaxMessageBytes),
	}
	var buf bytes.Buffer
	if err := writeFrame(&buf, frame{Kind: kindMessage, Message: &want}); err != nil {
		t.Fatal(err)
	}
	f, err := readFrame(&buf, false)
	if err != nil {
		t.Fatal(err)
	}
	if *f.Message != want {
		t.Fatal("the message changed crossing a frame")
	}
}

func TestCheckEndRefusesAnImplausibleReport(t *testing.T) {
	t.Parallel()
	body := &failureBody{Bytes: []byte("transcript")}
	cases := map[string]struct {
		end      endBody
		export   bool
		recovery bool
		ok       bool
	}{
		"clean exit":            {end: endBody{EndedBy: cordon.EndedByExited}, ok: true},
		"failed with body":      {end: endBody{EndedBy: cordon.EndedByExited, ExitCode: 3, Transcript: body}, ok: true},
		"stalled":               {end: endBody{EndedBy: cordon.EndedByStalled, ExitCode: -1, Stderr: body}, ok: true},
		"unknown end":           {end: endBody{EndedBy: "vanished"}},
		"exit status 256":       {end: endBody{EndedBy: cordon.EndedByExited, ExitCode: 256}},
		"launch lost":           {end: endBody{EndedBy: cordon.EndedByLost}},
		"launch outcome":        {end: endBody{Outcome: cordon.RecoveryFailed, EndedBy: cordon.EndedByStalled}},
		"clean exit with body":  {end: endBody{EndedBy: cordon.EndedByExited, Transcript: body}},
		"canceled with body":    {end: endBody{EndedBy: cordon.EndedByCanceled, Transcript: body}},
		"recovery lost":         {end: endBody{Outcome: cordon.RecoveryLost, EndedBy: cordon.EndedByLost}, recovery: true, ok: true},
		"recovery failed":       {end: endBody{Outcome: cordon.RecoveryFailed, EndedBy: cordon.EndedByExited, ExitCode: 1, Transcript: body}, recovery: true, ok: true},
		"recovery exported":     {end: endBody{Outcome: cordon.RecoveryExported, EndedBy: cordon.EndedByExited}, export: true, recovery: true, ok: true},
		"exported, no export":   {end: endBody{Outcome: cordon.RecoveryExported, EndedBy: cordon.EndedByExited}, recovery: true},
		"exported nonzero":      {end: endBody{Outcome: cordon.RecoveryExported, EndedBy: cordon.EndedByExited, ExitCode: 1}, export: true, recovery: true},
		"failed with export":    {end: endBody{Outcome: cordon.RecoveryFailed, EndedBy: cordon.EndedByExited, ExitCode: 1}, export: true, recovery: true},
		"launch with export":    {end: endBody{EndedBy: cordon.EndedByExited}, export: true},
		"recovery no outcome":   {end: endBody{EndedBy: cordon.EndedByExited}, recovery: true},
		"recovery failed clean": {end: endBody{Outcome: cordon.RecoveryFailed, EndedBy: cordon.EndedByExited}, recovery: true},
		"recovery lost body":    {end: endBody{Outcome: cordon.RecoveryLost, EndedBy: cordon.EndedByStalled, Transcript: body}, recovery: true},
		"oversized body": {end: endBody{
			EndedBy: cordon.EndedByExited, ExitCode: 1,
			Transcript: &failureBody{Bytes: make([]byte, runnerio.MaxFailureTranscriptBytes+1)},
		}},
	}
	for name, tc := range cases {
		end := tc.end
		reply := &replyBody{End: &end}
		if tc.export {
			reply.Export = &exportReplyBody{BaseSHA: strings.Repeat("a", 40)}
		}
		_, err := checkEnd(reply, tc.recovery, nil)
		if tc.ok && err != nil {
			t.Errorf("%s: %v", name, err)
		}
		if !tc.ok && !errors.Is(err, ErrProtocol) {
			t.Errorf("%s = %v, want ErrProtocol", name, err)
		}
	}
}

func TestCheckResultRefusesAnImplausibleReport(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		reply    replyBody
		recovery bool
		ok       bool
	}{
		"failed with output": {reply: replyBody{CheckEnd: &checkEndBody{EndedBy: cordon.EndedByExited, ExitCode: 2, Output: []byte("1234")}}, ok: true},
		"recovery lost": {
			reply:    replyBody{CheckEnd: &checkEndBody{EndedBy: cordon.EndedByLost, ExitCode: -1, Reason: "gone"}},
			recovery: true, ok: true,
		},
		"no check end":        {reply: replyBody{End: &endBody{EndedBy: cordon.EndedByExited}}},
		"both ends":           {reply: replyBody{CheckEnd: &checkEndBody{EndedBy: cordon.EndedByExited}, End: &endBody{EndedBy: cordon.EndedByExited}}},
		"unknown end":         {reply: replyBody{CheckEnd: &checkEndBody{EndedBy: "vanished"}}},
		"exit status 256":     {reply: replyBody{CheckEnd: &checkEndBody{EndedBy: cordon.EndedByExited, ExitCode: 256}}},
		"check lost":          {reply: replyBody{CheckEnd: &checkEndBody{EndedBy: cordon.EndedByLost, ExitCode: -1, Reason: "gone"}}},
		"lost with no reason": {reply: replyBody{CheckEnd: &checkEndBody{EndedBy: cordon.EndedByLost, ExitCode: -1}}, recovery: true},
		"reason not lost":     {reply: replyBody{CheckEnd: &checkEndBody{EndedBy: cordon.EndedByExited, Reason: "why"}}},
		"output past bound":   {reply: replyBody{CheckEnd: &checkEndBody{EndedBy: cordon.EndedByExited, Output: []byte("12345")}}},
		"with an export":      {reply: replyBody{CheckEnd: &checkEndBody{EndedBy: cordon.EndedByExited}, Export: &exportReplyBody{BaseSHA: "x"}}},
	}
	for name, tc := range cases {
		_, err := checkResult(&tc.reply, tc.recovery, 4)
		if tc.ok && err != nil {
			t.Errorf("%s: %v", name, err)
		}
		if !tc.ok && !errors.Is(err, ErrProtocol) {
			t.Errorf("%s = %v, want ErrProtocol", name, err)
		}
	}
	reply := replyBody{End: &endBody{EndedBy: cordon.EndedByExited}, CheckEnd: &checkEndBody{EndedBy: cordon.EndedByExited}}
	if _, err := checkEnd(&reply, false, nil); !errors.Is(err, ErrProtocol) {
		t.Fatalf("a launch end with a check end = %v, want ErrProtocol", err)
	}
}

func TestBoundTextCutsToValidUTF8WithinMaxText(t *testing.T) {
	t.Parallel()
	for name, s := range map[string]string{
		"multibyte past the bound": "a" + strings.Repeat("é", maxText),
		"invalid bytes":            "run \xff\xfe failed",
	} {
		got := boundText(s)
		if len(got) > maxText || !utf8.ValidString(got) {
			t.Errorf("%s: boundText gave %d bytes, valid UTF-8 %v", name, len(got), utf8.ValidString(got))
		}
	}
}

func TestEachBoundedReplyAtItsBoundFitsAFrame(t *testing.T) {
	t.Parallel()
	full := bytes.Repeat([]byte{0xff}, runnerio.MaxFailureTranscriptBytes)
	replies := map[string]replyBody{
		"failed end": {End: &endBody{
			EndedBy: cordon.EndedByExited, ExitCode: 1,
			Transcript: &failureBody{Bytes: full}, Stderr: &failureBody{Bytes: full},
		}},
		"check end":          {CheckEnd: &checkEndBody{EndedBy: cordon.EndedByExited, ExitCode: 1, Output: full[:MaxCheckOutputBytes]}},
		"Antigravity answer": {Antigravity: &antigravityAnswerBody{Stdout: full[:cordon.MaxAntigravityAnswer]}},
		"live transcript":    {LiveTranscript: &liveTranscriptBody{Bytes: full[:MaxLiveTranscriptReadBytes]}},
	}
	for name, reply := range replies {
		var buf bytes.Buffer
		if err := writeFrame(&buf, frame{Kind: kindReply, Reply: &reply}); err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if _, err := readFrame(&buf, false); err != nil {
			t.Errorf("%s: read back: %v", name, err)
		}
	}
}
