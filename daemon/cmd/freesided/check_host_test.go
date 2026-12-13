package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/daemoncompose"
	"github.com/freeside-ai/freeside/daemon/internal/daemonlock"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
)

type fakeHostChecker struct {
	run func(context.Context, daemoncompose.HostCheckRequest, daemoncompose.HostCheckReport) (daemoncompose.HostCheckTally, error)
}

func (f fakeHostChecker) Begin(ctx context.Context) (context.Context, func(), error) {
	return ctx, func() {}, nil
}

func (f fakeHostChecker) Run(
	ctx context.Context, request daemoncompose.HostCheckRequest, report daemoncompose.HostCheckReport,
) (daemoncompose.HostCheckTally, error) {
	return f.run(ctx, request, report)
}

func serveCheckHost(t *testing.T, checks hostChecker) (dbPath string) {
	t.Helper()
	dbPath = filepath.Join(t.TempDir(), "freeside.db")
	lock, err := daemonlock.Acquire(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = lock.Close() })
	p, err := newPairingControl(dbPath, "")
	if err != nil {
		t.Fatal(err)
	}
	p.configure("http://127.0.0.1:7331", nil)
	p.registerCheckHostRoute(p.mux, checks)
	served := make(chan error, 1)
	go func() { served <- p.Serve() }()
	t.Cleanup(func() {
		_ = p.Close()
		if err := <-served; !errors.Is(err, http.ErrServerClosed) {
			t.Error(err)
		}
	})
	if err := p.publish(); err != nil {
		t.Fatal(err)
	}
	return dbPath
}

func TestCheckHostStreamsEachResultAndFailsOnAFailedCommand(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("early\n", checkHostPrintedOutput) + "the last line"
	tally := daemoncompose.HostCheckTally{Commands: 3, Failed: 2}
	dbPath := serveCheckHost(t, fakeHostChecker{run: func(
		_ context.Context, request daemoncompose.HostCheckRequest, report daemoncompose.HostCheckReport,
	) (daemoncompose.HostCheckTally, error) {
		if request != (daemoncompose.HostCheckRequest{Host: "mini", Project: "widgets"}) {
			t.Errorf("request = %+v", request)
		}
		report.Tip(daemoncompose.HostCheckTip{
			Project: "widgets", Repository: "acme/widgets", BaseRef: "main", SHA: "tip-sha", Recipe: "sha256:recipe", Commands: 3,
		})
		report.Waiting("a free place on host mini (2 of 2 in use)")
		report.Ended(engine.HostCheckCommand{
			Position: 1, Argv: []string{"make", "lint"}, Outcome: engine.HostCheckExited,
			Output: []byte("quiet when it passes"), Elapsed: 90 * time.Second,
		})
		report.Ended(engine.HostCheckCommand{
			Position: 2, Argv: []string{"make", "test"}, Outcome: engine.HostCheckExited, ExitCode: 2, Output: []byte(long),
		})
		report.Ended(engine.HostCheckCommand{
			Position: 3, Argv: []string{"make", "log"}, Outcome: engine.HostCheckHistoryRefused, Reason: "it asks for git history",
		})
		return tally, nil
	}})
	args := []string{"-db", dbPath, "-host", "mini", "-project", "widgets"}
	var out bytes.Buffer
	err := runCheckHostCommand(t.Context(), args, &out, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "2 of 3 commands failed") {
		t.Fatalf("a host check with failures = %v, want an error that counts them", err)
	}
	printed := out.String()
	for _, want := range []string{
		"tip tip-sha of acme/widgets main (project widgets)\nrecipe sha256:recipe\n",
		"waiting for a free place on host mini (2 of 2 in use)\n",
		`[1/3] ["make" "lint"]: exit code 0 in 1m30s` + "\n[2/3]",
		`[2/3] ["make" "test"]: exit code 2 in 0s` + "\nthe end of its output:\nearly\n",
		"the last line\n[3/3] ",
		`["make" "log"]: refused (it asks for git history) in 0s`,
		"1 of 3 commands passed on host mini\n",
	} {
		if !strings.Contains(printed, want) {
			t.Errorf("output lacks %q:\n%.2000s", want, printed)
		}
	}
	if len(printed) > 2*checkHostPrintedOutput {
		t.Errorf("printed %d bytes, want only the end of a failed command's output", len(printed))
	}

	tally.Failed = 0
	if err := runCheckHostCommand(t.Context(), args, io.Discard, io.Discard); err != nil {
		t.Fatalf("a host check with no failure = %v, want success", err)
	}
}

func TestInterruptingCheckHostCancelsItInTheDaemon(t *testing.T) {
	t.Parallel()
	canceled := make(chan struct{})
	ctx, interrupt := context.WithCancel(t.Context())
	dbPath := serveCheckHost(t, fakeHostChecker{run: func(
		ctx context.Context, _ daemoncompose.HostCheckRequest, _ daemoncompose.HostCheckReport,
	) (daemoncompose.HostCheckTally, error) {
		interrupt()
		<-ctx.Done()
		close(canceled)
		return daemoncompose.HostCheckTally{}, ctx.Err()
	}})
	err := runCheckHostCommand(ctx, []string{"-db", dbPath, "-host", "daemon"}, io.Discard, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "interrupted") {
		t.Fatalf("an interrupted host check = %v, want an interrupt", err)
	}
	<-canceled
}

func TestCheckHostNeedsADaemonThatExecutes(t *testing.T) {
	t.Parallel()
	args := func(dbPath string) []string { return []string{"-db", dbPath, "-host", "daemon"} }
	err := runCheckHostCommand(t.Context(), args(filepath.Join(t.TempDir(), "freeside.db")), io.Discard, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "no daemon is running") {
		t.Fatalf("check-host with no daemon = %v, want a refusal", err)
	}
	dbPath := filepath.Join(t.TempDir(), "freeside.db")
	seedTemplateStore(t, dbPath)
	h, err := run(t.Context(), nil, config{
		Environment: environmentEphemeral, DBPath: dbPath, ListenAddr: "127.0.0.1:0",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := h.Close(); err != nil {
			t.Error(err)
		}
	})
	err = runCheckHostCommand(t.Context(), args(dbPath), io.Discard, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "no execution driver") {
		t.Fatalf("check-host through an ephemeral daemon = %v, want its no-driver refusal", err)
	}
}

func TestCheckHostWithholdsOutputThatMatchesACredentialWhereverThePrintedEndStarts(t *testing.T) {
	t.Parallel()
	secret := "ghp_" + strings.Repeat("A", 36)
	for _, after := range []int{0, checkHostPrintedOutput - len(secret)/2, 2 * checkHostPrintedOutput} {
		line := hostCheckLine(engine.HostCheckCommand{
			Position: 1, Argv: []string{"make", "test"}, Outcome: engine.HostCheckExited, ExitCode: 1,
			Output: []byte(secret + strings.Repeat(" ", after)),
		}, 1)
		if want := `[1/1] ["make" "test"]: exit code 1 in 0s` +
			"\nits output is withheld: it matches a credential pattern\n"; line != want {
			t.Errorf("with %d bytes after the credential, printed %.200q, want %q", after, line, want)
		}
	}
}
