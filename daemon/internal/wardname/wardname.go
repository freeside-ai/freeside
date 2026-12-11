package wardname

import (
	"regexp"
	"strconv"
	"strings"
)

const (
	HandoffPrefix             = "freeside-handoff-"
	ReviewPrefix              = "freeside-review-"
	ConformancePrefix         = "freeside-ward-conf-"
	PreflightCredentialPrefix = "freeside-preflight-credential-" //nolint:gosec // G101 false positive: a container name prefix, not a credential.
	LineupProbePrefix         = "freeside-lineup-probe-"
	AntigravityGuestPrefix    = "freeside-agy-"
)

const (
	Seeder         = "seeder"
	Observer       = "observer"
	InsSeed        = "ins-seed"
	InsCheck       = "ins-check"
	PromptSeed     = "prompt-seed"
	PromptCheck    = "prompt-check"
	InputsSeed     = "inputs-seed"
	InputsCheck    = "inputs-check"
	CfgSeed        = "cfg-seed"
	CfgCheck       = "cfg-check"
	ProjectsCheck  = "projects-check"
	SessCheck      = "sess-check"
	WriterCheck    = "writer-check"
	CredPre        = "cred-pre"
	CredPost       = "cred-post"
	Agent          = "agent"
	Exporter       = "exporter"
	BuildCacheSeed = "gocache-seed"
	LiveReadSeed   = "live-read-seed"

	Workspace  = "ws"
	Ins        = "ins"
	Prompt     = "prompt"
	Inputs     = "inputs"
	Cfg        = "cfg"
	Projects   = "projects"
	SessionEnv = "session-env"
	BuildCache = "gocache"
	LiveRead   = "live-read"

	Egress = "egress"
)

const (
	WorkspaceObs = "ws-obs"
	AgentsInit   = "agents-init"
	AgentsObs    = "agents-obs"
	SnapInit     = "snap-init"
	SnapObs      = "snap-obs"
	InputsInit   = "inputs-init"
	InputsObs    = "inputs-obs"
	Codex        = "codex"
	Claude       = "claude"
	Agy          = "agy"

	Agents = "agents"
	Snap   = "snap"
)

const (
	PreJob     = "prejob"
	Liveness   = "liveness"
	Seed       = "seed"
	Audit      = "audit"
	ExclWriter = "excl-writer"
	ExclSecond = "excl-second"
	NetLive    = "net-live"
	Net        = "net"
	InxLive    = "inx-live"
	Inx        = "inx"
	Cred       = "cred"
	LivenessWS = "liveness-ws"
	ExclWS     = "excl-ws"
	NetLiveWS  = "net-live-ws"
	InxWS      = "inx-ws"
)

const (
	AgySignIn   = "sign-in"
	AgyCheck    = "check"
	AgyTier     = "tier"
	AgyTrust    = "trust"
	AgySettings = "settings"
	AgyUsage    = "usage"
	AgyModels   = "models"
)

func Name(prefix, id, role string) string { return prefix + id + "-" + role }

func BareName(prefix, id string) string { return prefix + id }

func LineupProbeNetworkSlice(name string) (slice string, ok bool) {
	rest, ok := strings.CutPrefix(name, LineupProbePrefix)
	if !ok {
		return "", false
	}
	slice, ok = strings.CutSuffix(rest, "-"+Egress)
	if !ok || !ownerSliceFormat.MatchString(slice) {
		return "", false
	}
	return slice, true
}

type IDShape struct {
	Lead      string
	HexDigits int
}

func (s IDShape) pattern() string {
	return regexp.QuoteMeta(s.Lead) + "[0-9a-f]{" + strconv.Itoa(s.HexDigits) + "}"
}

var (
	productionRunID  = IDShape{Lead: "c", HexDigits: 31}
	conformanceRunID = IDShape{Lead: "conf-", HexDigits: 16}
	reviewRunID      = IDShape{Lead: "review-", HexDigits: 24}
	preJobRunID      = IDShape{HexDigits: 16}
	ownerSlice       = IDShape{HexDigits: 12}

	ownerSliceFormat = regexp.MustCompile("^" + ownerSlice.pattern() + "$")
)

type Shape struct {
	Prefix        string
	RunID         IDShape
	Containers    []string
	Volumes       []string
	Networks      []string
	BareContainer bool
}

func RigShapes() []Shape {
	return []Shape{
		{
			Prefix: HandoffPrefix, RunID: productionRunID,
			Containers: []string{
				Seeder, Observer, InsSeed, InsCheck, PromptSeed, PromptCheck,
				InputsSeed, InputsCheck, CfgSeed, CfgCheck, ProjectsCheck,
				SessCheck, WriterCheck, CredPre, CredPost, Agent, Exporter,
				BuildCacheSeed, LiveReadSeed,
			},
			Volumes:  []string{Workspace, Ins, Prompt, Inputs, Cfg, Projects, SessionEnv, BuildCache, LiveRead},
			Networks: []string{Egress},
		},
		{
			Prefix: HandoffPrefix, RunID: conformanceRunID,
			Containers: []string{Seeder, Observer, InsSeed, InsCheck, WriterCheck, Agent, Exporter, LiveReadSeed},
			Volumes:    []string{Workspace, Ins, LiveRead},
			Networks:   []string{Egress},
		},
		{
			Prefix: HandoffPrefix, RunID: reviewRunID,
			Containers: []string{Seeder, Observer},
			Volumes:    []string{Workspace},
		},
		{
			Prefix: ReviewPrefix, RunID: reviewRunID,
			Containers: []string{
				WorkspaceObs, AgentsInit, AgentsObs,
				SnapInit, SnapObs, InputsInit, InputsObs, Codex, Claude, Agy,
			},
			Volumes:  []string{Agents, Snap, Inputs},
			Networks: []string{Egress},
		},
		{
			Prefix: ConformancePrefix, RunID: preJobRunID,
			Containers: []string{PreJob},
		},
		{
			Prefix: ConformancePrefix, RunID: conformanceRunID,
			Containers: []string{
				Liveness, Seed, Audit, ExclWriter, ExclSecond, NetLive, Net, InxLive, Inx,
			},
			Volumes: []string{Cred, LivenessWS, ExclWS, NetLiveWS, InxWS},
		},
		{Prefix: PreflightCredentialPrefix, RunID: ownerSlice, BareContainer: true},
		{Prefix: LineupProbePrefix, RunID: ownerSlice, BareContainer: true, Networks: []string{Egress}},
		{
			Prefix: AntigravityGuestPrefix, RunID: ownerSlice,
			Containers: []string{AgySignIn, AgyCheck, AgyTier, AgyTrust, AgySettings, AgyUsage, AgyModels},
			Networks:   []string{Egress},
		},
	}
}

func RigContainerPattern() string {
	return rigPattern(func(s Shape) ([]string, bool) { return s.Containers, s.BareContainer })
}

func RigVolumePattern() string {
	return rigPattern(func(s Shape) ([]string, bool) { return s.Volumes, false })
}

func RigNetworkPattern() string {
	return rigPattern(func(s Shape) ([]string, bool) { return s.Networks, false })
}

func rigPattern(class func(Shape) (roles []string, bare bool)) string {
	var alternatives []string
	for _, shape := range RigShapes() {
		roles, bare := class(shape)
		stem := regexp.QuoteMeta(shape.Prefix) + shape.RunID.pattern()
		if len(roles) > 0 {
			quoted := make([]string, len(roles))
			for i, role := range roles {
				quoted[i] = regexp.QuoteMeta(role)
			}
			alternatives = append(alternatives, stem+"-("+strings.Join(quoted, "|")+")")
		}
		if bare {
			alternatives = append(alternatives, stem)
		}
	}
	return "^(" + strings.Join(alternatives, "|") + ")$"
}
