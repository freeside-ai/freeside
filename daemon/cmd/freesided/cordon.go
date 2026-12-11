package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"os/user"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/cordon"
	"github.com/freeside-ai/freeside/daemon/internal/cordonhost"
	"github.com/freeside-ai/freeside/daemon/internal/daemoncompose"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func runCordonMain(args []string) {
	if len(args) > 0 {
		switch args[0] {
		case "probe":
			os.Exit(cordon.RunProbe(args[1:], os.Stdout))
		case "stand-in":
			os.Exit(cordon.RunStandIn(args[1:], os.Stdin))
		case "disclaim":
			os.Exit(cordon.RunDisclaimed(args[1:], os.Stderr))
		case "supervise":
			os.Exit(cordon.RunSupervisor(args[1:]))
		case "serve":
			os.Exit(runCordonServe(args[1:]))
		case "holds":
			os.Exit(runCordonHolds(context.Background(), args[1:], os.Stdout, os.Stderr))
		}
	}
	fmt.Fprintln(os.Stderr, "usage: freesided cordon probe <spec-json>")
	fmt.Fprintln(os.Stderr, "       freesided cordon stand-in <log>")
	fmt.Fprintln(os.Stderr, "       freesided cordon disclaim <program> [args]")
	fmt.Fprintln(os.Stderr, "       freesided cordon supervise <runs-root> <run-id>")
	fmt.Fprintln(os.Stderr, "       freesided cordon serve -control-root DIR -socket PATH -launch-agent-plist PATH [cordon flags]")
	fmt.Fprintln(os.Stderr, "       freesided cordon holds -socket PATH")
	os.Exit(2)
}

func runCordonServe(args []string) int {
	flags := flag.NewFlagSet("freesided cordon serve", flag.ContinueOnError)
	controlRoot := flags.String("control-root", "",
		"the launcher's own directory: its runs, staged seeds, and socket live under it, and a launch can't reach it")
	socket := flags.String("socket", "", "the Unix socket to serve on, under -control-root or a -cordon-protected-root")
	plist := flags.String("launch-agent-plist", "", "the LaunchAgent plist that starts this launcher, which must be root-owned")
	backendConfig := cordonBackendFlags(flags)
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if flags.NArg() != 0 || *controlRoot == "" || *socket == "" || *plist == "" {
		fmt.Fprintln(os.Stderr, "freesided cordon serve: -control-root, -socket, and -launch-agent-plist are required")
		return 2
	}
	logger := slog.New(slog.NewTextHandler(os.Stderr, nil))
	if err := serveCordon(*controlRoot, *socket, *plist, backendConfig(), logger); err != nil {
		logger.Error("cordon launcher", "error", err)
		return 1
	}
	return 0
}

const cordonHoldsTimeout = 5 * time.Minute

func runCordonHolds(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("freesided cordon holds", flag.ContinueOnError)
	flags.SetOutput(stderr)
	socket := flags.String("socket", "", "the Unix socket the host's launcher serves on")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if flags.NArg() != 0 || *socket == "" {
		_, _ = fmt.Fprintln(stderr, "freesided cordon holds: -socket is required")
		return 2
	}
	ctx, cancel := context.WithTimeout(ctx, cordonHoldsTimeout)
	defer cancel()
	runs, err := cordonhost.Holds(ctx, *socket, buildVersion())
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "can't tell whether the launcher holds a launch: %v\n", err)
		return 2
	}
	if len(runs) == 0 {
		_, _ = fmt.Fprintln(stdout, "holds no launch")
		return 0
	}
	for _, run := range runs {
		_, _ = fmt.Fprintf(stdout, "holds %s\n", run)
	}
	return 1
}

func serveCordon(controlRoot, socket, plist string, backendConfig daemoncompose.CordonBackendConfig, logger *slog.Logger) error {
	if backendConfig.CodexCLI != "" || backendConfig.CodexCLISHA256 != "" {
		return errors.New("-cordon-codex-cli pins the Codex CLI on the daemon's host only; a host launcher takes none")
	}
	account, err := daemoncompose.LookupCordonAccount()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(controlRoot, 0o700); err != nil {
		return fmt.Errorf("control root: %w", err)
	}
	cfg, err := daemoncompose.CordonConfig(backendConfig, account, controlRoot, nil, nil)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(socket), 0o700); err != nil {
		return fmt.Errorf("socket directory: %w", err)
	}
	exe, err := os.Executable()
	if err != nil {
		return fmt.Errorf("find the launcher's binary: %w", err)
	}
	if err := cordonhost.CheckInstall(cordonhost.Install{
		Binary: exe, Plist: plist, Socket: socket, ProtectedRoots: cfg.ProtectedRoots,
	}); err != nil {
		return err
	}
	binary, err := filepath.EvalSymlinks(exe)
	if err != nil {
		return err
	}
	resolvedPlist, err := filepath.EvalSymlinks(plist)
	if err != nil {
		return err
	}
	resolvedSocket, err := filepath.EvalSymlinks(filepath.Dir(socket))
	if err != nil {
		return err
	}
	resolvedSocket = filepath.Join(resolvedSocket, filepath.Base(socket))
	classes, err := servedClasses(cfg, cordon.Launcher{Socket: resolvedSocket, Binary: binary, Plist: resolvedPlist})
	if err != nil {
		return err
	}
	me, err := user.Current()
	if err != nil {
		return err
	}
	uid, err := strconv.Atoi(me.Uid)
	if err != nil {
		return fmt.Errorf("the run account's uid %q: %w", me.Uid, err)
	}
	server, err := cordonhost.NewServer(cordonhost.ServerConfig{
		Build: buildVersion(), Classes: classes, Account: cordonhost.Account{Name: me.Username, UID: uid},
		SeedRoot: filepath.Join(controlRoot, "seeds"), Logger: logger,
	})
	if err != nil {
		return err
	}
	ln, err := listenCordonSocket(socket)
	if err != nil {
		return err
	}
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGTERM, syscall.SIGINT)
	go func() {
		<-signals
		server.Close()
	}()
	logger.Info("cordon launcher serving", "socket", socket, "build", buildVersion(), "digest", classes[0].Backend.ConfigurationDigest())
	return server.Serve(ln)
}

func servedClasses(cfg cordon.Config, launcher cordon.Launcher) ([]cordonhost.ServedClass, error) {
	var classes []cordonhost.ServedClass
	for _, class := range []domain.RunnerBackendClass{
		domain.BackendCordonedHostProcess, domain.BackendUncordonedSimulatorHostProcess,
		domain.BackendUncordonedDesktopHostProcess, domain.BackendUncordonedSimulatorDesktopHostProcess,
	} {
		backend, err := cordon.NewForClass(cfg, class, cordonhost.NoForgeSeeder{})
		if err != nil {
			return nil, fmt.Errorf("the %s class: %w", class, err)
		}
		suite, err := cordon.NewSuite(backend, cordon.WithConformanceRecorder(cordonhost.ConnectionRecorder()),
			cordon.WithLauncher(launcher))
		if err != nil {
			return nil, fmt.Errorf("the %s class: %w", class, err)
		}
		classes = append(classes, cordonhost.ServedClass{Backend: backend, Suite: suite})
	}
	return classes, nil
}

func listenCordonSocket(path string) (net.Listener, error) {
	info, err := os.Lstat(path)
	switch {
	case err == nil && info.Mode()&fs.ModeSocket != 0:
		if err := os.Remove(path); err != nil {
			return nil, fmt.Errorf("remove an earlier launcher's socket: %w", err)
		}
	case err == nil:
		return nil, fmt.Errorf("%s exists and is not a socket", path)
	case !errors.Is(err, fs.ErrNotExist):
		return nil, err
	}
	ln, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, 0o600); err != nil {
		_ = ln.Close()
		return nil, err
	}
	return ln, nil
}

func cordonBackendFlags(flags *flag.FlagSet) func() daemoncompose.CordonBackendConfig {
	agentCLI := flags.String("cordon-agent-cli", "",
		"with -driver claude: absolute path of the pinned agent CLI a cordoned launch runs; empty (default) configures no cordon")
	agentCLISHA256 := flags.String("cordon-agent-cli-sha256", "",
		"SHA-256 of -cordon-agent-cli in lowercase hex; required with it")
	codexCLI := flags.String("cordon-codex-cli", "",
		"with -cordon-agent-cli: absolute path of the pinned Codex CLI a cordoned Codex review runs on this host; empty (default) configures no cordoned Codex review")
	codexCLISHA256 := flags.String("cordon-codex-cli-sha256", "",
		"SHA-256 of -cordon-codex-cli in lowercase hex; required with it")
	projects := flags.String("cordon-projects", "",
		"directory holding the owner's other projects, whose .env files a launch can't read; required with -cordon-agent-cli")
	var protectedRoots repeatedStringFlag
	flags.Var(&protectedRoots, "cordon-protected-root",
		"directory a cordoned launch can't list, read, write, or reach a socket under, besides -state-dir; repeatable")
	stallLimit := flags.Duration("cordon-stall-limit", daemoncompose.DefaultCordonStallLimit,
		"end a cordoned launch whose output has been silent this long")
	endGrace := flags.Duration("cordon-end-grace", daemoncompose.DefaultCordonEndGrace,
		"time a cordoned launch being ended has between SIGTERM and SIGKILL")
	endProofTimeout := flags.Duration("cordon-end-proof-timeout", daemoncompose.DefaultCordonEndProofTimeout,
		"bound on the proof that no process of a cordoned launch is alive; a launch it can't prove ended is blocked")
	return func() daemoncompose.CordonBackendConfig {
		return daemoncompose.CordonBackendConfig{
			AgentCLI: *agentCLI, AgentCLISHA256: *agentCLISHA256, Projects: *projects,
			CodexCLI: *codexCLI, CodexCLISHA256: *codexCLISHA256,
			ProtectedRoots: protectedRoots,
			StallLimit:     *stallLimit, EndGrace: *endGrace, EndProofTimeout: *endProofTimeout,
		}
	}
}
