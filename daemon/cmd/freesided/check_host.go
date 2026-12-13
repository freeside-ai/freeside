package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/credentialpattern"
	"github.com/freeside-ai/freeside/daemon/internal/daemoncompose"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
)

const checkHostPrintedOutput = 16 << 10

var checkHostStream = controlStream{
	route: "/hosts/check", name: "host check",
	unavailable: errors.New("the running daemon doesn't serve check-host; update it"),
	dialFailed:  errors.New("contact running daemon"),
}

type hostChecker interface {
	Begin(ctx context.Context) (context.Context, func(), error)
	Run(ctx context.Context, request daemoncompose.HostCheckRequest, report daemoncompose.HostCheckReport) (daemoncompose.HostCheckTally, error)
}

func hostCheckerFor(checks *daemoncompose.HostChecks) hostChecker {
	if checks == nil {
		return nil
	}
	return checks
}

func runCheckHostMain(args []string) {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if err := runCheckHostCommand(ctx, args, os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, "freesided check-host:", err)
		os.Exit(1)
	}
}

type checkHostConfig struct {
	DBPath  string
	Request daemoncompose.HostCheckRequest
}

func runCheckHostCommand(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	cfg, err := parseCheckHostConfig(args, stderr)
	if err != nil {
		return err
	}
	access, err := openStoreOrControl(cfg.DBPath)
	if err != nil {
		return err
	}
	if access.client == nil {
		return errors.Join(
			errors.New("no daemon is running for this database; start the daemon, since the host check runs inside it"),
			access.Close())
	}
	defer access.client.Close()
	err = callControlStream(ctx, access.client, checkHostStream,
		canonicalControlArgs(args, access.client.dbPath), stdout, stdout)
	if err != nil && ctx.Err() != nil {
		return errors.New("interrupted; the daemon stops the running check and gives its place back once the check's end is proven")
	}
	return err
}

func parseCheckHostConfig(args []string, output io.Writer) (checkHostConfig, error) {
	var (
		cfg           checkHostConfig
		host, project string
	)
	flags := flag.NewFlagSet("freesided check-host", flag.ContinueOnError)
	flags.SetOutput(output)
	flags.StringVar(&cfg.DBPath, "db", "", "existing SQLite database path (required)")
	flags.StringVar(&host, "host", "", "execution host id (required); daemon names the daemon's own host")
	flags.StringVar(&project, "project", "", "project whose default-branch recipe runs; required when the daemon serves more than one")
	if err := flags.Parse(args); err != nil {
		return checkHostConfig{}, err
	}
	if flags.NArg() != 0 {
		return checkHostConfig{}, fmt.Errorf("unexpected positional arguments: %v", flags.Args())
	}
	if cfg.DBPath == "" {
		return checkHostConfig{}, errors.New("-db is required")
	}
	if host == "" {
		return checkHostConfig{}, errors.New("-host is required")
	}
	cfg.Request = daemoncompose.HostCheckRequest{
		Host: domain.ExecutionHostID(host), Project: domain.ProjectID(project),
	}
	return cfg, nil
}

func (p *pairingControl) registerCheckHostRoute(mux *http.ServeMux, checks hostChecker) {
	mux.HandleFunc("POST "+checkHostStream.route, func(w http.ResponseWriter, r *http.Request) {
		var envelope controlEnvelope
		if err := strictjson.DecodeReader(r.Body, &envelope, strictjson.RejectInvalidUTF8, maxControlRequestBytes); err != nil ||
			envelope.DBPath != p.dbPath || len(envelope.Payload) == 0 {
			writeControlError(w, errors.New("database path mismatch or invalid request"))
			return
		}
		if checks == nil {
			writeControlError(w, errors.New("the running daemon has no execution driver to run a host check with"))
			return
		}
		args, err := decodeControlPayload[[]string](envelope.Payload)
		if err != nil {
			writeControlError(w, err)
			return
		}
		cfg, err := parseCheckHostConfig(args, io.Discard)
		if err != nil {
			writeControlError(w, err)
			return
		}
		ctx, done, err := checks.Begin(r.Context())
		if err != nil {
			writeControlError(w, err)
			return
		}
		defer done()
		p.streamControlRun(w, ctx, func(ctx context.Context, _ *bytes.Buffer, stream io.Writer) error {
			return reportHostCheck(ctx, checks, cfg.Request, stream)
		})
	})
}

func reportHostCheck(
	ctx context.Context, checks hostChecker, request daemoncompose.HostCheckRequest, out io.Writer,
) error {
	var commands int
	tally, err := checks.Run(ctx, request, daemoncompose.HostCheckReport{
		Tip: func(tip daemoncompose.HostCheckTip) {
			commands = tip.Commands
			_, _ = fmt.Fprintf(out, "tip %s of %s %s (project %s)\nrecipe %s\n",
				tip.SHA, tip.Repository, tip.BaseRef, tip.Project, tip.Recipe)
		},
		Waiting: func(reason string) { _, _ = fmt.Fprintf(out, "waiting for %s\n", reason) },
		Ended: func(command engine.HostCheckCommand) {
			_, _ = io.WriteString(out, hostCheckLine(command, commands))
		},
	})
	if err != nil {
		return err
	}
	_, _ = fmt.Fprintf(out, "%d of %d commands passed on host %s\n",
		tally.Commands-tally.Failed, tally.Commands, request.Host)
	if tally.Failed != 0 {
		return fmt.Errorf("%d of %d commands failed on host %s", tally.Failed, tally.Commands, request.Host)
	}
	return nil
}

func hostCheckLine(command engine.HostCheckCommand, commands int) string {
	var line strings.Builder
	fmt.Fprintf(&line, "[%d/%d] %q: %s in %s\n", command.Position, commands, command.Argv,
		hostCheckEnd(command), command.Elapsed.Round(100*time.Millisecond))
	if command.Passed() || len(command.Output) == 0 {
		return line.String()
	}
	if credentialpattern.Match(command.Output) {
		line.WriteString("its output is withheld: it matches a credential pattern\n")
		return line.String()
	}
	kept := outputEnd(command.Output)
	if command.Truncated || len(kept) < len(command.Output) {
		line.WriteString("the end of its output:\n")
	} else {
		line.WriteString("its output:\n")
	}
	line.Write(kept)
	if !bytes.HasSuffix(kept, []byte("\n")) {
		line.WriteByte('\n')
	}
	return line.String()
}

func hostCheckEnd(command engine.HostCheckCommand) string {
	end := "ended unrecognized"
	switch command.Outcome {
	case engine.HostCheckExited:
		return fmt.Sprintf("exit code %d", command.ExitCode)
	case engine.HostCheckStalled:
		end = "stalled"
	case engine.HostCheckTimedOut:
		end = "timed out"
	case engine.HostCheckLost:
		end = "lost"
	case engine.HostCheckNotStarted:
		end = "not started"
	case engine.HostCheckHistoryRefused:
		end = "refused"
	}
	if command.Reason != "" {
		end += " (" + command.Reason + ")"
	}
	return end
}

func outputEnd(output []byte) []byte {
	if len(output) <= checkHostPrintedOutput {
		return output
	}
	kept := output[len(output)-checkHostPrintedOutput:]
	if at := bytes.IndexByte(kept, '\n'); at >= 0 && at < len(kept)-1 {
		kept = kept[at+1:]
	}
	return kept
}
