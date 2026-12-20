package main

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/cordon"
	"github.com/freeside-ai/freeside/daemon/internal/daemoncompose"
)

func TestOperatorTerminalRefusesStreamsThatAreNotATerminal(t *testing.T) {
	t.Parallel()
	file, err := os.Create(filepath.Join(t.TempDir(), "not-a-terminal"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = file.Close() }()
	for name, streams := range map[string]struct {
		stdin  io.Reader
		stdout io.Writer
	}{
		"buffers":     {strings.NewReader(""), &bytes.Buffer{}},
		"plain files": {file, file},
	} {
		if _, _, err := operatorTerminal(streams.stdin, streams.stdout, &bytes.Buffer{}); !errors.Is(err, cordon.ErrNoTerminal) {
			t.Errorf("%s: operatorTerminal = %v, want %v", name, err, cordon.ErrNoTerminal)
		}
	}
}

func TestReportAntigravityResultPrintsTheTierOrThatItIsUnread(t *testing.T) {
	t.Parallel()
	for tier, want := range map[string]string{
		"pro": "Antigravity plan tier: pro\n",
		"":    "Antigravity plan tier: could not be read; the sign-in is recorded\n",
	} {
		var stdout, stderr bytes.Buffer
		if err := reportAntigravityResult(&stdout, &stderr, true, daemoncompose.AntigravitySignInResult{Tier: tier}); err != nil {
			t.Fatal(err)
		}
		if stderr.String() != want || !strings.HasPrefix(stdout.String(), "{") {
			t.Errorf("tier %q: stdout = %q, stderr = %q; want stderr %q", tier, stdout.String(), stderr.String(), want)
		}
	}
}

func TestParseAntigravityCallApprovalRefusesARepeatedOrUnknownKind(t *testing.T) {
	t.Parallel()
	for _, value := range []string{"review,review", "writer,writer", "review,shell"} {
		if got, err := parseAntigravityCallApproval(value); err == nil {
			t.Errorf("parse(%q) = %v, want a refusal", value, got)
		}
	}
}
