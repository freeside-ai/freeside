package claudeinference

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/inference"
	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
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

func DecodeProbe(stdout []byte, model string) error {
	req := inference.Request{
		SiteID: probeSiteID, MaxOutput: probeOutputLimit, MaxComputeUnits: probeMaxOutputTokens, Model: model,
	}
	site := inference.Site{
		ID: probeSiteID, Timeout: probeTimeout, MaxOutputBytes: probeOutputLimit,
		MaxComputeUnits: probeMaxOutputTokens, ValidateOutput: validateProbeAnswer,
	}
	_, err := decodeCompletion(stdout, req, site)
	var failure *inference.DriverFailure
	if errors.As(err, &failure) {
		return fmt.Errorf("the judgment completion failed its decode: %s", failure.Cause)
	}
	return err
}

func validateProbeAnswer(output []byte) error {
	var answer struct {
		Answer *string `json:"answer"`
	}
	if err := strictjson.Decode(output, &answer, strictjson.RejectInvalidUTF8, probeOutputLimit); err != nil {
		return err
	}
	if answer.Answer == nil {
		return errors.New("the probe answer has no answer field")
	}
	return nil
}
