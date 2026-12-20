package runnerio

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/freeside-ai/freeside/daemon/internal/acp"
	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

const (
	AntigravityACPPromptDelivery = "antigravity_acp_v1"
	ACPWriterEvidenceVersion     = "freeside.runner.acp-writer/v1"
)

var ErrACPWriterUnproven = errors.New("the ACP writer's result does not prove the approved launch completed")

type ACPWriterLaunch struct {
	InvocationID   domain.InvocationID       `json:"invocation_id"`
	RunID          string                    `json:"run_id"`
	WorkflowRunID  domain.RunID              `json:"workflow_run_id"`
	AdmissionID    domain.Digest             `json:"admission_id"`
	Base           domain.BaseRevision       `json:"base"`
	Host           domain.ExecutionHostID    `json:"host"`
	Class          domain.RunnerBackendClass `json:"class"`
	Harness        domain.HarnessClientKind  `json:"harness"`
	Model          string                    `json:"model"`
	Effort         string                    `json:"effort"`
	PromptDelivery string                    `json:"prompt_delivery"`
	PromptDigest   domain.Digest             `json:"prompt_digest"`
	InputsDigest   domain.Digest             `json:"inputs_digest"`
}

func (l ACPWriterLaunch) Validate() error {
	switch {
	case l.InvocationID == "" || l.RunID == "" || l.WorkflowRunID == "" || l.Host == "":
		return errors.New("an ACP writer launch needs its invocation, run, workflow run, and host")
	case !contentaddr.Valid(string(l.AdmissionID)):
		return fmt.Errorf("an ACP writer launch's admission %q is not a digest", l.AdmissionID)
	case l.Class != domain.BackendCordonedHostProcess:
		return fmt.Errorf("an ACP writer does not launch under runner class %q", l.Class)
	case l.Harness != domain.HarnessClientAntigravityCLI:
		return fmt.Errorf("harness %q launches no ACP writer", l.Harness)
	case !ACPModel(l.Model):
		return fmt.Errorf("an ACP writer runs only a Google model, not %q", l.Model)
	case !LaunchOptionValue(l.Effort):
		return fmt.Errorf("an ACP writer's effort %q is not a plain value", l.Effort)
	case l.PromptDelivery != AntigravityACPPromptDelivery:
		return fmt.Errorf("an ACP writer takes no %q prompt", l.PromptDelivery)
	case !contentaddr.Valid(string(l.PromptDigest)) || !contentaddr.Valid(string(l.InputsDigest)):
		return errors.New("an ACP writer launch needs the digests of its prompt and input files")
	}
	if err := l.Base.Validate(); err != nil {
		return fmt.Errorf("an ACP writer launch's base: %w", err)
	}
	return nil
}

func (l ACPWriterLaunch) CheckContent(prompt []byte, inputs []InputFile) error {
	if !SendableACPPrompt(prompt) {
		return fmt.Errorf("an ACP writer needs a UTF-8 prompt of at most %d bytes that is no slash command", acp.MaxPromptBytes)
	}
	if domain.Digest(contentaddr.Sum(prompt)) != l.PromptDigest {
		return errors.New("the ACP writer's prompt is not the one its launch names")
	}
	if InputFilesDigest(inputs) != l.InputsDigest {
		return errors.New("the ACP writer's input files are not the ones its launch names")
	}
	return nil
}

func InputFilesDigest(files []InputFile) domain.Digest {
	body, err := json.Marshal(append([]InputFile{}, files...))
	if err != nil {
		panic(fmt.Sprintf("marshal input files: %v", err))
	}
	return domain.Digest(contentaddr.Sum(body))
}

func ACPModel(model string) bool {
	return model != "" && LaunchOptionValue(model) &&
		domain.LineageGroupOf(domain.HarnessClientAntigravityCLI, model) == domain.LineageGroupGoogle
}

func SendableACPPrompt(prompt []byte) bool {
	text := string(prompt)
	return acp.Sendable(text) && !acp.IsSlashCommand(text)
}

type ACPWriterEndedBy string

const (
	ACPWriterExited   ACPWriterEndedBy = "exited"
	ACPWriterCanceled ACPWriterEndedBy = "canceled"
	ACPWriterStalled  ACPWriterEndedBy = "stalled"
	ACPWriterLost     ACPWriterEndedBy = "lost"
)

var AllACPWriterEndedBy = []ACPWriterEndedBy{ACPWriterExited, ACPWriterCanceled, ACPWriterStalled, ACPWriterLost}

func (e ACPWriterEndedBy) valid() bool {
	switch e {
	case ACPWriterExited, ACPWriterCanceled, ACPWriterStalled, ACPWriterLost:
		return true
	default:
		return false
	}
}

type ACPWriterEnd struct {
	EndedBy  ACPWriterEndedBy `json:"ended_by"`
	ExitCode int              `json:"exit_code"`
}

func (e ACPWriterEnd) clean() bool { return e.EndedBy == ACPWriterExited && e.ExitCode == 0 }

type ACPWriterEvidence struct {
	Version   string          `json:"version"`
	Launch    ACPWriterLaunch `json:"launch"`
	End       ACPWriterEnd    `json:"end"`
	Relay     acp.Result      `json:"relay"`
	SignedOut *bool           `json:"signed_out"`
}

func (e ACPWriterEvidence) Validate() error {
	if e.Version != ACPWriterEvidenceVersion {
		return fmt.Errorf("its version is %q", e.Version)
	}
	if err := e.Launch.Validate(); err != nil {
		return err
	}
	if !e.End.EndedBy.valid() || e.End.ExitCode < -1 || e.End.ExitCode > 255 {
		return fmt.Errorf("its process end %q with exit code %d is invalid", e.End.EndedBy, e.End.ExitCode)
	}
	if e.SignedOut == nil {
		return errors.New("it does not say whether the CLI was signed out")
	}
	return e.Relay.Validate()
}

func (e *ACPWriterEvidence) Clone() *ACPWriterEvidence {
	if e == nil {
		return nil
	}
	clone := *e
	clone.Relay.Turns = slices.Clone(e.Relay.Turns)
	return &clone
}

func CheckACPWriterEnd(want *ACPWriterLaunch, got *ACPWriterEvidence, end ACPWriterEnd) error {
	refuse := func(reason string) error { return fmt.Errorf("%w: %s", ErrACPWriterUnproven, reason) }
	switch {
	case want == nil && got == nil:
		return nil
	case want == nil:
		return refuse("the launch asked for no ACP writer, and the result carries one's evidence")
	case !end.EndedBy.valid():
		return refuse("the process end is unknown")
	case got == nil && end.clean():
		return refuse("the result carries no evidence")
	case got == nil:
		return nil
	}
	if err := got.Validate(); err != nil {
		return fmt.Errorf("%w: %w", ErrACPWriterUnproven, err)
	}
	if got.Launch != *want {
		return refuse("the evidence names another launch")
	}
	if end.EndedBy == ACPWriterCanceled {
		return nil
	}
	if got.End != end {
		return refuse("the evidence names another process end")
	}
	if end.clean() {
		return got.checkSuccess()
	}
	return nil
}

func (e ACPWriterEvidence) checkSuccess() error {
	switch {
	case e.SignedOut == nil || *e.SignedOut:
		return fmt.Errorf("%w: the CLI was signed out", ErrACPWriterUnproven)
	case e.Relay.Failure != "":
		return fmt.Errorf("%w: the relay failed", ErrACPWriterUnproven)
	case !e.Relay.Succeeded():
		return fmt.Errorf("%w: its last turn did not complete, or an earlier one was stopped", ErrACPWriterUnproven)
	}
	return nil
}
