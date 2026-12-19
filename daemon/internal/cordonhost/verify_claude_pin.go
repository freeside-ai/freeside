package cordonhost

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"syscall"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/cordon"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

type claudePinEvidence struct {
	Version            int    `json:"version"`
	LauncherBuild      string `json:"launcher_build"`
	AgentCLI           string `json:"agent_cli"`
	AgentCLISHA256     string `json:"agent_cli_sha256"`
	RetainedExecutable string `json:"retained_executable"`
}

func runVerifyClaudePin(ctx context.Context, args []string, build string, stdout, stderr io.Writer, check func(Install) error) int {
	opts, err := parseLauncherOptions("verify-claude-pin", args, stderr)
	if err != nil {
		return 2
	}
	cfg, err := opts.installedConfig(check)
	if err == nil {
		err = verifyClaudePin(ctx, cfg, opts.socket, build)
	}
	if err == nil {
		err = json.NewEncoder(stdout).Encode(claudePinEvidence{
			Version: 1, LauncherBuild: build, AgentCLI: opts.backend.AgentCLI,
			AgentCLISHA256: cfg.AgentCLISHA256, RetainedExecutable: cfg.AgentCLI,
		})
	}
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "cannot verify the launcher's Claude pin: %v\n", err)
		return 1
	}
	return 0
}

func verifyClaudePin(ctx context.Context, cfg cordon.Config, socket, build string) error {
	if build == "" {
		return errors.New("missing launcher build")
	}
	account, err := launcherAccount()
	if err != nil {
		return err
	}
	info, err := os.Lstat(socket)
	if err != nil {
		return err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || int(stat.Uid) != account.UID || info.Mode() != os.ModeSocket|0o600 {
		return errors.New("expected the run account's private launcher socket")
	}
	const class = domain.BackendUncordonedSimulatorHostProcess
	backend, err := cordon.NewForClass(cfg, class, NoForgeSeeder{})
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var d net.Dialer
	conn, err := d.DialContext(ctx, "unix", socket)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	hello, err := exchangeHellos(conn, build)
	if err != nil {
		return err
	}
	if hello.Launcher == "" || hello.Account != account || hello.ConfigurationDigest(class) != backend.ConfigurationDigest() {
		return errors.New("launcher identity, account, or configuration does not match the installation")
	}
	return cfg.VerifyLauncherClaude()
}
