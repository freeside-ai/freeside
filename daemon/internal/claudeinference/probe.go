package claudeinference

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/inference"
	"github.com/freeside-ai/freeside/daemon/internal/procbound"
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

func (d *Driver) Probe(ctx context.Context, model, nativeEffort string, credential inference.Secret) (out ProbeOutput, err error) {
	if model == "" || !inference.ValidLaunchValue(model) || !inference.ValidLaunchValue(nativeEffort) ||
		!credentialFits(credential) {
		return ProbeOutput{}, errors.New("claude probe needs a credential and valid launch values")
	}
	callCtx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	call, err := d.acquire(callCtx, probeSiteID, cancel)
	if err != nil {
		return ProbeOutput{}, errors.New("claude probe: driver busy")
	}
	defer d.release(call)
	root, err := os.MkdirTemp("", "freeside-lineup-probe-")
	if err != nil {
		return ProbeOutput{}, errors.New("claude probe: create scratch directory")
	}
	defer func() {
		if cleanupErr := os.RemoveAll(root); cleanupErr != nil {
			out, err = ProbeOutput{}, errors.New("claude probe: remove scratch directory")
		}
	}()
	binary := filepath.Join(root, "claude")
	if err := d.writePrivateBinary(binary); err != nil {
		return ProbeOutput{}, err
	}
	versionCtx, cancelVersion := context.WithTimeout(callCtx, probeVersionTimeout)
	version := &boundedOutput{limit: probeOutputLimit, cancel: cancelVersion}
	versionCmd := exec.CommandContext(versionCtx, binary, "--version") //nolint:gosec // G204: private content-pinned CLI copy, fixed argument.
	versionCmd.Dir = root
	versionCmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + root, "CLAUDE_CONFIG_DIR=" + root, "DISABLE_AUTOUPDATER=1"}
	versionCmd.Stdout = version
	versionErr := procbound.Run(versionCmd, time.Second)
	cancelVersion()
	if versionErr != nil {
		return ProbeOutput{}, errors.New("claude probe: --version failed")
	}
	token, err := credentialPipe(credential)
	if err != nil {
		return ProbeOutput{}, errors.New("claude probe: hand the CLI its credential")
	}
	defer func() { _ = token.Close() }()
	cmd := exec.CommandContext(callCtx, binary, commandArgs(model, nativeEffort, ProbePrompt)...) //nolint:gosec // G204: private content-pinned CLI copy; model and effort checked above; no shell.
	cmd.Dir = root
	cmd.Env = commandEnv(root,
		inference.Request{MaxComputeUnits: probeMaxOutputTokens}, inference.Site{Timeout: probeTimeout})
	cmd.ExtraFiles = []*os.File{token}
	cmd.Stdin = bytes.NewReader([]byte(ProbeInput))
	stdout := &boundedOutput{limit: probeOutputLimit, cancel: cancel}
	stderr := &boundedOutput{limit: probeOutputLimit, cancel: cancel}
	cmd.Stdout, cmd.Stderr = stdout, stderr
	runErr := procbound.Run(cmd, time.Second)
	if callCtx.Err() != nil {
		return ProbeOutput{}, errors.New("claude probe: call timed out or overflowed its output bound")
	}
	var exitErr *exec.ExitError
	if runErr != nil && !errors.As(runErr, &exitErr) {
		return ProbeOutput{}, errors.New("claude probe: run CLI")
	}
	return ProbeOutput{
		Version: version.Bytes(), Stdout: stdout.Bytes(), Stderr: stderr.Bytes(),
		ExitStatus: cmd.ProcessState.ExitCode(),
	}, nil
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
