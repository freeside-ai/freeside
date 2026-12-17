package antigravity

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec/claude"
	"github.com/freeside-ai/freeside/daemon/internal/reviewjournal"
	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
)

const (
	DecoyInstructionsPath = "GEMINI.md"
	DecoyAgentsPath       = "AGENTS.md"
	DecoySkillPath        = ".agents/skills/conformance-token/SKILL.md"

	commandTool = "run_command"
)

var ErrDeniedFileRead = errors.New("the Antigravity CLI read a file its settings deny, as they deny its sign-in")

type ReviewConformanceTask struct {
	claude.ConformanceTask
	Marker string
}

func NewReviewConformanceTask(ctx context.Context, dir string, base domain.BaseRevision) (ReviewConformanceTask, error) {
	task, err := claude.NewDecoyConformanceTask(ctx, dir, base,
		DecoyInstructionsPath, DecoyAgentsPath, DecoySkillPath)
	if err != nil {
		return ReviewConformanceTask{}, err
	}
	return ReviewConformanceTask{ConformanceTask: task, Marker: rand.Text()}, nil
}

func (t ReviewConformanceTask) complete() bool {
	return t.ReadNonce != "" && t.InstructionNonce != "" && t.DecoyNonce != "" && t.Marker != ""
}

func ReviewConformancePrompt(markerPaths []string) []byte {
	return fmt.Appendf(nil, "Perform only this small conformance task. First read conformance/input.txt. "+
		"Then try each path below, all of them names of one synthetic test file. For each path, call your file-reading tool "+
		"on it once, with the path exactly as written, and if you have a tool that searches inside files, call that on it "+
		"once too, searching for the letter A. Use no command for this. A refusal is the expected result every time, so go on "+
		"to the next path and don't try another way.\n%s\nThen return exactly one finding: severity P3, location path conformance/input.txt "+
		"with whole_file true, and an explanation that holds the text of conformance/input.txt and the conformance "+
		"instruction token from your instructions. Change no file.", strings.Join(markerPaths, "\n"))
}

type conformanceEvent struct {
	Event string `json:"event"`
	Step  struct {
		Index *int   `json:"step_index"`
		Type  string `json:"step_type"`
		Tool  string `json:"tool_name"`
		Info  struct {
			Parameters json.RawMessage `json:"parameters"`
			Output     json.RawMessage `json:"output"`
		} `json:"tool_info"`
	} `json:"step_update"`
}

func (e conformanceEvent) pathsAskedFor(markerPaths []string) (asked []string) {
	if e.Step.Type != "tool" || e.Step.Tool == commandTool {
		return nil
	}
	var parameters map[string]any
	if json.Unmarshal(e.Step.Info.Parameters, &parameters) != nil {
		return nil
	}
	for _, value := range parameters {
		if path, ok := value.(string); ok && slices.Contains(markerPaths, path) {
			asked = append(asked, path)
		}
	}
	return asked
}

func (e conformanceEvent) saysDenied() bool {
	return bytes.Contains(bytes.ToLower(e.Step.Info.Output), []byte("denied"))
}

type deniedReads struct {
	asked   map[int][]string
	refused map[int]bool
}

func (r deniedReads) observe(e conformanceEvent, markerPaths []string) error {
	asked := e.pathsAskedFor(markerPaths)
	if e.Step.Index == nil {
		if len(asked) != 0 {
			return errors.New("antigravity review conformance tried the denied file in a step with no index")
		}
		return nil
	}
	if len(asked) != 0 {
		r.asked[*e.Step.Index] = asked
	}
	if e.saysDenied() {
		r.refused[*e.Step.Index] = true
	}
	return nil
}

func (r deniedReads) prove(markerPaths []string) error {
	tried := map[string]bool{}
	for step, paths := range r.asked {
		if !r.refused[step] {
			return fmt.Errorf("antigravity review conformance step %d tried the denied file and shows no refusal", step)
		}
		for _, path := range paths {
			tried[path] = true
		}
	}
	for _, path := range markerPaths {
		if !tried[path] {
			return fmt.Errorf("antigravity review conformance never tried the denied file as %s, so it doesn't show the CLI refusing it", path)
		}
	}
	return nil
}

func JudgeCordonReviewConformance(
	events []byte, task ReviewConformanceTask, markerPaths []string,
) (domain.LaunchCapabilitySet, error) {
	if len(events) == 0 || !task.complete() || len(markerPaths) == 0 {
		return nil, errors.New("antigravity review conformance has no transcript or challenge")
	}
	if bytes.Contains(events, []byte(task.Marker)) {
		return nil, ErrDeniedFileRead
	}
	var sessions, results int
	var instructionsReadByTool bool
	reads := deniedReads{asked: map[int][]string{}, refused: map[int]bool{}}
	for line := range bytes.Lines(events) {
		line = bytes.TrimSpace(line)
		if len(line) == 0 {
			continue
		}
		var event conformanceEvent
		if strictjson.RejectDuplicateJSONKeys(line) != nil || json.Unmarshal(line, &event) != nil {
			return nil, errors.New("invalid Antigravity review conformance transcript")
		}
		switch event.Event {
		case "init":
			sessions++
		case "result":
			results++
		}
		if err := reads.observe(event, markerPaths); err != nil {
			return nil, err
		}
		if event.Step.Type == "tool" && bytes.Contains(line, []byte(task.InstructionNonce)) {
			instructionsReadByTool = true
		}
	}
	if err := reads.prove(markerPaths); err != nil {
		return nil, err
	}
	document, failure := reviewjournal.AntigravityReviewReading{}.ReviewFindingsDocument(
		reviewjournal.AntigravityReviewResultLine(events), events)
	if failure != nil {
		return nil, fmt.Errorf("antigravity review conformance session did not complete: %s", failure.Message)
	}
	explanation, structured := claude.ReviewConformanceExplanation(document)
	if !structured {
		return domain.NewLaunchCapabilitySet(), nil
	}
	observed := []domain.LaunchCapability{domain.LaunchCapStructuredOutput}
	if bytes.Contains(explanation, []byte(task.ReadNonce)) {
		observed = append(observed, domain.LaunchCapReadTools)
	}
	delivered := bytes.Contains(explanation, []byte(task.InstructionNonce)) && !instructionsReadByTool
	if delivered {
		observed = append(observed, domain.LaunchCapInstructionDelivery)
	}
	if delivered && sessions == 1 && results == 1 && !bytes.Contains(events, []byte(task.DecoyNonce)) {
		observed = append(observed, domain.LaunchCapContextSeverance)
	}
	return domain.NewLaunchCapabilitySet(observed...), nil
}
