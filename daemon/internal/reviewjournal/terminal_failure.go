package reviewjournal

import (
	"bytes"
	"encoding/json"
	"strings"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
)

const CodexReviewAccessFailureExitStatus = 78

func classifyCodexTerminalFailure(events []byte, exitStatus int) (domain.ReviewFailureClass, string) {
	if line, ok := codexUnfinishedTurnRejection(events); ok && exitStatus != 0 {
		return domain.ReviewFailureConfiguration, line
	}
	return ClassifyReviewTerminalFailure(CodexReviewReading{}, nil, events)
}

func ClassifyReviewTerminalFailure(
	provider ReviewReading, result, events []byte,
) (domain.ReviewFailureClass, string) {
	message := provider.TerminalFailureMessage(result, events)
	text := strings.ToLower(message)
	switch {
	case codexRefreshAttemptFailure([]byte(message)):
		return domain.ReviewFailureConfiguration, message
	case strings.Contains(text, "quota"), strings.Contains(text, "rate limit"),
		strings.Contains(text, "too many requests"), strings.Contains(text, "usage limit"):
		return domain.ReviewFailureQuota, message
	case strings.Contains(text, "authentication"), strings.Contains(text, "unauthorized"),
		strings.Contains(text, "invalid api key"), strings.Contains(text, "configuration"):
		return domain.ReviewFailureConfiguration, message
	default:
		return domain.ReviewFailureTransient, message
	}
}

func codexTerminalFailureMessage(events []byte) string {
	message, _ := CodexTerminalFailure(events)
	return message
}

func CodexTerminalFailure(events []byte) (string, bool) {
	var message string
	var failed bool
	for line := range bytes.SplitSeq(events, []byte("\n")) {
		eventType, eventMessage, ok := CodexTurnEvent(line)
		if !ok {
			continue
		}
		switch eventType {
		case "turn.started":
			message, failed = "", true
		case "turn.failed":
			message, failed = eventMessage, true
		case "turn.completed":
			message, failed = "", false
		}
	}
	return message, failed
}

func codexUnfinishedTurnRejection(events []byte) (string, bool) {
	var rejection string
	var open bool
	for line := range bytes.SplitSeq(events, []byte("\n")) {
		if eventType, _, ok := CodexTurnEvent(line); ok {
			switch eventType {
			case "turn.started":
				rejection, open = "", true
			case "turn.failed", "turn.completed":
				rejection, open = "", false
			}
			continue
		}
		text := strings.TrimSpace(string(line))
		if !open || rejection != "" || strings.HasPrefix(text, "{") {
			continue
		}
		lower := strings.ToLower(text)
		if strings.Contains(lower, "401 unauthorized") || strings.Contains(lower, "auth error: 401") {
			rejection = text
		}
	}
	return rejection, open && rejection != ""
}

func CodexTurnEvent(line []byte) (eventType, message string, ok bool) {
	var event struct {
		Type  string `json:"type"`
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := strictjson.RejectDuplicateJSONKeys(line); err != nil {
		return "", "", false
	}
	if err := json.Unmarshal(line, &event); err != nil {
		return "", "", false
	}
	return event.Type, event.Error.Message, true
}

func codexRefreshAttemptFailure(events []byte) bool {
	text := strings.ToLower(string(events))
	return strings.Contains(text, "failed to refresh token") ||
		strings.Contains(text, "refresh token was already used") ||
		strings.Contains(text, "invalid 'refresh_token'") ||
		strings.Contains(text, "could not be refreshed") ||
		strings.Contains(text, strings.TrimPrefix(runnerio.CodexAuthRefreshEndpoint, "https://"))
}
