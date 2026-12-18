package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"syscall"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/agentbaseline"
	"github.com/freeside-ai/freeside/daemon/internal/atomicfile"
	"github.com/freeside-ai/freeside/daemon/internal/claudeinference"
	"github.com/freeside-ai/freeside/daemon/internal/credential"
	"github.com/freeside-ai/freeside/daemon/internal/daemoncompose"
	"github.com/freeside-ai/freeside/daemon/internal/daemonlock"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/inference"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/specify"
	"github.com/freeside-ai/freeside/daemon/internal/ward"
)

const (
	lineupProbeRecordName    = "lineup-probe.json"
	lineupProbeRecordVersion = "freeside-lineup-probe-v1"
)

func runProbeLineupMain(args []string) {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if err := runProbeLineupCommand(ctx, args, os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, "freesided probe-lineup:", err)
		os.Exit(1)
	}
}

type lineupSurface string

const (
	lineupSurfaceAgentImage     lineupSurface = "agent_image"
	lineupSurfaceReviewImage    lineupSurface = "review_image"
	lineupSurfaceJudgmentBinary lineupSurface = "judgment_binary"
)

var allLineupSurfaces = []lineupSurface{
	lineupSurfaceAgentImage, lineupSurfaceReviewImage, lineupSurfaceJudgmentBinary,
}

func (s lineupSurface) valid() bool {
	switch s {
	case lineupSurfaceAgentImage, lineupSurfaceReviewImage, lineupSurfaceJudgmentBinary:
		return true
	default:
		return false
	}
}

type lineupVerdict string

const (
	lineupVerdictPass    lineupVerdict = "pass"
	lineupVerdictRefused lineupVerdict = "refused"
	lineupVerdictError   lineupVerdict = "error"
)

var allLineupVerdicts = []lineupVerdict{lineupVerdictPass, lineupVerdictRefused, lineupVerdictError}

func (v lineupVerdict) valid() bool {
	switch v {
	case lineupVerdictPass, lineupVerdictRefused, lineupVerdictError:
		return true
	default:
		return false
	}
}

type lineupCall struct {
	Roles           []domain.RoleName
	Surface         lineupSurface
	Harness         domain.HarnessClientKind
	Image           string
	Model           string
	RequestedEffort domain.EffortLevel
	NativeEffort    string
	PinnedBuild     string
}

type lineupProbeRecord struct {
	Version        string                  `json:"version"`
	SettingsDigest domain.Digest           `json:"settings_digest"`
	DaemonBuild    string                  `json:"daemon_build"`
	ProbedAt       time.Time               `json:"probed_at"`
	Passed         bool                    `json:"passed"`
	Calls          []lineupProbeCallRecord `json:"calls"`
}

type lineupProbeCallRecord struct {
	Roles           []domain.RoleName        `json:"roles"`
	Surface         lineupSurface            `json:"surface"`
	Harness         domain.HarnessClientKind `json:"harness"`
	Image           *string                  `json:"image"`
	Model           string                   `json:"model"`
	RequestedEffort domain.EffortLevel       `json:"requested_effort"`
	NativeEffort    string                   `json:"native_effort"`
	PinnedBuild     string                   `json:"pinned_build"`
	ObservedBuild   *string                  `json:"observed_build"`
	Verdict         lineupVerdict            `json:"verdict"`
	Refusal         *string                  `json:"refusal"`
	Usage           ward.LineupProbeUsage    `json:"usage"`
}

type lineupProber interface {
	probe(ctx context.Context, call lineupCall) (ward.LineupProbeOutput, error)
}

type probeLineupConfig struct {
	Root                 string
	RigTokenFile         string
	ContainerBin         string
	ReviewCredentialOnly bool
}

func parseProbeLineupConfig(args []string, stderr io.Writer) (probeLineupConfig, error) {
	fs := flag.NewFlagSet("probe-lineup", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var cfg probeLineupConfig
	fs.StringVar(&cfg.Root, "root", "", "standing root whose daemon/settings.json names the lineup (absolute)")
	fs.StringVar(&cfg.RigTokenFile, "rig-token-file", "", "held rig's acquisition file; binds the probe's runtime objects into the rig")
	fs.StringVar(&cfg.ContainerBin, "container-bin", "container", "Apple container CLI")
	fs.BoolVar(&cfg.ReviewCredentialOnly, "review-credential-only", false,
		"only check that a Codex reviewer's access token has an hour left; starts no container and writes no record")
	if err := fs.Parse(args); err != nil {
		return probeLineupConfig{}, err
	}
	if fs.NArg() != 0 {
		return probeLineupConfig{}, fmt.Errorf("unexpected arguments: %v", fs.Args())
	}
	if !filepath.IsAbs(cfg.Root) {
		return probeLineupConfig{}, errors.New("-root must be an absolute path")
	}
	if cfg.ReviewCredentialOnly && cfg.RigTokenFile != "" {
		return probeLineupConfig{}, errors.New("-review-credential-only binds no runtime objects; drop -rig-token-file")
	}
	return cfg, nil
}

func runProbeLineupCommand(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	cfg, err := parseProbeLineupConfig(args, stderr)
	if err != nil {
		return err
	}
	stateRoot, err := filepath.EvalSymlinks(filepath.Join(cfg.Root, "daemon"))
	if err != nil {
		return fmt.Errorf("resolve state root: %w", err)
	}
	paths := newDeputyPaths(stateRoot)
	settings, err := loadDeputySettings(paths.Settings)
	if err != nil {
		return err
	}
	if cfg.ReviewCredentialOnly {
		return checkReviewCredential(&settings, time.Now().UTC(), stdout)
	}
	calls, err := lineupCalls(&settings)
	if err != nil {
		return err
	}
	lock, err := daemonlock.Acquire(paths.DB)
	if err != nil {
		return fmt.Errorf("a daemon holds this root, or its lock is unreadable: %w", err)
	}
	defer func() { _ = lock.Close() }()
	prober, err := newProductionLineupProber(&settings, stateRoot, cfg.RigTokenFile, cfg.ContainerBin)
	if err != nil {
		return err
	}
	_, _ = fmt.Fprintf(stderr, "freesided probe-lineup: build %s, %d calls\n", buildVersion(), len(calls))
	record := probeLineup(ctx, calls, prober, settings.Digest, buildVersion(), time.Now().UTC())
	return reportLineupProbe(stateRoot, record, stdout, stderr)
}

type reviewCredentialVerdict struct {
	Checked       bool                     `json:"checked"`
	Harness       domain.HarnessClientKind `json:"harness"`
	AuthMode      runnerio.CodexAuthMode   `json:"auth_mode"`
	ExpiresAt     *time.Time               `json:"expires_at"`
	LifetimeFloor string                   `json:"lifetime_floor"`
}

func checkReviewCredential(settings *loadedDeputySettings, now time.Time, stdout io.Writer) error {
	floor := credential.CodexAuthProductionLifetimeFloor
	verdict := reviewCredentialVerdict{
		Harness: settings.reviewHarness(), AuthMode: settings.Review.AuthMode, LifetimeFloor: floor.String(),
	}
	if verdict.Harness == domain.HarnessClientCodexCLI {
		_, expiresAt, err := credential.InspectCodexAuthReadiness(
			settings.Review.InputRoot, settings.Review.AuthSnapshot, settings.Review.AuthMode,
			domain.AuthIdentityID(settings.AgentTree.ReviewAuthIdentity), now,
			floor, credential.CodexAuthProductionRefreshThreshold, false,
		)
		switch {
		case err == nil:
		case expiresAt != nil && expiresAt.Sub(now) < floor:
			return fmt.Errorf("reviewer access token in %s expires at %s, under the lifetime floor of %s: %w; "+
				"it must outlast the rehearsal's image build; run freesided renew-codex first "+
				"(docs/production-walkthrough.md, Recover Expired Reviewer Credentials)",
				settings.Review.AuthSnapshot, expiresAt.UTC().Format(time.RFC3339), floor, err)
		default:
			return fmt.Errorf("reviewer credential %s is not usable: %w; renew it with freesided renew-codex, "+
				"or enroll it with freesided enroll-codex if it doesn't exist "+
				"(docs/production-walkthrough.md, Recover Expired Reviewer Credentials)",
				settings.Review.AuthSnapshot, err)
		}
		verdict.Checked, verdict.ExpiresAt = true, expiresAt
	}
	body, err := json.Marshal(verdict)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(stdout, "%s\n", body)
	return err
}

func reportLineupProbe(stateRoot string, record lineupProbeRecord, stdout, stderr io.Writer) error {
	body, err := writeLineupProbe(stateRoot, record)
	if err != nil {
		return err
	}
	if _, err := stdout.Write(body); err != nil {
		return err
	}
	if record.Passed {
		return nil
	}
	failed := failedLineupCalls(record)
	for _, line := range failed {
		_, _ = fmt.Fprintln(stderr, line)
	}
	return fmt.Errorf("%d of %d lineup calls failed; see %s", len(failed), len(record.Calls), lineupProbeRecordName)
}

func writeLineupProbe(stateRoot string, record lineupProbeRecord) ([]byte, error) {
	body, err := json.MarshalIndent(record, "", "  ")
	if err != nil {
		return nil, err
	}
	body = append(body, '\n')
	if err := atomicfile.WriteFile(filepath.Join(stateRoot, lineupProbeRecordName), body, 0o600); err != nil {
		return nil, fmt.Errorf("write %s: %w", lineupProbeRecordName, err)
	}
	return body, nil
}

func failedLineupCalls(record lineupProbeRecord) []string {
	var failed []string
	for _, call := range record.Calls {
		if call.Verdict == lineupVerdictPass {
			continue
		}
		build := "unknown"
		if call.ObservedBuild != nil {
			build = *call.ObservedBuild
		}
		failed = append(failed, fmt.Sprintf("%s %v: model %q at effort %q (sent %q) on %s: %s",
			call.Verdict, call.Roles, call.Model, call.RequestedEffort, call.NativeEffort, build, *call.Refusal))
	}
	return failed
}

func lineupCalls(settings *loadedDeputySettings) ([]lineupCall, error) {
	var calls []lineupCall
	addAs := func(field string, role domain.RoleName, call lineupCall) error {
		translation, err := domain.TranslateEffort(call.Harness, call.RequestedEffort)
		if err != nil {
			return fmt.Errorf("%s effort: %w", field, err)
		}
		call.NativeEffort = translation.Native
		for i := range calls {
			existing := calls[i]
			if existing.Surface == call.Surface && existing.Harness == call.Harness && existing.Image == call.Image &&
				existing.Model == call.Model &&
				existing.RequestedEffort == call.RequestedEffort && existing.NativeEffort == call.NativeEffort {
				calls[i].Roles = append(calls[i].Roles, role)
				return nil
			}
		}
		call.Roles = []domain.RoleName{role}
		calls = append(calls, call)
		return nil
	}
	add := func(role domain.RoleName, call lineupCall) error { return addAs(string(role), role, call) }
	writerCall := func(selection deputyWriterSelection) lineupCall {
		return lineupCall{
			Surface: lineupSurfaceAgentImage, Harness: domain.HarnessClientClaudeCode, Image: settings.Images.Agent,
			Model:           domain.ClaudeCodeLaunchModel(selection.Model),
			RequestedEffort: selection.Effort, PinnedBuild: agentbaseline.ClaudeCodeHarnessBuild,
		}
	}
	for _, writer := range settings.writerSelections() {
		if err := add(writer.role, writerCall(writer.selection)); err != nil {
			return nil, err
		}
	}
	if escalated := settings.Writers.SpecifierEscalated; escalated != nil {
		if err := addAs("specifier_escalated", domain.RoleSpecifier, writerCall(*escalated)); err != nil {
			return nil, err
		}
	}
	reviewer := lineupCall{
		Surface: lineupSurfaceReviewImage, Harness: settings.reviewHarness(), Image: settings.Images.Review,
		Model: settings.Review.Model, RequestedEffort: settings.Review.Effort,
	}
	switch reviewer.Harness {
	case domain.HarnessClientCodexCLI:
		reviewer.PinnedBuild = agentbaseline.CodexHarnessBuild
	case domain.HarnessClientClaudeCode:
		reviewer.PinnedBuild = agentbaseline.ClaudeCodeHarnessBuild
	case domain.HarnessClientAntigravityCLI:
	}
	if err := add(domain.RoleReviewer, reviewer); err != nil {
		return nil, err
	}
	if settings.Judgment.ClaudeBin == "" {
		return calls, nil
	}
	for _, role := range judgmentProbeRoles() {
		if err := add(role, lineupCall{
			Surface: lineupSurfaceJudgmentBinary, Harness: domain.HarnessClientClaudeCode,
			Model: settings.Judgment.Model, RequestedEffort: settings.Judgment.Effort,
			PinnedBuild: agentbaseline.ClaudeCallHarnessBuild,
		}); err != nil {
			return nil, err
		}
	}
	return calls, nil
}

func judgmentProbeRoles() []domain.RoleName {
	var roles []domain.RoleName
	for _, site := range daemoncompose.JudgmentSites(inference.Budget{}) {
		role, ok := domain.RoleForSite(site.ID)
		if site.Instruction == "" || !ok || slices.Contains(roles, role) {
			continue
		}
		roles = append(roles, role)
	}
	return roles
}

func probeLineup(
	ctx context.Context, calls []lineupCall, prober lineupProber,
	settingsDigest domain.Digest, build string, now time.Time,
) lineupProbeRecord {
	record := lineupProbeRecord{
		Version: lineupProbeRecordVersion, SettingsDigest: settingsDigest, DaemonBuild: build,
		ProbedAt: now, Passed: true, Calls: make([]lineupProbeCallRecord, 0, len(calls)),
	}
	for _, call := range calls {
		entry := lineupProbeCallRecord{
			Roles: slices.Clone(call.Roles), Surface: call.Surface, Harness: call.Harness,
			Model: call.Model, RequestedEffort: call.RequestedEffort, NativeEffort: call.NativeEffort,
			PinnedBuild: call.PinnedBuild,
		}
		if call.Image != "" {
			entry.Image = &call.Image
		}
		out, err := ward.LineupProbeOutput{}, ctx.Err()
		if err == nil {
			out, err = prober.probe(ctx, call)
		}
		if err != nil {
			message := err.Error()
			entry.Verdict, entry.Refusal = lineupVerdictError, &message
		} else {
			verdict := ward.JudgeLineupProbe(call.Harness, call.Model, out)
			if verdict.CLIBuild != "" {
				entry.ObservedBuild = &verdict.CLIBuild
			}
			entry.Usage = verdict.Usage
			entry.Verdict = lineupVerdictPass
			if !verdict.Passed {
				entry.Verdict, entry.Refusal = lineupVerdictRefused, &verdict.Refusal
			} else if err := decodeLineupAnswer(call, out); err != nil {
				refusal := ward.TruncateLineupProbeRefusal("structured output: " + err.Error())
				entry.Verdict, entry.Refusal = lineupVerdictRefused, &refusal
			}
		}
		record.Passed = record.Passed && entry.Verdict == lineupVerdictPass
		record.Calls = append(record.Calls, entry)
	}
	return record
}

func decodeLineupAnswer(call lineupCall, out ward.LineupProbeOutput) error {
	switch call.Surface {
	case lineupSurfaceAgentImage:
		payload, err := specify.TranscriptPayload(bytes.NewReader(out.Stdout))
		if err != nil {
			return err
		}
		return ward.DecodeLineupProbeAnswer(payload)
	case lineupSurfaceReviewImage:
		return ward.DecodeLineupProbeReview(call.Harness, out)
	case lineupSurfaceJudgmentBinary:
		return claudeinference.DecodeProbe(out.Stdout, call.Model)
	}
	return fmt.Errorf("no structured decode for surface %q", call.Surface)
}

type productionLineupProber struct {
	settings  *loadedDeputySettings
	stateRoot string
	runtime   ward.Runtime
	authorize ward.RuntimeResourceAuthorizer
	now       func() time.Time
	token     *runnerio.SetupToken
}

func newProductionLineupProber(
	settings *loadedDeputySettings, stateRoot, rigTokenFile, containerBin string,
) (*productionLineupProber, error) {
	resolved, err := exec.LookPath(containerBin)
	if err != nil {
		return nil, fmt.Errorf("find container CLI: %w", err)
	}
	return &productionLineupProber{
		settings:  settings,
		stateRoot: stateRoot,
		runtime:   ward.NewCLIRuntime(resolved),
		authorize: daemoncompose.ProductionRigRuntimeAuthorizer(stateRoot, rigTokenFile),
		now:       time.Now,
	}, nil
}

func (p *productionLineupProber) setupToken(ctx context.Context) (runnerio.SetupToken, error) {
	if p.token != nil {
		return *p.token, nil
	}
	name := p.settings.AgentTree.AuthVolume
	token, hostErr := readHostSetupToken(p.stateRoot, name)
	if hostErr == nil {
		p.token = &token
		return token, nil
	}
	read, err := ward.ReadSetupToken(ctx, p.runtime, p.settings.Images.Exporter, name, p.authorize)
	if err != nil {
		return runnerio.SetupToken{}, fmt.Errorf("read setup token from %s: %w", name, errors.Join(hostErr, err))
	}
	p.token = &read.Token
	return read.Token, nil
}

func (p *productionLineupProber) probe(ctx context.Context, call lineupCall) (ward.LineupProbeOutput, error) {
	switch call.Surface {
	case lineupSurfaceAgentImage:
		token, err := p.setupToken(ctx)
		if err != nil {
			return ward.LineupProbeOutput{}, err
		}
		return ward.ProbeLineupImage(ctx, p.runtime, ward.LineupProbe{
			Harness: call.Harness, Image: call.Image, Model: call.Model, NativeEffort: call.NativeEffort,
			Shape: ward.LineupProbeWriterAnswer, Credential: ward.SetupTokenProbeCredential(token),
		}, p.authorize)
	case lineupSurfaceReviewImage:
		review := p.settings.Review
		credential, err := ward.ReviewSnapshotProbeCredential(
			call.Harness, review.AuthMode, review.InputRoot, review.AuthSnapshot, p.now())
		if err != nil {
			return ward.LineupProbeOutput{}, err
		}
		return ward.ProbeLineupImage(ctx, p.runtime, ward.LineupProbe{
			Harness: call.Harness, Image: call.Image, Model: call.Model, NativeEffort: call.NativeEffort,
			Shape: ward.LineupProbeReviewFindings, Credential: credential,
		}, p.authorize)
	case lineupSurfaceJudgmentBinary:
		token, err := p.setupToken(ctx)
		if err != nil {
			return ward.LineupProbeOutput{}, err
		}
		driver, err := claudeinference.New(claudeinference.Config{
			Binary: p.settings.Judgment.ClaudeBin, SHA256: p.settings.Judgment.ClaudeSHA256,
		})
		if err != nil {
			return ward.LineupProbeOutput{}, err
		}
		out, err := driver.Probe(ctx, call.Model, call.NativeEffort, inference.Secret(token.Reveal()))
		if err != nil {
			return ward.LineupProbeOutput{}, err
		}
		return ward.LineupProbeOutput{
			Version: out.Version, Stdout: out.Stdout, Stderr: out.Stderr, ExitStatus: out.ExitStatus,
		}, nil
	}
	return ward.LineupProbeOutput{}, fmt.Errorf("no prober for surface %q", call.Surface)
}
