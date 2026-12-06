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

type antigravityTerminalFunc func(stdin io.Reader, stdout, stderr io.Writer) (ward.AntigravityTerminal, func() error, error)

var errAntigravityNeedsTerminal = errors.New(
	"the Antigravity sign-in needs an interactive terminal on standard input and standard output")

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

const antigravitySignInGuidance = "Antigravity sign-in: open the URL the CLI prints, sign in, then paste " +
	"the authorization code or the full URL it lands on. If the CLI keeps waiting after it reports " +
	"the sign-in, press Ctrl-D to end it; Freeside then checks the sign-in itself.\n"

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

const approveCallsUsage = "antigravity_cli: the kinds of call the owner approves this sign-in for " +
	"with no person behind them, comma-separated from review, model_list, usage_reading, and " +
	"proof_launch, or none (required)"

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
