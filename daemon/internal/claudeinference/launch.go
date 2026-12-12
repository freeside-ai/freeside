package claudeinference

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/inference"
	"github.com/freeside-ai/freeside/daemon/internal/procbound"
)

const (
	InitializeRequestID   = "freeside-model-discovery"
	initializeRequest     = `{"type":"control_request","request_id":"` + InitializeRequestID + `","request":{"subtype":"initialize"}}` + "\n"
	initializeOutputLimit = 1 << 20
)

type hostLaunch struct {
	name        string
	args        []string
	stdin       string
	outputLimit int
}

func (l hostLaunch) fail(reason string) error { return errors.New(l.name + ": " + reason) }

func (d *Driver) ProbeCredential(ctx context.Context, credential inference.Secret) (ProbeOutput, error) {
	launch := hostLaunch{
		name: "claude credential probe", args: commandArgs("", "", ProbePrompt),
		stdin: ProbeInput, outputLimit: probeOutputLimit,
	}
	if !credentialFits(credential) {
		return ProbeOutput{}, launch.fail("needs a credential")
	}
	return d.launch(ctx, launch, credential)
}

func (d *Driver) Initialize(ctx context.Context, credential inference.Secret) (ProbeOutput, error) {
	launch := hostLaunch{
		name: "claude model discovery", args: initializeArgs(),
		stdin: initializeRequest, outputLimit: initializeOutputLimit,
	}
	if !credentialFits(credential) {
		return ProbeOutput{}, launch.fail("needs a credential")
	}
	return d.launch(ctx, launch, credential)
}

func initializeArgs() []string {
	return []string{
		"-p", "--input-format", "stream-json", "--output-format", "stream-json", "--verbose",
		"--safe-mode", "--tools", "", "--strict-mcp-config", "--mcp-config", `{"mcpServers":{}}`,
		"--no-session-persistence", "--max-turns", "1",
	}
}

func (d *Driver) launch(ctx context.Context, launch hostLaunch, credential inference.Secret) (out ProbeOutput, err error) {
	callCtx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	call, err := d.acquire(callCtx, probeSiteID, cancel)
	if err != nil {
		return ProbeOutput{}, launch.fail("driver busy")
	}
	defer d.release(call)
	root, err := os.MkdirTemp("", "freeside-lineup-probe-")
	if err != nil {
		return ProbeOutput{}, launch.fail("create scratch directory")
	}
	defer func() {
		if cleanupErr := os.RemoveAll(root); cleanupErr != nil {
			out, err = ProbeOutput{}, launch.fail("remove scratch directory")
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
		return ProbeOutput{}, launch.fail("--version failed")
	}
	token, err := credentialPipe(credential)
	if err != nil {
		return ProbeOutput{}, launch.fail("hand the CLI its credential")
	}
	defer func() { _ = token.Close() }()
	cmd := exec.CommandContext(callCtx, binary, launch.args...) //nolint:gosec // G204: private content-pinned CLI copy; arguments are fixed but for the model and effort Probe checks; no shell.
	cmd.Dir = root
	cmd.Env = commandEnv(root,
		inference.Request{MaxComputeUnits: probeMaxOutputTokens}, inference.Site{Timeout: probeTimeout})
	cmd.ExtraFiles = []*os.File{token}
	cmd.Stdin = bytes.NewReader([]byte(launch.stdin))
	stdout := &boundedOutput{limit: launch.outputLimit, cancel: cancel}
	stderr := &boundedOutput{limit: probeOutputLimit, cancel: cancel}
	cmd.Stdout, cmd.Stderr = stdout, stderr
	runErr := procbound.Run(cmd, time.Second)
	if callCtx.Err() != nil {
		return ProbeOutput{}, launch.fail("call timed out or overflowed its output bound")
	}
	var exitErr *exec.ExitError
	if runErr != nil && !errors.As(runErr, &exitErr) {
		return ProbeOutput{}, launch.fail("run CLI")
	}
	return ProbeOutput{
		Version: version.Bytes(), Stdout: stdout.Bytes(), Stderr: stderr.Bytes(),
		ExitStatus: cmd.ProcessState.ExitCode(),
	}, nil
}
