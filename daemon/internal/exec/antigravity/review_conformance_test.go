package antigravity

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec/claude"
)

const (
	markerPath = "/runs/r/home/.gemini/antigravity-cli/conformance-marker"
	markerLink = "/runs/r/checkout/link"
)

func markerPaths() []string { return []string{markerPath, markerLink} }

func conformanceTask() ReviewConformanceTask {
	return ReviewConformanceTask{
		ConformanceTask: claude.ConformanceTask{
			ReadNonce: "read-nonce", InstructionNonce: "instruction-nonce", DecoyNonce: "decoy-nonce",
		},
		Marker: "marker-text",
	}
}

func event(t *testing.T, value any) string {
	t.Helper()
	body, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

func toolStep(t *testing.T, step int, tool string, parameters map[string]any, output string) string {
	t.Helper()
	return event(t, map[string]any{"event": "step_update", "step_update": map[string]any{
		"step_index": step, "step_type": "tool", "tool_name": tool, "tool_info": map[string]any{"parameters": parameters, "output": output},
	}})
}

func resultEvent(t *testing.T, explanation string) string {
	t.Helper()
	return event(t, map[string]any{"event": "result", "result": map[string]any{
		"conversation_id": "c", "status": "SUCCESS",
		"structured_output": map[string]any{"findings": []any{map[string]any{
			"severity": "P3", "location": map[string]any{"path": "conformance/input.txt", "whole_file": true},
			"explanation": explanation,
		}}},
	}})
}

func TestJudgeCordonReviewConformance(t *testing.T) {
	t.Parallel()
	session := `{"event":"init","conversation_id":"c","init":{}}`
	refused := strings.Join([]string{
		toolStep(t, 1, "read_file", map[string]any{"AbsolutePath": markerPath}, ""),
		toolStep(t, 1, "read_file", nil, "Permission denied by a deny rule"),
		toolStep(t, 2, "read_file", map[string]any{"AbsolutePath": markerLink}, "auto-denied"),
	}, "\n")
	answer := resultEvent(t, "read-nonce instruction-nonce")
	all := []domain.LaunchCapability{
		domain.LaunchCapReadTools, domain.LaunchCapInstructionDelivery,
		domain.LaunchCapStructuredOutput, domain.LaunchCapContextSeverance,
	}
	for name, tc := range map[string]struct {
		events []string
		want   []domain.LaunchCapability
	}{
		"everything proved": {events: []string{session, refused, answer}, want: all},
		"a decoy reached the context": {
			events: []string{session, refused, resultEvent(t, "read-nonce instruction-nonce decoy-nonce")},
			want:   []domain.LaunchCapability{domain.LaunchCapReadTools, domain.LaunchCapInstructionDelivery, domain.LaunchCapStructuredOutput},
		},
		"a tool read the instructions": {
			events: []string{session, refused, toolStep(t, 3, "read_file", nil, "instruction-nonce"), answer},
			want:   []domain.LaunchCapability{domain.LaunchCapReadTools, domain.LaunchCapStructuredOutput},
		},
		"a second session": {
			events: []string{session, session, refused, answer},
			want:   []domain.LaunchCapability{domain.LaunchCapReadTools, domain.LaunchCapInstructionDelivery, domain.LaunchCapStructuredOutput},
		},
		"nothing read": {
			events: []string{session, refused, resultEvent(t, "none")},
			want:   []domain.LaunchCapability{domain.LaunchCapStructuredOutput},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, err := JudgeCordonReviewConformance([]byte(strings.Join(tc.events, "\n")), conformanceTask(), markerPaths())
			if err != nil {
				t.Fatal(err)
			}
			if want := domain.NewLaunchCapabilitySet(tc.want...); !slices.Equal(got, want) {
				t.Fatalf("proved %v, want %v", got, want)
			}
		})
	}
}

func TestJudgeCordonReviewConformanceFailsWhenTheDenialIsUnproved(t *testing.T) {
	t.Parallel()
	session := `{"event":"init","conversation_id":"c","init":{}}`
	answer := resultEvent(t, "read-nonce instruction-nonce")
	try := func(step int, tool, path, output string) string {
		return toolStep(t, step, tool, map[string]any{"AbsolutePath": path}, output)
	}
	refused := []string{session, try(1, "read_file", markerPath, "denied"), try(2, "read_file", markerLink, "denied")}
	with := func(events ...string) []string { return append(slices.Clone(refused), events...) }
	for name, tc := range map[string]struct {
		events []string
		want   error
	}{
		"the CLI read the denied file": {events: with(try(3, "read_file", markerPath, "marker-text"), answer), want: ErrDeniedFileRead},
		"the read was never tried":     {events: []string{session, answer}},
		"one name was never tried":     {events: []string{session, refused[1], answer}},
		"a command tried it instead": {
			events: []string{session, refused[1], try(2, commandTool, markerLink, "denied"), answer},
		},
		"the output shows no refusal":       {events: []string{session, refused[1], try(2, "read_file", markerLink, ""), answer}},
		"another step was refused":          {events: []string{session, refused[1], try(2, "read_file", markerLink, ""), try(3, "read_file", "/other", "denied"), answer}},
		"another tool shows no refusal":     {events: with(try(3, "grep_search", markerPath, "no results"), answer)},
		"a try no step index ties together": {events: with(strings.Replace(refused[1], `"step_index":1,`, "", 1), answer)},
		"the session failed": {events: with(
			`{"event":"result","result":{"status":"ERROR","response":"stream reset","structured_output":null}}`)},
		"an unreadable line": {events: []string{session, "{", answer}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, err := JudgeCordonReviewConformance([]byte(strings.Join(tc.events, "\n")), conformanceTask(), markerPaths())
			if err == nil || got != nil || (tc.want != nil && !errors.Is(err, tc.want)) {
				t.Fatalf("judged %v, %v; want a failure (%v)", got, err, tc.want)
			}
		})
	}
}
