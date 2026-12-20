package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/cordon"
	"github.com/freeside-ai/freeside/daemon/internal/daemoncompose"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

type antigravityTerminalFunc func(stdin io.Reader, stdout, stderr io.Writer) (cordon.Terminal, func() error, error)

func operatorTerminal(stdin io.Reader, stdout, stderr io.Writer) (cordon.Terminal, func() error, error) {
	in, inOK := stdin.(*os.File)
	out, outOK := stdout.(*os.File)
	diagnostics, errOK := stderr.(*os.File)
	if !inOK || !outOK || !errOK {
		return cordon.Terminal{}, nil, cordon.ErrNoTerminal
	}
	return cordon.OpenTerminal(in, out, diagnostics)
}

type antigravityConsole interface {
	SignInAntigravity(ctx context.Context, home cordon.AntigravityHome, cli string, terminal cordon.Terminal) (string, error)
	RemoveAntigravityHome(home cordon.AntigravityHome) error
}

type antigravityConsoleFunc func(ctx context.Context, st *store.Store, stateDir string) (antigravityConsole, error)

type antigravityDeps struct {
	terminal antigravityTerminalFunc
	console  antigravityConsoleFunc
}

func productionAntigravityDeps() antigravityDeps {
	return antigravityDeps{
		terminal: operatorTerminal,
		console: func(ctx context.Context, st *store.Store, stateDir string) (antigravityConsole, error) {
			return daemoncompose.AntigravitySignInBackend(ctx, st, stateDir)
		},
	}
}

type antigravitySignInConfig struct {
	Host         domain.ExecutionHostID
	Home         cordon.AntigravityHome
	AgentCLI     string
	CallApproval []domain.AntigravityCallKind
}

func (c antigravitySignInConfig) atThisConsole() bool { return c.Host == domain.DaemonHostID }

type antigravitySignInFlags struct {
	host, home, approveCalls string
	telemetryOff             bool
}

func (f *antigravitySignInFlags) register(flags *flag.FlagSet) {
	flags.StringVar(&f.host, "host", string(domain.DaemonHostID),
		"antigravity_cli: execution host id the CLI signs in on; daemon names the daemon's own host")
	flags.StringVar(&f.home, "home", "",
		"antigravity_cli: the home that freesided cordon antigravity-sign-in printed at the console of -host")
	flags.StringVar(&f.approveCalls, "approve-calls", "", approveCallsUsage)
	flags.BoolVar(&f.telemetryOff, "telemetry-off", false,
		"antigravity_cli: the owner checked, for this sign-in, that telemetry is off on the Google account (required)")
}

func (f *antigravitySignInFlags) set() bool {
	return f.host != string(domain.DaemonHostID) || f.home != "" || f.approveCalls != "" || f.telemetryOff
}

func (f *antigravitySignInFlags) resolve(agentCLI string) (antigravitySignInConfig, error) {
	cfg := antigravitySignInConfig{Host: domain.ExecutionHostID(f.host), AgentCLI: agentCLI}
	var err error
	if cfg.CallApproval, err = parseAntigravityCallApproval(f.approveCalls); err != nil {
		return antigravitySignInConfig{}, err
	}
	if !f.telemetryOff {
		return antigravitySignInConfig{}, errors.New("-telemetry-off is required: check on the Google account that telemetry " +
			"is off, since nothing reads the setting back")
	}
	if cfg.atThisConsole() {
		switch {
		case f.home != "":
			return antigravitySignInConfig{}, errors.New("-home names a home signed in on another host; " +
				"on the daemon's host the sign-in creates its own")
		case agentCLI == "":
			return antigravitySignInConfig{}, errors.New("-agent-cli is required")
		case !filepath.IsAbs(agentCLI):
			return antigravitySignInConfig{}, errors.New("-agent-cli must be an absolute path")
		}
		cfg.Home = cordon.NewAntigravityHome()
		return cfg, nil
	}
	switch {
	case agentCLI != "":
		return antigravitySignInConfig{}, errors.New("-agent-cli applies only to a sign-in on the daemon's host")
	case f.home == "":
		return antigravitySignInConfig{}, errors.New("-home is required for another host: sign in at its console with " +
			"freesided cordon antigravity-sign-in, which prints it")
	}
	if cfg.Home, err = cordon.ParseAntigravityHome(f.home); err != nil {
		return antigravitySignInConfig{}, fmt.Errorf("-home: %w", err)
	}
	return cfg, nil
}

type antigravitySignInRequest struct {
	antigravitySignInConfig
	DBPath       string
	EnrollmentID domain.ClientEnrollmentID
	Account      string
	First        *daemoncompose.AntigravityFirstSignIn
}

func openAntigravityTerminal(
	deps antigravityDeps, cfg antigravitySignInConfig, stdin io.Reader, stdout, stderr io.Writer,
) (cordon.Terminal, func() error, error) {
	if !cfg.atThisConsole() {
		return cordon.Terminal{}, func() error { return nil }, nil
	}
	return deps.terminal(stdin, stdout, stderr)
}

func signInAntigravity(
	ctx context.Context, st *store.Store, deps antigravityDeps, request antigravitySignInRequest,
	terminal cordon.Terminal, stdout, stderr io.Writer,
) error {
	signIn := daemoncompose.AntigravitySignIn{
		Store: st, EnrollmentID: request.EnrollmentID, Host: request.Host, Home: request.Home,
		AccountBinding: request.Account, CallApproval: request.CallApproval, First: request.First,
		Now: func() time.Time { return time.Now().UTC() },
	}
	if request.atThisConsole() {
		db, err := filepath.Abs(request.DBPath)
		if err != nil {
			return fmt.Errorf("resolve -db: %w", err)
		}
		console, err := deps.console(ctx, st, filepath.Dir(db))
		if err != nil {
			return err
		}
		_, _ = fmt.Fprint(stderr, cordon.AntigravitySignInGuidance)
		signIn.AtConsole = func(ctx context.Context) (string, error) {
			return console.SignInAntigravity(ctx, request.Home, request.AgentCLI, terminal)
		}
		signIn.RemoveNewHome = func() error { return console.RemoveAntigravityHome(request.Home) }
	}
	result, err := signIn.Record(ctx)
	if err != nil {
		return explainEnrollmentFailure(err)
	}
	return reportAntigravityResult(stdout, stderr, request.atThisConsole(), result)
}

func reportAntigravityResult(
	stdout, stderr io.Writer, tierRead bool, result daemoncompose.AntigravitySignInResult,
) error {
	if err := json.NewEncoder(stdout).Encode(result); err != nil {
		return fmt.Errorf("write enrollment result: %w", err)
	}
	if result.ReplacedHome != "" {
		_, _ = fmt.Fprintf(stderr, "The sign-in this one replaces is in %s; Freeside starts nothing on it now, so you can delete it\n",
			result.ReplacedHome)
	}
	switch {
	case result.Tier != "":
		_, _ = fmt.Fprintf(stderr, "Antigravity plan tier: %s\n", result.Tier)
	case tierRead:
		_, _ = fmt.Fprintln(stderr, "Antigravity plan tier: could not be read; the sign-in is recorded")
	}
	return nil
}

const approveCallsUsage = "antigravity_cli: the kinds of call the owner approves this sign-in for " +
	"with no person behind them, comma-separated from review, model_list, usage_reading, " +
	"proof_launch, and writer, or none (required)"

func parseAntigravityCallApproval(value string) ([]domain.AntigravityCallKind, error) {
	if value == "" {
		return nil, errors.New("-approve-calls is required: list the kinds of call to approve, or none")
	}
	if value == "none" {
		return nil, nil
	}
	var kinds []domain.AntigravityCallKind
	for part := range strings.SplitSeq(value, ",") {
		if part == "none" {
			return nil, errors.New("-approve-calls: none can't be listed with a kind")
		}
		kind, err := domain.ParseAntigravityCallKind(part)
		if err != nil {
			return nil, fmt.Errorf("-approve-calls: %w", err)
		}
		kinds = append(kinds, kind)
	}
	if err := domain.ValidateAntigravityCallKinds(kinds); err != nil {
		return nil, fmt.Errorf("-approve-calls: %w", err)
	}
	return kinds, nil
}
