package ward

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/procbound"
)

const cliHeldProbeHoldWindow = 10 * time.Minute

func CLIHeldHomeProbeCredential(
	ctx context.Context, gate CLIHeldHomeGate, home ReviewHome, identity domain.AuthIdentityID, now func() time.Time,
) (LineupProbeCredential, func(context.Context) error, error) {
	if gate == nil || now == nil || identity == "" {
		return LineupProbeCredential{}, nil, errors.New("a CLI-held probe needs its home gate, clock, and identity")
	}
	if err := home.validate(); err != nil {
		return LineupProbeCredential{}, nil, err
	}
	owner, err := newOwnershipLabel()
	if err != nil {
		return LineupProbeCredential{}, nil, errors.New("mint CLI-held probe read-hold holder")
	}
	at := now()
	hold, err := gate.AcquireCLIHeldHomeRead(
		ctx, home, identity, domain.AntigravityCallProofLaunch,
		domain.InvocationID("lineup-probe-"+owner.Value), at, at.Add(cliHeldProbeHoldWindow),
	)
	if err != nil {
		return LineupProbeCredential{}, nil, fmt.Errorf("take the CLI-held home for a lineup probe: %w", err)
	}
	lease := &cliHeldHomeLease{gate: gate, now: now, home: home, kind: domain.AntigravityCallProofLaunch, hold: hold}
	return LineupProbeCredential{mode: CodexAuthCLIHeld, home: &home, hold: lease}, lease.release, nil
}

func probeLineupHome(
	ctx context.Context, rt AttachedRuntime, provider reviewProvider, p LineupProbe, command []string,
	authorize RuntimeResourceAuthorizer, base Config,
) (LineupProbeOutput, error) {
	switch {
	case rt == nil:
		return LineupProbeOutput{}, errors.New("lineup probe requires an attaching runtime")
	case provider == nil || provider.credentialDelivery() != deliverCLIHeldHome:
		return LineupProbeOutput{}, errors.New("a CLI-held probe needs a CLI-held provider")
	case p.Credential.home == nil || p.Credential.hold == nil || len(p.Credential.body) != 0 ||
		p.Credential.mode != CodexAuthCLIHeld ||
		!provider.acceptsAuthMode(p.Credential.mode):
		return LineupProbeOutput{}, errors.New("a CLI-held probe needs a CLI-held home credential")
	case !digestPinnedImagePattern.MatchString(p.Image):
		return LineupProbeOutput{}, errors.New("lineup probe image is not digest-pinned")
	case len(command) == 0:
		return LineupProbeOutput{}, errors.New("lineup probe needs a command")
	case p.ScratchParent != "" && !cleanAbs(p.ScratchParent):
		return LineupProbeOutput{}, fmt.Errorf("lineup probe scratch parent %q is not a clean absolute non-root path", p.ScratchParent)
	}
	home := *p.Credential.home
	if err := home.validate(); err != nil {
		return LineupProbeOutput{}, err
	}
	if base.ScratchParent == "" && p.ScratchParent != "" {
		base.ScratchParent = p.ScratchParent
	}
	cfg := base.withDefaults()
	owner, err := newOwnershipLabel()
	if err != nil {
		return LineupProbeOutput{}, err
	}
	name := lineupProbeContainerName(owner.Value[:12])
	network := lineupProbeNetworkName(owner.Value[:12])
	if authorize != nil {
		if err := authorize(ctx, RuntimeResourceNames{Containers: []string{name}, Networks: []string{network}}); err != nil {
			return LineupProbeOutput{}, err
		}
	}
	if err := refuseHomeMountedWritable(ctx, rt, home.Volume); err != nil {
		return LineupProbeOutput{}, err
	}
	if err := CheckAntigravityRunSettings(ctx, AntigravityHome{
		Runtime: rt, Image: p.Image, Volume: home.Volume, config: base,
	}); err != nil {
		return LineupProbeOutput{}, fmt.Errorf("check the CLI-held home's settings for a lineup probe: %w", err)
	}
	run := &lineupProbeRun{
		cfg: cfg, ops: newRuntimeOps(rt, cfg), rt: rt, owner: owner, name: name, network: network,
		labels: append(runLabels("lineup-probe-"+owner.Value[:12]), owner),
	}
	out, runErr := run.probeHome(ctx, rt, provider, p, home, command)
	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), max(cfg.TeardownTimeout, time.Second))
	defer cancel()
	if cleanupErr := run.teardown(cleanupCtx); cleanupErr != nil {
		return LineupProbeOutput{}, errors.Join(runErr, cleanupErr)
	}
	if runErr != nil {
		return LineupProbeOutput{}, runErr
	}
	return out, nil
}

func (r *lineupProbeRun) probeHome(
	ctx context.Context, rt AttachedRuntime, provider reviewProvider, p LineupProbe, home ReviewHome, command []string,
) (LineupProbeOutput, error) {
	if err := r.openEgress(ctx, codexAuthProviderEndpoints(p.Credential.mode)); err != nil {
		return LineupProbeOutput{}, err
	}
	spec := ContainerSpec{
		Name: r.name, Image: p.Image, Command: slices.Clone(command),
		Env: append(provider.containerEnv(), proxyEnvironment(r.proxy.URL())...),
		Mounts: []Mount{{
			Type: MountVolume, Source: home.Volume, Target: provider.homeTarget(), ReadOnly: true,
		}},
		Labels: slices.Clone(r.labels), Network: r.network,
		Size: DefaultLaunchSize(LaunchReview),
	}
	stdout, stderr := procbound.NewTailBuffer(p.outputCap()), procbound.NewTailBuffer(p.outputCap())
	var status int
	if err := r.ops.runHelperRole(ctx, helperRole{
		spec: spec, label: "lineup probe container", claim: &r.container, owner: r.owner,
		check: CheckTeardown, class: LaunchReview, timeout: antigravityStoppedWait,
		verify:  func(rep InspectReport) error { return verifyAgentAllowlist(rep, spec, "") },
		journal: func(string) error { return p.Credential.hold.verifyStillAdmissible(ctx) },
		startAttached: func(ctx context.Context) error {
			startCtx, cancel := context.WithTimeout(ctx, lineupProbeTimeout)
			defer cancel()
			var err error
			status, err = rt.StartAttached(startCtx, r.name, nil, stdout, stderr)
			return err
		},
	}); err != nil {
		return LineupProbeOutput{}, err
	}
	return LineupProbeOutput{
		Stdout: stdout.Bytes(), Stderr: stderr.Bytes(), ExitStatus: status,
		ProviderReached: !r.proxy.LastProviderByte().IsZero(),
	}, nil
}
