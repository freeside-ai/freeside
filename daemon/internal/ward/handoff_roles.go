package ward

import (
	"cmp"
	"slices"

	"github.com/freeside-ai/freeside/daemon/internal/wardname"
)

type handoffRoleKind string

const (
	handoffContainer handoffRoleKind = "container"
	handoffVolume    handoffRoleKind = "volume"
	handoffNetwork   handoffRoleKind = "network"
)

var AllHandoffRoleKinds = []handoffRoleKind{handoffContainer, handoffVolume, handoffNetwork}

func (k handoffRoleKind) valid() bool {
	switch k {
	case handoffContainer, handoffVolume, handoffNetwork:
		return true
	default:
		return false
	}
}

type handoffFeature string

const (
	featureAlways         handoffFeature = "always"
	featureAuthStoreLease handoffFeature = "auth_store_lease"
	featureClaudeClean    handoffFeature = "claude_clean_launch_state"
	featurePromptFile     handoffFeature = "prompt_file"
	featureOperatorInputs handoffFeature = "operator_inputs"
	featureBuildCache     handoffFeature = "build_cache"
)

var AllHandoffFeatures = []handoffFeature{
	featureAlways, featureAuthStoreLease, featureClaudeClean, featurePromptFile, featureOperatorInputs,
	featureBuildCache,
}

func (f handoffFeature) valid() bool {
	switch f {
	case featureAlways, featureAuthStoreLease, featureClaudeClean, featurePromptFile, featureOperatorInputs,
		featureBuildCache:
		return true
	default:
		return false
	}
}

func (f handoffFeature) enabledBy(hs HandoffSpec) bool {
	switch f {
	case featureAlways:
		return true
	case featureAuthStoreLease:
		return hs.AuthStoreLease != nil
	case featureClaudeClean:
		return hs.Agent.LaunchState == LaunchStateClaudeClean
	case featurePromptFile:
		return hs.Agent.PromptFile != nil
	case featureOperatorInputs:
		return len(hs.Agent.Inputs) > 0
	case featureBuildCache:
		return hs.BuildCache != nil
	}
	return false
}

type handoffRole struct {
	role         string
	kind         handoffRoleKind
	feature      handoffFeature
	recoveryReap int
	name         func(*handoffNames) *string
	claim        func(*runState) *objectClaim
}

var handoffRoles = []handoffRole{
	{
		role: wardname.PromptSeed, kind: handoffContainer, feature: featurePromptFile, recoveryReap: 12,
		name:  func(n *handoffNames) *string { return &n.PromptSeeder },
		claim: func(s *runState) *objectClaim { return &s.promptSeeder },
	},
	{
		role: wardname.PromptCheck, kind: handoffContainer, feature: featurePromptFile, recoveryReap: 13,
		name:  func(n *handoffNames) *string { return &n.PromptObserver },
		claim: func(s *runState) *objectClaim { return &s.promptObserver },
	},
	{
		role: wardname.InputsSeed, kind: handoffContainer, feature: featureOperatorInputs, recoveryReap: 14,
		name:  func(n *handoffNames) *string { return &n.InputsSeeder },
		claim: func(s *runState) *objectClaim { return &s.inputsSeeder },
	},
	{
		role: wardname.InputsCheck, kind: handoffContainer, feature: featureOperatorInputs, recoveryReap: 15,
		name:  func(n *handoffNames) *string { return &n.InputsObserver },
		claim: func(s *runState) *objectClaim { return &s.inputsObserver },
	},
	{
		role: wardname.Seeder, kind: handoffContainer, feature: featureAlways, recoveryReap: 4,
		name:  func(n *handoffNames) *string { return &n.Seeder },
		claim: func(s *runState) *objectClaim { return &s.seeder },
	},
	{
		role: wardname.Observer, kind: handoffContainer, feature: featureAlways, recoveryReap: 5,
		name:  func(n *handoffNames) *string { return &n.Observer },
		claim: func(s *runState) *objectClaim { return &s.observer },
	},
	{
		role: wardname.InsSeed, kind: handoffContainer, feature: featureAlways, recoveryReap: 6,
		name:  func(n *handoffNames) *string { return &n.InstructionSeeder },
		claim: func(s *runState) *objectClaim { return &s.instructionSeeder },
	},
	{
		role: wardname.InsCheck, kind: handoffContainer, feature: featureAlways, recoveryReap: 7,
		name:  func(n *handoffNames) *string { return &n.InstructionObserver },
		claim: func(s *runState) *objectClaim { return &s.instructionObserver },
	},
	{
		role: wardname.CfgSeed, kind: handoffContainer, feature: featureClaudeClean, recoveryReap: 8,
		name:  func(n *handoffNames) *string { return &n.ConfigRootSeeder },
		claim: func(s *runState) *objectClaim { return &s.configRootSeeder },
	},
	{
		role: wardname.CfgCheck, kind: handoffContainer, feature: featureClaudeClean, recoveryReap: 9,
		name:  func(n *handoffNames) *string { return &n.ConfigRootObserver },
		claim: func(s *runState) *objectClaim { return &s.configRootObserver },
	},
	{
		role: wardname.ProjectsCheck, kind: handoffContainer, feature: featureClaudeClean, recoveryReap: 10,
		name:  func(n *handoffNames) *string { return &n.ContinuityObserver },
		claim: func(s *runState) *objectClaim { return &s.continuityObserver },
	},
	{
		role: wardname.SessCheck, kind: handoffContainer, feature: featureClaudeClean, recoveryReap: 11,
		name:  func(n *handoffNames) *string { return &n.ScratchObserver },
		claim: func(s *runState) *objectClaim { return &s.scratchObserver },
	},
	{
		role: wardname.WriterCheck, kind: handoffContainer, feature: featureAlways, recoveryReap: 3,
		name:  func(n *handoffNames) *string { return &n.WriterObserver },
		claim: func(s *runState) *objectClaim { return &s.writerObserver },
	},
	{
		role: wardname.CredPre, kind: handoffContainer, feature: featureAuthStoreLease, recoveryReap: 16,
		name:  func(n *handoffNames) *string { return &n.CredObsPre },
		claim: func(s *runState) *objectClaim { return &s.credObsPre },
	},
	{
		role: wardname.CredPost, kind: handoffContainer, feature: featureAuthStoreLease, recoveryReap: 2,
		name:  func(n *handoffNames) *string { return &n.CredObsPost },
		claim: func(s *runState) *objectClaim { return &s.credObsPost },
	},
	{
		role: wardname.Agent, kind: handoffContainer, feature: featureAlways,
		name:  func(n *handoffNames) *string { return &n.Agent },
		claim: func(s *runState) *objectClaim { return &s.agent },
	},
	{
		role: wardname.Exporter, kind: handoffContainer, feature: featureAlways, recoveryReap: 1,
		name:  func(n *handoffNames) *string { return &n.Exporter },
		claim: func(s *runState) *objectClaim { return &s.exporter },
	},
	{
		role: wardname.BuildCacheSeed, kind: handoffContainer, feature: featureBuildCache, recoveryReap: 17,
		name:  func(n *handoffNames) *string { return &n.BuildCacheSeeder },
		claim: func(s *runState) *objectClaim { return &s.buildCacheSeeder },
	},
	{
		role: wardname.LiveReadSeed, kind: handoffContainer, feature: featureAlways, recoveryReap: 18,
		name:  func(n *handoffNames) *string { return &n.LiveReadSeeder },
		claim: func(s *runState) *objectClaim { return &s.liveReadSeeder },
	},
	{
		role: wardname.Prompt, kind: handoffVolume, feature: featurePromptFile,
		name:  func(n *handoffNames) *string { return &n.Prompt },
		claim: func(s *runState) *objectClaim { return &s.prompt },
	},
	{
		role: wardname.Inputs, kind: handoffVolume, feature: featureOperatorInputs,
		name:  func(n *handoffNames) *string { return &n.Inputs },
		claim: func(s *runState) *objectClaim { return &s.inputs },
	},
	{
		role: wardname.Workspace, kind: handoffVolume, feature: featureAlways,
		name:  func(n *handoffNames) *string { return &n.Workspace },
		claim: func(s *runState) *objectClaim { return &s.workspace },
	},
	{
		role: wardname.Ins, kind: handoffVolume, feature: featureAlways,
		name:  func(n *handoffNames) *string { return &n.Instructions },
		claim: func(s *runState) *objectClaim { return &s.instructions },
	},
	{
		role: wardname.Cfg, kind: handoffVolume, feature: featureClaudeClean,
		name:  func(n *handoffNames) *string { return &n.ConfigRoot },
		claim: func(s *runState) *objectClaim { return &s.configRoot },
	},
	{
		role: wardname.Projects, kind: handoffVolume, feature: featureClaudeClean,
		name:  func(n *handoffNames) *string { return &n.Continuity },
		claim: func(s *runState) *objectClaim { return &s.continuity },
	},
	{
		role: wardname.SessionEnv, kind: handoffVolume, feature: featureClaudeClean,
		name:  func(n *handoffNames) *string { return &n.SessionScratch },
		claim: func(s *runState) *objectClaim { return &s.sessionScratch },
	},
	{
		role: wardname.BuildCache, kind: handoffVolume, feature: featureBuildCache,
		name:  func(n *handoffNames) *string { return &n.BuildCache },
		claim: func(s *runState) *objectClaim { return &s.buildCache },
	},
	{
		role: wardname.LiveRead, kind: handoffVolume, feature: featureAlways,
		name:  func(n *handoffNames) *string { return &n.LiveRead },
		claim: func(s *runState) *objectClaim { return &s.liveRead },
	},
	{
		role: wardname.Egress, kind: handoffNetwork, feature: featureAlways,
		name:  func(n *handoffNames) *string { return &n.Network },
		claim: func(s *runState) *objectClaim { return &s.network },
	},
}

func handoffRolesOfKind(kind handoffRoleKind) []handoffRole {
	return slices.DeleteFunc(slices.Clone(handoffRoles), func(r handoffRole) bool { return r.kind != kind })
}

func handoffRecoveryReapOrder() []handoffRole {
	rows := slices.DeleteFunc(slices.Clone(handoffRoles), func(r handoffRole) bool { return r.recoveryReap == 0 })
	slices.SortFunc(rows, func(a, b handoffRole) int { return cmp.Compare(a.recoveryReap, b.recoveryReap) })
	return rows
}

func appendRuntimeNames(resources RuntimeResourceNames, names handoffNames, rows []handoffRole) RuntimeResourceNames {
	for _, r := range rows {
		name := *r.name(&names)
		switch r.kind {
		case handoffContainer:
			resources.Containers = append(resources.Containers, name)
		case handoffVolume:
			resources.Volumes = append(resources.Volumes, name)
		case handoffNetwork:
			resources.Networks = append(resources.Networks, name)
		}
	}
	return resources
}
