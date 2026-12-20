package runnerio

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/acp"
	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

var acpWriterPrompt = []byte("# Instructions\n\n# Work\n")

func acpWriterLaunch() ACPWriterLaunch {
	return ACPWriterLaunch{
		InvocationID: "inv-1", RunID: "run-1", WorkflowRunID: "workflow-1",
		AdmissionID: domain.Digest(contentaddr.Sum([]byte("admission"))),
		Base:        testBaseRevision(), Host: domain.DaemonHostID, Class: domain.BackendCordonedHostProcess,
		Harness: domain.HarnessClientAntigravityCLI, Model: "gemini-4-neon", Effort: "high",
		PromptDelivery: AntigravityACPPromptDelivery, PromptDigest: domain.Digest(contentaddr.Sum(acpWriterPrompt)),
		InputsDigest: InputFilesDigest(testInputs("task/shot.png", "png")),
	}
}

func acpWriterEvidence() ACPWriterEvidence {
	return ACPWriterEvidence{
		Version: ACPWriterEvidenceVersion, Launch: acpWriterLaunch(), End: ACPWriterEnd{EndedBy: ACPWriterExited},
		SignedOut: new(false),
		Relay: acp.Result{Turns: []acp.TurnResult{
			{Ordinal: 1, Outcome: acp.OutcomeSuperseded},
			{Ordinal: 2, Outcome: acp.OutcomeCompleted, StopReason: "end_turn", Usage: &acp.Usage{OutputTokens: new(int64(7))}},
		}},
	}
}

func TestACPWriterEndedByRegistersEveryMember(t *testing.T) {
	t.Parallel()
	for _, e := range AllACPWriterEndedBy {
		if !e.valid() {
			t.Errorf("%q is registered but not valid", e)
		}
	}
	if ACPWriterEndedBy("").valid() {
		t.Error("the empty process end is valid")
	}
}

func TestACPWriterLaunchRefusesAnIncompleteBinding(t *testing.T) {
	t.Parallel()
	if err := acpWriterLaunch().Validate(); err != nil {
		t.Fatalf("a whole binding: %v", err)
	}
	launch := reflect.TypeFor[ACPWriterLaunch]()
	for i := range launch.NumField() {
		l := acpWriterLaunch()
		name := launch.Field(i).Name
		reflect.ValueOf(&l).Elem().Field(i).SetZero()
		if err := l.Validate(); (err == nil) != (name == "Effort") {
			t.Errorf("with no %s: Validate = %v", name, err)
		}
	}
	for name, edit := range map[string]func(*ACPWriterLaunch){
		"another harness":       func(l *ACPWriterLaunch) { l.Harness = domain.HarnessClientClaudeCode },
		"another class":         func(l *ACPWriterLaunch) { l.Class = domain.BackendUncordonedSimulatorHostProcess },
		"another vendor":        func(l *ACPWriterLaunch) { l.Model = "claude-opus-5-5" },
		"a model that's a flag": func(l *ACPWriterLaunch) { l.Model = "--gemini" },
		"an effort flag":        func(l *ACPWriterLaunch) { l.Effort = "--yolo" },
		"another delivery":      func(l *ACPWriterLaunch) { l.PromptDelivery = "stdin_v1" },
	} {
		l := acpWriterLaunch()
		edit(&l)
		if err := l.Validate(); err == nil {
			t.Errorf("%s: Validate = nil", name)
		}
	}
}

func TestACPWriterLaunchHoldsThePromptAndInputsItNames(t *testing.T) {
	t.Parallel()
	inputs := testInputs("task/shot.png", "png")
	if err := acpWriterLaunch().CheckContent(acpWriterPrompt, inputs); err != nil {
		t.Fatalf("the approved content: %v", err)
	}
	if err := acpWriterLaunch().CheckContent(append([]byte("x"), acpWriterPrompt...), inputs); err == nil {
		t.Error("another prompt was accepted")
	}
	for name, files := range map[string][]InputFile{
		"none": nil, "another name": testInputs("task/other.png", "png"), "another body": testInputs("task/shot.png", "gif"),
	} {
		if err := acpWriterLaunch().CheckContent(acpWriterPrompt, files); err == nil {
			t.Errorf("input files (%s) were accepted", name)
		}
	}
	for name, prompt := range map[string]string{
		"empty": "", "a slash command": "/quit", "not UTF-8": "\xff", "oversized": strings.Repeat("x", acp.MaxPromptBytes+1),
	} {
		l := acpWriterLaunch()
		l.PromptDigest = domain.Digest(contentaddr.Sum([]byte(prompt)))
		if err := l.CheckContent([]byte(prompt), inputs); err == nil {
			t.Errorf("an unsendable prompt (%s) was accepted", name)
		}
	}
}

func TestCheckACPWriterEndBindsTheResultToItsLaunch(t *testing.T) {
	t.Parallel()
	want, clean := acpWriterLaunch(), ACPWriterEnd{EndedBy: ACPWriterExited}
	proven := acpWriterEvidence()
	if err := CheckACPWriterEnd(&want, &proven, clean); err != nil {
		t.Fatalf("a matching result: %v", err)
	}
	if err := CheckACPWriterEnd(nil, nil, clean); err != nil {
		t.Fatalf("another provider's end: %v", err)
	}

	launch := reflect.TypeFor[ACPWriterLaunch]()
	other := ACPWriterLaunch{
		InvocationID: "inv-2", RunID: "run-2", WorkflowRunID: "workflow-2",
		AdmissionID: domain.Digest(contentaddr.Sum([]byte("another admission"))), Base: testBaseRevision(),
		Host: "h0123456789abcdef", Class: domain.BackendUncordonedSimulatorHostProcess, Harness: domain.HarnessClientClaudeCode,
		Model: "gemini-4-pro", Effort: "low", PromptDelivery: "stdin_v1",
		PromptDigest: domain.Digest(contentaddr.Sum([]byte("p"))), InputsDigest: domain.Digest(contentaddr.Sum([]byte("i"))),
	}
	other.Base.BaseSHA = strings.Repeat("f", len(other.Base.BaseSHA))
	for i := range launch.NumField() {
		for _, end := range []ACPWriterEnd{clean, {EndedBy: ACPWriterExited, ExitCode: 1}, {EndedBy: ACPWriterCanceled}} {
			got := acpWriterEvidence()
			got.End = end
			reflect.ValueOf(&got.Launch).Elem().Field(i).Set(reflect.ValueOf(other).Field(i))
			if err := CheckACPWriterEnd(&want, &got, end); !errors.Is(err, ErrACPWriterUnproven) {
				t.Errorf("a swapped %s at %+v = %v, want ErrACPWriterUnproven", launch.Field(i).Name, end, err)
			}
		}
	}
}

func TestCheckACPWriterEndNeverTakesExitZeroForSuccess(t *testing.T) {
	t.Parallel()
	turns := func(outcomes ...acp.Outcome) func(*ACPWriterEvidence) {
		return func(e *ACPWriterEvidence) {
			e.Relay.Turns = nil
			for i, o := range outcomes {
				turn := acp.TurnResult{Ordinal: i + 1, Outcome: o}
				if o == acp.OutcomeCompleted {
					turn.StopReason = "end_turn"
				}
				e.Relay.Turns = append(e.Relay.Turns, turn)
			}
		}
	}
	want, clean := acpWriterLaunch(), ACPWriterEnd{EndedBy: ACPWriterExited}
	for name, edit := range map[string]func(*ACPWriterEvidence){
		"another version":     func(e *ACPWriterEvidence) { e.Version = "freeside.cordon.acp-result/v1" },
		"another exit code":   func(e *ACPWriterEvidence) { e.End.ExitCode = 1 },
		"another end":         func(e *ACPWriterEvidence) { e.End.EndedBy = ACPWriterStalled },
		"signed out":          func(e *ACPWriterEvidence) { e.SignedOut = new(true) },
		"a silent sign-in":    func(e *ACPWriterEvidence) { e.SignedOut = nil },
		"a failed relay":      func(e *ACPWriterEvidence) { e.Relay.Failure = "the pipe closed" },
		"no turn":             turns(),
		"refused":             turns(acp.OutcomeRefused),
		"canceled":            turns(acp.OutcomeCancelled),
		"superseded":          turns(acp.OutcomeCompleted, acp.OutcomeSuperseded),
		"lost":                turns(acp.OutcomeLost),
		"failed":              turns(acp.OutcomeFailed),
		"refused, then ended": turns(acp.OutcomeRefused, acp.OutcomeCompleted),
	} {
		got := acpWriterEvidence()
		edit(&got)
		if err := CheckACPWriterEnd(&want, &got, clean); !errors.Is(err, ErrACPWriterUnproven) {
			t.Errorf("%s: %v, want ErrACPWriterUnproven", name, err)
		}
	}
	if err := CheckACPWriterEnd(&want, nil, clean); !errors.Is(err, ErrACPWriterUnproven) {
		t.Errorf("a clean end with no evidence = %v, want ErrACPWriterUnproven", err)
	}
	if err := CheckACPWriterEnd(&want, nil, ACPWriterEnd{EndedBy: ACPWriterStalled, ExitCode: -1}); err != nil {
		t.Errorf("a stalled end with no evidence = %v", err)
	}
	if err := CheckACPWriterEnd(&want, nil, ACPWriterEnd{EndedBy: "vanished"}); !errors.Is(err, ErrACPWriterUnproven) {
		t.Errorf("an unknown end = %v, want ErrACPWriterUnproven", err)
	}
	proven := acpWriterEvidence()
	if err := CheckACPWriterEnd(nil, &proven, clean); !errors.Is(err, ErrACPWriterUnproven) {
		t.Errorf("evidence for a launch that asked for none = %v, want ErrACPWriterUnproven", err)
	}
	failed := acpWriterEvidence()
	failed.End, failed.SignedOut = ACPWriterEnd{EndedBy: ACPWriterExited, ExitCode: 3}, new(true)
	if err := CheckACPWriterEnd(&want, &failed, failed.End); err != nil {
		t.Errorf("a failed end carrying its own evidence = %v", err)
	}
}
