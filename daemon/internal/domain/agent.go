package domain

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
)

const maxAgentNameBytes = 246

const LineupRoleKeyPrefix = "lineup.role."

const lineupShadowSegment = "shadow"

const lineupEscalatedSegment = "escalated"

type LineupSelection struct {
	Names        AgentSelectionNames
	PromptName   string
	PromptDigest Digest
}

func (s LineupSelection) TaskLineSelection() TaskLineSelection {
	return TaskLineSelection{
		EnrollmentID: ClientEnrollmentID(s.Names.Enrollment), ModelID: s.Names.Model, Effort: s.Names.Effort,
	}
}

type LineupShadowLine struct {
	Name      string
	Selection LineupSelection
}

func LineupRoleKey(role RoleName) (string, error) {
	if !role.valid() {
		return "", fmt.Errorf("lineup role %q: %w", role, ErrInvalidRoleName)
	}
	return LineupRoleKeyPrefix + string(role), nil
}

func LineupShadowKey(role RoleName, shadowName string) (string, error) {
	key, err := LineupRoleKey(role)
	if err != nil {
		return "", err
	}
	if role.LaunchShape() != LaunchShapeWardless {
		return "", fmt.Errorf("lineup shadow line for role %q: %w", role, ErrLineupShadowOnWardRole)
	}
	if !validAgentName(shadowName) {
		return "", fmt.Errorf("lineup shadow name %q: %w", shadowName, ErrInvalidAgentName)
	}
	return key + "." + lineupShadowSegment + "." + shadowName, nil
}

func LineupEscalatedKey(role RoleName, enrollmentID string) (string, error) {
	key, err := LineupRoleKey(role)
	if err != nil {
		return "", err
	}
	if role != RoleSpecifier {
		return "", fmt.Errorf("lineup escalated line for role %q: %w", role, ErrLineupEscalatedRole)
	}
	if enrollmentID == "" || !ValidLaunchOptionValue(enrollmentID) {
		return "", fmt.Errorf("lineup escalated enrollment: %w", ErrInvalidLineupKey)
	}
	return key + "." + lineupEscalatedSegment + "." + enrollmentID, nil
}

func ParseLineupSelection(value string) (LineupSelection, error) {
	malformed := func(part string) error {
		return fmt.Errorf("lineup selection %q %s: %w", value, part, ErrInvalidLineupKey)
	}
	rest, digest, found := cutLast(value, '@')
	if !found {
		return LineupSelection{}, malformed("names no prompt digest")
	}
	if !contentaddr.Valid(digest) {
		return LineupSelection{}, malformed("prompt digest")
	}
	rest, promptName, found := cutLast(rest, '/')
	if !found {
		return LineupSelection{}, malformed("names no selection")
	}
	if !validAgentName(promptName) {
		return LineupSelection{}, fmt.Errorf("lineup selection %q prompt name %q: %w", value, promptName, ErrInvalidAgentName)
	}
	rest, effort, found := cutLast(rest, '/')
	if !found {
		return LineupSelection{}, malformed("names no effort")
	}
	enrollment, model, found := cutLast(rest, '/')
	if !found {
		return LineupSelection{}, malformed("names no model")
	}
	selection := LineupSelection{
		Names:      AgentSelectionNames{Enrollment: enrollment, Model: model, Effort: effort},
		PromptName: promptName, PromptDigest: Digest(digest),
	}
	if err := selection.TaskLineSelection().Validate(); err != nil {
		return LineupSelection{}, fmt.Errorf("lineup selection %q: %w: %w", value, err, ErrInvalidLineupKey)
	}
	return selection, nil
}

func cutLast(s string, sep byte) (before, after string, found bool) {
	cut := strings.LastIndexByte(s, sep)
	if cut < 0 {
		return s, "", false
	}
	return s[:cut], s[cut+1:], true
}

func validAgentName(name string) bool {
	if name == "" || len(name) > maxAgentNameBytes {
		return false
	}
	for i := range len(name) {
		char := name[i]
		if ('a' <= char && char <= 'z') || ('0' <= char && char <= '9') {
			continue
		}
		if 0 < i && i < len(name)-1 && (char == '-' || char == '_') {
			continue
		}
		return false
	}
	return true
}

type Lineup struct {
	advisorAlternates []LineupSelection
	lines             map[RoleName]LineupSelection
	shadows           map[RoleName]LineupShadowLine
	escalated         map[RoleName]map[string]LineupSelection
}

func ResolveLineup(keys []PolicyKey) (Lineup, error) {
	lineup := Lineup{
		lines: map[RoleName]LineupSelection{}, shadows: map[RoleName]LineupShadowLine{},
		escalated: map[RoleName]map[string]LineupSelection{},
	}
	for _, key := range keys {
		rest, ok := strings.CutPrefix(key.Key, LineupRoleKeyPrefix)
		if !ok {
			continue
		}
		roleName, tail, isShadow := strings.Cut(rest, ".")
		role := RoleName(roleName)
		if !role.valid() {
			return Lineup{}, fmt.Errorf("lineup key %q role: %w", key.Key, ErrInvalidRoleName)
		}
		selection, err := ParseLineupSelection(key.Value)
		if err != nil {
			return Lineup{}, fmt.Errorf("lineup key %q: %w", key.Key, err)
		}
		if !isShadow {
			if _, dup := lineup.lines[role]; dup {
				return Lineup{}, fmt.Errorf("lineup key %q: %w", key.Key, ErrDuplicate)
			}
			lineup.lines[role] = selection
			continue
		}
		segment, name, _ := strings.Cut(tail, ".")
		if role == RoleAutomationAdvisor && segment == "alternate" {
			if name == "" || name != selection.Names.Enrollment || slices.ContainsFunc(lineup.advisorAlternates, func(l LineupSelection) bool { return l.Names.Enrollment == name }) {
				return Lineup{}, ErrInvalidLineupKey
			}
			lineup.advisorAlternates = append(lineup.advisorAlternates, selection)
			continue
		}
		if segment == lineupEscalatedSegment {
			if name == "" || !ValidLaunchOptionValue(name) {
				return Lineup{}, fmt.Errorf("lineup key %q: %w", key.Key, ErrInvalidLineupKey)
			}
			if role != RoleSpecifier {
				return Lineup{}, fmt.Errorf("lineup key %q: %w", key.Key, ErrLineupEscalatedRole)
			}
			if name != selection.Names.Enrollment {
				return Lineup{}, fmt.Errorf("lineup key %q names enrollment %s: %w",
					key.Key, selection.Names.Enrollment, ErrLineupEscalatedPair)
			}
			if _, dup := lineup.escalated[role][name]; dup {
				return Lineup{}, fmt.Errorf("lineup key %q: %w", key.Key, ErrDuplicate)
			}
			if lineup.escalated[role] == nil {
				lineup.escalated[role] = map[string]LineupSelection{}
			}
			lineup.escalated[role][name] = selection
			continue
		}
		if !validAgentName(name) {
			return Lineup{}, fmt.Errorf("lineup key %q: %w", key.Key, ErrInvalidLineupKey)
		}
		if segment != lineupShadowSegment {
			return Lineup{}, fmt.Errorf("lineup key %q: %w", key.Key, ErrInvalidLineupKey)
		}
		shadowName := name
		if role.LaunchShape() != LaunchShapeWardless {
			return Lineup{}, fmt.Errorf("lineup key %q: %w", key.Key, ErrLineupShadowOnWardRole)
		}
		if prior, taken := lineup.shadows[role]; taken {
			return Lineup{}, fmt.Errorf("lineup key %q beside shadow %q: %w", key.Key, prior.Name, ErrLineupShadowLimit)
		}
		lineup.shadows[role] = LineupShadowLine{Name: shadowName, Selection: selection}
	}
	for _, role := range slices.Sorted(maps.Keys(lineup.escalated)) {
		primary, bound := lineup.lines[role]
		for _, enrollment := range slices.Sorted(maps.Keys(lineup.escalated[role])) {
			selection := lineup.escalated[role][enrollment]
			if !bound || selection.PromptName != primary.PromptName || selection.PromptDigest != primary.PromptDigest {
				return Lineup{}, fmt.Errorf("lineup escalated line %s for %s prompt %s@%s: %w",
					enrollment, role, selection.PromptName, selection.PromptDigest, ErrLineupEscalatedPrompt)
			}
			if selection.Names == primary.Names {
				return Lineup{}, fmt.Errorf("lineup escalated line %s for %s names the role's own line: %w",
					enrollment, role, ErrLineupEscalatedPair)
			}
		}
	}
	for _, other := range lineup.advisorAlternates {
		main, ok := lineup.Line(RoleAutomationAdvisor)
		if !ok || main.Names.Enrollment == other.Names.Enrollment || main.PromptName != other.PromptName || main.PromptDigest != other.PromptDigest || main.Names.Model != other.Names.Model || main.Names.Effort != other.Names.Effort {
			return Lineup{}, ErrInvalidLineupKey
		}
	}
	return lineup, nil
}

func (l Lineup) AdvisorLines() []LineupSelection {
	primary, ok := l.Line(RoleAutomationAdvisor)
	if !ok {
		return nil
	}
	return append([]LineupSelection{primary}, l.advisorAlternates...)
}

func ValidateLineupPolicyKeys(keys []PolicyKey) error {
	_, err := ResolveLineup(keys)
	return err
}

func (l Lineup) Line(role RoleName) (LineupSelection, bool) {
	selection, bound := l.lines[role]
	return selection, bound
}

func (l Lineup) ShadowLine(role RoleName) (LineupShadowLine, bool) {
	shadow, present := l.shadows[role]
	return shadow, present
}

func (l Lineup) EscalatedCounterpart(role RoleName, enrollmentID string) (LineupSelection, bool) {
	selection, present := l.escalated[role][enrollmentID]
	return selection, present
}

func (l Lineup) UnboundRoles(asked []RoleName) []RoleName {
	var unbound []RoleName
	for _, role := range asked {
		if _, bound := l.lines[role]; !bound {
			unbound = append(unbound, role)
		}
	}
	return unbound
}

func CanonicalStageRole(name string) (StageName, error) {
	if canonical := StageName(name); canonical.valid() {
		return canonical, nil
	}
	switch name {
	case "implement":
		return StageNameImplementation, nil
	}
	return "", fmt.Errorf("stage name %q: %w", name, ErrUnknownStageRole)
}

const TreatmentEncodingVersion = 2

type canonicalTreatment struct {
	EncodingVersion int `json:"encoding_version"`
	Route           struct {
		ServiceOperator      string   `json:"service_operator"`
		Protocol             string   `json:"protocol"`
		InferenceAuthorities []string `json:"inference_authorities"`
		FallbackPolicy       string   `json:"fallback_policy"`
	} `json:"route"`
	AdapterDigest   Digest `json:"adapter_digest"`
	LaunchDigest    Digest `json:"launch_digest"`
	RouteModelID    string `json:"route_model_id"`
	RequestedEffort string `json:"requested_effort"`
	EffectiveEffort string `json:"effective_effort"`
}

func ComputeTreatmentDigest(
	route RouteFragment, adapterDigest, launchDigest Digest,
	routeModelID, requestedEffort, effectiveEffort string,
) (Digest, error) {
	if err := route.Validate(); err != nil {
		return "", fmt.Errorf("treatment route: %w", err)
	}
	if !contentaddr.Valid(string(adapterDigest)) {
		return "", fmt.Errorf("treatment adapter_digest %q: %w", adapterDigest, ErrInvalidDigest)
	}
	if !contentaddr.Valid(string(launchDigest)) {
		return "", fmt.Errorf("treatment launch_digest %q: %w", launchDigest, ErrInvalidDigest)
	}
	for _, field := range []struct{ name, value string }{
		{"route_model_id", routeModelID}, {"requested_effort", requestedEffort}, {"effective_effort", effectiveEffort},
	} {
		if field.value == "" {
			return "", fmt.Errorf("treatment %s: %w", field.name, ErrEmptyField)
		}
	}
	treatment := canonicalTreatment{
		EncodingVersion: TreatmentEncodingVersion,
		AdapterDigest:   adapterDigest, LaunchDigest: launchDigest, RouteModelID: routeModelID,
		RequestedEffort: requestedEffort, EffectiveEffort: effectiveEffort,
	}
	treatment.Route.ServiceOperator = route.ServiceOperator
	treatment.Route.Protocol = route.Protocol
	treatment.Route.InferenceAuthorities = route.InferenceAuthorities
	treatment.Route.FallbackPolicy = route.FallbackPolicy
	body, err := json.Marshal(treatment)
	if err != nil {
		return "", fmt.Errorf("treatment canonical encoding: %w", err)
	}
	return Digest(contentaddr.Sum(body)), nil
}
