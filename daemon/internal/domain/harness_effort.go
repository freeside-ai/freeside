package domain

import (
	"fmt"
	"strings"
)

const ClaudeCodeNativeDefaultRouteModelID = "claude-code-native-default"

type EffortTranslation struct {
	Requested EffortLevel
	Native    string
}

func (t EffortTranslation) Clamped() bool {
	return t.Native != "" && t.Native != string(t.Requested)
}

func (t EffortTranslation) Effective() string {
	if t.Native == "" {
		return string(EffortHarnessDefault)
	}
	return t.Native
}

func (t EffortTranslation) String() string {
	if t.Clamped() {
		return fmt.Sprintf("%s → %s", t.Requested, t.Native)
	}
	return t.Effective()
}

func TranslateEffort(client HarnessClientKind, effort EffortLevel) (EffortTranslation, error) {
	switch client {
	case HarnessClientClaudeCode:
		native, ok := claudeCodeNativeEffort(effort)
		if !ok {
			return EffortTranslation{}, fmt.Errorf("claude_code effort %q: %w", effort, ErrEffortUntranslatable)
		}
		return EffortTranslation{Requested: effort, Native: native}, nil
	case HarnessClientCodexCLI:
		native, ok := codexCLINativeEffort(effort)
		if !ok {
			return EffortTranslation{}, fmt.Errorf("codex_cli effort %q: %w", effort, ErrEffortUntranslatable)
		}
		return EffortTranslation{Requested: effort, Native: native}, nil
	case HarnessClientAntigravityCLI:
		native, ok := antigravityCLINativeEffort(effort)
		if !ok {
			return EffortTranslation{}, fmt.Errorf("antigravity_cli effort %q: %w", effort, ErrEffortUntranslatable)
		}
		return EffortTranslation{Requested: effort, Native: native}, nil
	}
	return EffortTranslation{}, fmt.Errorf("harness client %q: %w", client, ErrInvalidHarnessClientKind)
}

func claudeCodeNativeEffort(effort EffortLevel) (string, bool) {
	switch effort {
	case EffortHarnessDefault:
		return "", true
	case EffortLow:
		return "low", true
	case EffortMedium:
		return "medium", true
	case EffortHigh:
		return "high", true
	case EffortMax:
		return "max", true
	}
	return "", false
}

func ClaudeCodeSendableEfforts() []EffortLevel {
	var sendable []EffortLevel
	for _, effort := range AllEffortLevels {
		if _, ok := claudeCodeNativeEffort(effort); ok {
			sendable = append(sendable, effort)
		}
	}
	return sendable
}

func codexCLINativeEffort(effort EffortLevel) (string, bool) {
	switch effort {
	case EffortHarnessDefault:
		return "", true
	case EffortLow:
		return "low", true
	case EffortMedium:
		return "medium", true
	case EffortHigh:
		return "high", true
	case EffortMax:
		return "xhigh", true
	}
	return "", false
}

func CodexCLISendableEfforts() []EffortLevel {
	var sendable []EffortLevel
	for _, effort := range AllEffortLevels {
		if _, ok := codexCLINativeEffort(effort); ok {
			sendable = append(sendable, effort)
		}
	}
	return sendable
}

func antigravityCLINativeEffort(effort EffortLevel) (string, bool) {
	switch effort {
	case EffortHarnessDefault:
		return "", true
	case EffortLow:
		return "low", true
	case EffortMedium:
		return "medium", true
	case EffortHigh:
		return "high", true
	case EffortMax:
		return "xhigh", true
	}
	return "", false
}

func AntigravityCLISendableEfforts() []EffortLevel {
	var sendable []EffortLevel
	for _, effort := range AllEffortLevels {
		if _, ok := antigravityCLINativeEffort(effort); ok {
			sendable = append(sendable, effort)
		}
	}
	return sendable
}

func AntigravityModelEffort(id string) (string, bool) {
	at := strings.LastIndexByte(id, '-')
	if at < 0 {
		return "", false
	}
	suffix := id[at+1:]
	for _, level := range AllEffortLevels {
		if native, ok := antigravityCLINativeEffort(level); ok && native != "" && native == suffix {
			return native, true
		}
	}
	return "", false
}

func ClaudeCodeLaunchModel(routeModelID string) string {
	if routeModelID == ClaudeCodeNativeDefaultRouteModelID {
		return ""
	}
	return routeModelID
}

type AgentLaunchSelection struct {
	RouteModelID    string
	RequestedEffort EffortLevel
	NativeEffort    string
}
