package cordonhost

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
	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func Main(args []string, launcherBuild string) int {
	if len(args) > 0 {
		switch args[0] {
		case "probe":
			return cordon.RunProbe(args[1:], os.Stdout)
		case "stand-in":
			return cordon.RunStandIn(args[1:], os.Stdin)
		case "disclaim":
			return cordon.RunDisclaimed(args[1:], os.Stderr)
		case "supervise":
			return cordon.RunSupervisor(args[1:])
		case "serve":
			return runCordonServe(args[1:], launcherBuild)
		case "antigravity-sign-in":
			return runAntigravitySignIn(context.Background(), args[1:], os.Stdin, os.Stdout, os.Stderr)
		case "holds":
			return runCordonHolds(context.Background(), args[1:], launcherBuild, os.Stdout, os.Stderr)
		}
	}
	fmt.Fprintln(os.Stderr, "usage: freesided cordon probe <spec-json>")
	fmt.Fprintln(os.Stderr, "       freesided cordon stand-in <log>")
	fmt.Fprintln(os.Stderr, "       freesided cordon disclaim <program> [args]")
	fmt.Fprintln(os.Stderr, "       freesided cordon supervise <runs-root> <run-id>")
	fmt.Fprintln(os.Stderr, "       freesided cordon serve -control-root DIR -socket PATH -launch-agent-plist PATH [cordon flags]")
	fmt.Fprintln(os.Stderr, "       freesided cordon antigravity-sign-in -control-root DIR -agy-cli PATH [cordon flags]")
	fmt.Fprintln(os.Stderr, "       freesided cordon holds -socket PATH")
	return 2
}

func runCordonServe(args []string, launcherBuild string) int {
	flags := flag.NewFlagSet("freesided cordon serve", flag.ContinueOnError)
	controlRoot := flags.String("control-root", "",
		"the launcher's own directory: its runs, staged seeds, and socket live under it, and a launch can't reach it")
	socket := flags.String("socket", "", "the Unix socket to serve on, under -control-root or a -cordon-protected-root")
	plist := flags.String("launch-agent-plist", "", "the LaunchAgent plist that starts this launcher, which must be root-owned")
	backendConfig := cordon.BackendFlags(flags)
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if flags.NArg() != 0 || *controlRoot == "" || *socket == "" || *plist == "" {
		fmt.Fprintln(os.Stderr, "freesided cordon serve: -control-root, -socket, and -launch-agent-plist are required")
		return 2
	}
	logger := slog.New(slog.NewTextHandler(os.Stderr, nil))
	if err := serveCordon(*controlRoot, *socket, *plist, backendConfig(), launcherBuild, logger); err != nil {
		logger.Error("cordon launcher", "error", err)
		return 1
	}
	return 0
}

const cordonHoldsTimeout = 5 * time.Minute

func runCordonHolds(ctx context.Context, args []string, launcherBuild string, stdout, stderr io.Writer) int {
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
	runs, err := Holds(ctx, *socket, launcherBuild)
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

func serveCordon(controlRoot, socket, plist string, backendConfig cordon.BackendConfig, launcherBuild string, logger *slog.Logger) error {
	cfg, err := hostConfig(controlRoot, backendConfig)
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
	if err := CheckInstall(Install{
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
	server, err := NewServer(ServerConfig{
		LauncherBuild: launcherBuild, Classes: classes, Account: Account{Name: me.Username, UID: uid},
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
	logger.Info("cordon launcher serving", "socket", socket, "launcher_build", launcherBuild, "digest", classes[0].Backend.ConfigurationDigest())
	return server.Serve(ln)
}

func hostConfig(controlRoot string, backendConfig cordon.BackendConfig) (cordon.Config, error) {
	if backendConfig.CodexCLI != "" || backendConfig.CodexCLISHA256 != "" {
		return cordon.Config{}, errors.New("-cordon-codex-cli pins the Codex CLI on the daemon's host only; a host launcher takes none")
	}
	account, err := cordon.LookupAccount()
	if err != nil {
		return cordon.Config{}, err
	}
	if err := os.MkdirAll(controlRoot, 0o700); err != nil {
		return cordon.Config{}, fmt.Errorf("control root: %w", err)
	}
	return cordon.NewConfig(backendConfig, account, controlRoot, nil, nil)
}

func servedClasses(cfg cordon.Config, launcher cordon.Launcher) ([]ServedClass, error) {
	var classes []ServedClass
	for _, class := range []domain.RunnerBackendClass{
		domain.BackendCordonedHostProcess, domain.BackendUncordonedSimulatorHostProcess,
		domain.BackendUncordonedDesktopHostProcess, domain.BackendUncordonedSimulatorDesktopHostProcess,
	} {
		backend, err := cordon.NewForClass(cfg, class, NoForgeSeeder{})
		if err != nil {
			return nil, fmt.Errorf("the %s class: %w", class, err)
		}
		suite, err := cordon.NewSuite(backend, cordon.WithConformanceRecorder(ConnectionRecorder()),
			cordon.WithLauncher(launcher))
		if err != nil {
			return nil, fmt.Errorf("the %s class: %w", class, err)
		}
		classes = append(classes, ServedClass{Backend: backend, Suite: suite})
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
