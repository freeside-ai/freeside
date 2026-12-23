package claudeinference

import (
	"context"
	"errors"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/inference"
)

const probeSiteID = "lineup_probe"

const (
	ProbePrompt          = "You are checking that this model answers. Reply with only a JSON object whose one field, answer, holds the word OK."
	ProbeInput           = "Reply with a JSON object whose one field, answer, holds the word OK."
	probeTimeout         = 2 * time.Minute
	probeVersionTimeout  = 30 * time.Second
	probeMaxOutputTokens = 4096
	probeOutputLimit     = 64 << 10
)

type ProbeOutput struct {
	Version    []byte
	Stdout     []byte
	Stderr     []byte
	ExitStatus int
}

func (d *Driver) Probe(ctx context.Context, model, nativeEffort string, credential inference.Secret) (ProbeOutput, error) {
	if model == "" || !inference.ValidLaunchValue(model) || !inference.ValidLaunchValue(nativeEffort) ||
		!credentialFits(credential) {
		return ProbeOutput{}, errors.New("claude probe needs a credential and valid launch values")
	}
	return d.launch(ctx, hostLaunch{
		name: "claude probe", args: commandArgs(model, nativeEffort, ProbePrompt),
		stdin: ProbeInput, outputLimit: probeOutputLimit,
	}, credential)
}
