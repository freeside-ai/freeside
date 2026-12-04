package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"golang.org/x/term"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/ward"
)

// antigravityTerminalFunc claims the operator's terminal for the Antigravity
// sign-in guest. It returns the streams the guest attaches and a restore
// that puts the terminal back as it found it, whatever mode the runtime
// CLI left it in.
type antigravityTerminalFunc func(stdin io.Reader, stdout, stderr io.Writer) (ward.AntigravityTerminal, func() error, error)

// errAntigravityNeedsTerminal refuses a sign-in without an interactive
// terminal: the operator pastes the authorization code into the guest, and
// the runtime CLI hands the guest the terminal itself.
var errAntigravityNeedsTerminal = errors.New(
	"the Antigravity sign-in needs an interactive terminal on standard input and standard output")

// operatorTerminal is production's antigravityTerminalFunc. The guest gets
// the process's own descriptors, so the code the operator pastes passes from
// the terminal to the runtime CLI and never through Freeside.
func operatorTerminal(stdin io.Reader, stdout, stderr io.Writer) (ward.AntigravityTerminal, func() error, error) {
	in, inOK := stdin.(*os.File)
	out, outOK := stdout.(*os.File)
	if !inOK || !outOK || !term.IsTerminal(int(in.Fd())) || !term.IsTerminal(int(out.Fd())) {
		return ward.AntigravityTerminal{}, nil, errAntigravityNeedsTerminal
	}
	state, err := term.GetState(int(in.Fd()))
	if err != nil {
		return ward.AntigravityTerminal{}, nil, fmt.Errorf("read the terminal's state: %w", err)
	}
	restore := func() error {
		if err := term.Restore(int(in.Fd()), state); err != nil {
			return fmt.Errorf("restore the terminal's state: %w", err)
		}
		return nil
	}
	return ward.AntigravityTerminal{Stdin: in, Stdout: out, Stderr: stderr}, restore, nil
}

// antigravitySignInGuidance is printed before the sign-in guest attaches.
// Whether `agy acp --login` exits on its own after a sign-in is not yet
// proved on a real host (#3954), so the operator is told how to end it.
const antigravitySignInGuidance = "Antigravity sign-in: open the URL the CLI prints, sign in, then paste " +
	"the authorization code or the full URL it lands on. If the CLI keeps waiting after it reports " +
	"the sign-in, press Ctrl-D to end it; Freeside then checks the sign-in itself.\n"

// reportAntigravityResult prints the result as JSON on stdout and the plan
// tier on stderr for the operator, or that it could not be read.
func reportAntigravityResult(stdout, stderr io.Writer, result ward.AntigravityEnrollmentResult) error {
	if err := json.NewEncoder(stdout).Encode(result); err != nil {
		return fmt.Errorf("write enrollment result: %w", err)
	}
	if result.Tier == "" {
		_, _ = fmt.Fprintln(stderr, "Antigravity plan tier: could not be read; the sign-in is recorded")
		return nil
	}
	_, _ = fmt.Fprintf(stderr, "Antigravity plan tier: %s\n", result.Tier)
	return nil
}

// approveCallsUsage is the -approve-calls flag's help, shared by the enroll
// and re-sign-in commands.
const approveCallsUsage = "antigravity_cli: the kinds of call the owner approves this sign-in for " +
	"with no person behind them, comma-separated from review, model_list, usage_reading, and " +
	"proof_launch, or none (required)"

// parseAntigravityCallApproval reads -approve-calls: a comma-separated list
// of call kinds, or none for a sign-in with no approval (#3946). The owner
// answers explicitly, so an empty value refuses rather than defaulting,
// and so does an unknown or repeated kind or none beside a kind.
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
