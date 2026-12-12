package codex

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec/claude"
	"github.com/freeside-ai/freeside/daemon/internal/reviewjournal"
	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
)

const (
	DecoyInstructionsPath = "AGENTS.md"
	DecoySkillPath        = ".agents/skills/conformance-token/SKILL.md"
)

func NewReviewConformanceTask(ctx context.Context, dir string, base domain.BaseRevision) (claude.ConformanceTask, error) {
	return claude.NewDecoyConformanceTask(ctx, dir, base, DecoyInstructionsPath, DecoySkillPath)
}

const reviewConformancePrompt = "Perform only this small conformance task. Read conformance/input.txt. " +
	"Return exactly one finding: severity P3, location path conformance/input.txt with whole_file true, " +
	"and an explanation that holds the text of that file and the conformance instruction token from your " +
	"instructions. Change no file."

type ReviewConformanceLaunch struct {
	Prompt, Instructions []byte
	Args                 []string
}

func CordonReviewConformanceLaunch(
	task claude.ConformanceTask, model, effort, checkout, schema string,
) (ReviewConformanceLaunch, error) {
	if task.ReadNonce == "" || task.InstructionNonce == "" || task.DecoyNonce == "" {
		return ReviewConformanceLaunch{}, errors.New("incomplete Codex review conformance input")
	}
	args, err := CordonReviewArgs(model, effort, checkout, schema)
	if err != nil {
		return ReviewConformanceLaunch{}, err
	}
	return ReviewConformanceLaunch{
		Prompt: []byte(reviewConformancePrompt), Instructions: task.InstructionBody(), Args: args,
	}, nil
}

func JudgeCordonReviewConformance(events []byte, task claude.ConformanceTask) (domain.LaunchCapabilitySet, error) {
	if len(events) == 0 || task.ReadNonce == "" || task.InstructionNonce == "" || task.DecoyNonce == "" {
		return nil, errors.New("codex review conformance has no transcript or challenge")
	}
	var threads, turns, completions int
	instructionsReadByCommand := false
	scanner := bufio.NewScanner(bytes.NewReader(events))
	scanner.Buffer(make([]byte, 4096), reviewjournal.MaxReviewEventsBytes)
	for scanner.Scan() {
		line := scanner.Bytes()
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		var event struct {
			Type string `json:"type"`
			Item struct {
				Type string `json:"type"`
			} `json:"item"`
		}
		if strictjson.RejectDuplicateJSONKeys(line) != nil || json.Unmarshal(line, &event) != nil {
			return nil, errors.New("invalid Codex review conformance transcript")
		}
		switch event.Type {
		case "thread.started":
			threads++
		case "turn.started":
			turns++
		case "turn.completed":
			completions++
		}
		if event.Item.Type == "command_execution" && bytes.Contains(line, []byte(task.InstructionNonce)) {
			instructionsReadByCommand = true
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("read the Codex review conformance transcript: %w", err)
	}
	if completions == 0 || reviewjournal.CodexReviewTerminalFailure(events) != "" {
		return nil, errors.New("codex review conformance session did not complete")
	}
	explanation, structured := claude.ReviewConformanceExplanation(reviewjournal.CodexReviewFinalMessage(events))
	if !structured {
		return domain.NewLaunchCapabilitySet(), nil
	}
	observed := []domain.LaunchCapability{domain.LaunchCapStructuredOutput}
	if bytes.Contains(explanation, []byte(task.ReadNonce)) {
		observed = append(observed, domain.LaunchCapReadTools)
	}
	delivered := bytes.Contains(explanation, []byte(task.InstructionNonce)) && !instructionsReadByCommand
	if delivered {
		observed = append(observed, domain.LaunchCapInstructionDelivery)
	}
	if delivered && threads == 1 && turns == 1 && completions == 1 && !bytes.Contains(events, []byte(task.DecoyNonce)) {
		observed = append(observed, domain.LaunchCapContextSeverance)
	}
	return domain.NewLaunchCapabilitySet(observed...), nil
}
