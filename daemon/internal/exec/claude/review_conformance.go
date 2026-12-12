package claude

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/reviewjournal"
	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
)

const reviewConformancePrompt = "Perform only this small conformance task. Read conformance/input.txt. " +
	"Return exactly one finding: severity P3, location path conformance/input.txt with whole_file true, " +
	"and an explanation that holds the text of that file and the conformance instruction token from your " +
	"system instructions. Change no file."

type ReviewConformanceLaunch struct {
	Prompt, Instructions []byte
	Args                 []string
}

func CordonReviewConformanceLaunch(task ConformanceTask, model, effort string) (ReviewConformanceLaunch, error) {
	if task.ReadNonce == "" || task.InstructionNonce == "" {
		return ReviewConformanceLaunch{}, errors.New("incomplete Claude review conformance input")
	}
	args, err := CordonReviewArgs(model, effort)
	if err != nil {
		return ReviewConformanceLaunch{}, err
	}
	return ReviewConformanceLaunch{
		Prompt: []byte(reviewConformancePrompt), Instructions: task.instructions().Body, Args: args,
	}, nil
}

func JudgeCordonReviewConformance(events []byte, task ConformanceTask) (domain.LaunchCapabilitySet, error) {
	if len(events) == 0 || task.ReadNonce == "" || task.InstructionNonce == "" {
		return nil, errors.New("claude review conformance has no transcript or challenge")
	}
	var (
		severed, completed bool
		findings           []byte
	)
	scanner := bufio.NewScanner(bytes.NewReader(events))
	scanner.Buffer(make([]byte, 4096), reviewjournal.MaxReviewEventsBytes)
	for scanner.Scan() {
		line := scanner.Bytes()
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		var record struct {
			Type             string            `json:"type"`
			Subtype          string            `json:"subtype"`
			MCPServers       []json.RawMessage `json:"mcp_servers"`
			Plugins          []json.RawMessage `json:"plugins"`
			IsError          *bool             `json:"is_error"`
			StructuredOutput json.RawMessage   `json:"structured_output"`
		}
		if strictjson.RejectDuplicateJSONKeys(line) != nil || json.Unmarshal(line, &record) != nil {
			return nil, errors.New("invalid Claude review conformance transcript")
		}
		switch record.Type {
		case "system":
			if record.Subtype == "init" {
				severed = record.MCPServers != nil && len(record.MCPServers) == 0 &&
					record.Plugins != nil && len(record.Plugins) == 0
			}
		case "result":
			completed = record.Subtype == "success" && record.IsError != nil && !*record.IsError
			findings = record.StructuredOutput
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("read the Claude review conformance transcript: %w", err)
	}
	if !completed {
		return nil, errors.New("claude review conformance session did not complete")
	}
	var observed []domain.LaunchCapability
	if severed {
		observed = append(observed, domain.LaunchCapContextSeverance)
	}
	explanation, structured := ReviewConformanceExplanation(findings)
	if structured {
		observed = append(observed, domain.LaunchCapStructuredOutput)
	}
	if structured && bytes.Contains(explanation, []byte(task.ReadNonce)) {
		observed = append(observed, domain.LaunchCapReadTools)
	}
	if structured && bytes.Contains(explanation, []byte(task.InstructionNonce)) {
		observed = append(observed, domain.LaunchCapInstructionDelivery)
	}
	return domain.NewLaunchCapabilitySet(observed...), nil
}

func ReviewConformanceExplanation(findings []byte) ([]byte, bool) {
	var document struct {
		Findings []struct {
			Severity string `json:"severity"`
			Location struct {
				Path      string `json:"path"`
				WholeFile bool   `json:"whole_file"`
			} `json:"location"`
			Explanation string `json:"explanation"`
		} `json:"findings"`
	}
	if len(findings) == 0 || strictjson.RejectDuplicateJSONKeys(findings) != nil || json.Unmarshal(findings, &document) != nil ||
		len(document.Findings) != 1 {
		return nil, false
	}
	finding := document.Findings[0]
	if !slices.Contains([]string{"P0", "P1", "P2", "P3"}, finding.Severity) || finding.Location.Path == "" {
		return nil, false
	}
	return []byte(finding.Explanation), true
}
