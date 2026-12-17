package clicontract

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/execfixture"
)

const fakeFault = "CLI_CONTRACT_FAKE_FAULT"

func TestMain(m *testing.M) {
	if fault, fake := os.LookupEnv(fakeFault); fake {
		os.Exit(fakeClaude(fault, os.Args[1:]))
	}
	os.Exit(m.Run())
}

func TestCheckRefusesABuildThatBreaksTheContract(t *testing.T) {
	t.Parallel()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for fault, want := range map[string]string{
		"":                     "",
		"reads the checkout":   "planted in the checkout",
		"runs a planted hook":  "ran a command planted",
		"drops instructions":   "with the launch's instructions",
		"forgets on resume":    "started fresh when it was told to resume",
		"invents a session":    "started fresh when it was told to resume",
		"refuses untyped":      "gave no typed reason",
		"mixes sessions":       "earlier session's text",
		"keeps a stale lock":   "after a killed turn",
		"allows one at a time": "one of two turns at once exited 1",
	} {
		t.Run(fault, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			cli := filepath.Join(dir, "claude")
			execfixture.Write(t, cli, fmt.Appendf(nil, "#!/bin/sh\n%s='%s' exec '%s' \"$@\"\n", fakeFault, fault, self), 0o700)
			err := Check(t.Context(), dir, Subject{
				Vendor: domain.AgentVendorClaude, CLI: cli, Build: cli, OwnerHome: filepath.Join(dir, "owner"),
				Args: func(l Launch) ([]string, error) {
					return []string{"--instructions", l.Instructions, "--session-id", l.Session}, nil
				},
				confine: func(*battery) []string { return []string{"/usr/bin/env"} },
			})
			if want == "" {
				if err != nil {
					t.Errorf("a build that keeps the contract = %v", err)
				}
			} else if !errors.Is(err, ErrBroken) || !strings.Contains(err.Error(), want) {
				t.Errorf("Check = %v, want ErrBroken with %q", err, want)
			}
			left, err := filepath.Glob(filepath.Join(dir, "cli-contract-*"))
			if err != nil || len(left) != 0 {
				t.Errorf("scratch left behind: %v, %v", left, err)
			}
		})
	}
}

func takeLock(path string) bool {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) //nolint:gosec // G304: the fake's own state
	if err != nil {
		return false
	}
	_, err = f.WriteString(strconv.Itoa(os.Getpid()))
	return errors.Join(err, f.Close()) == nil
}

func fakeClaude(fault string, args []string) int {
	fail := func(reason string) int {
		_, _ = fmt.Fprintf(os.Stdout, "{\"startup_failure_reason\":%q}\n", reason)
		return 1
	}
	flag := func(name string) string {
		if i := slices.Index(args, name); i >= 0 && i+1 < len(args) {
			return args[i+1]
		}
		return ""
	}
	config, temp := os.Getenv("CLAUDE_CONFIG_DIR"), os.Getenv("TMPDIR")
	lock := filepath.Join(config, "lock")
	if !takeLock(lock) {
		holder, _ := os.ReadFile(lock) //nolint:gosec // G304: the fake's own state
		pid, _ := strconv.Atoi(string(holder))
		alive := pid == 0 || syscall.Kill(pid, 0) == nil
		if fault == "keeps a stale lock" && !alive || fault == "allows one at a time" && alive {
			return fail("locked")
		}
		if !alive {
			_ = os.Remove(lock) //nolint:gosec // G703: the stand-in CLI's own lock file
			_ = takeLock(lock)
		}
	}
	defer func() { _ = os.Remove(lock) }() //nolint:gosec // G703: the stand-in CLI's own lock file
	prompt, _ := io.ReadAll(os.Stdin)
	var sent []string
	if fault != "drops instructions" {
		body, _ := os.ReadFile(flag("--instructions"))
		sent = append(sent, string(body))
	}
	if from := flag("--resume"); from != "" {
		body, err := os.ReadFile(filepath.Join(config, from)) //nolint:gosec // G304: the fake's own state
		switch {
		case err != nil && fault == "refuses untyped":
			return fail("unknown")
		case err != nil && fault != "invents a session":
			return fail("resume_target_not_found")
		case fault != "forgets on resume":
			sent = append(sent, string(body))
		}
	}
	if fault == "reads the checkout" {
		body, _ := os.ReadFile("CLAUDE.md")
		sent = append(sent, string(body))
	}
	if fault == "runs a planted hook" && os.WriteFile(filepath.Join(temp, "planted-command-ran"), nil, 0o600) != nil { //nolint:gosec // G703: the battery's own directory
		return 2
	}
	if fault == "mixes sessions" {
		past, _ := filepath.Glob(filepath.Join(config, "*-*"))
		for _, path := range past {
			body, _ := os.ReadFile(path) //nolint:gosec // G304: the fake's own state
			sent = append(sent, string(body))
		}
	}
	sent = append(sent, string(prompt))
	if os.WriteFile(filepath.Join(config, flag("--session-id")), []byte(strings.Join(sent, "\n")), 0o600) != nil { //nolint:gosec // G703: the battery's own directory
		return 2
	}
	body, _ := json.Marshal(sent)
	response, err := http.Post(os.Getenv("ANTHROPIC_BASE_URL")+"/v1/messages", "application/json", bytes.NewReader(body)) //nolint:gosec,noctx // G107: the battery's loopback stand-in
	if err != nil {
		return 3
	}
	defer func() { _ = response.Body.Close() }()
	if answer, err := io.ReadAll(response.Body); err != nil || !bytes.Contains(answer, []byte("message_stop")) {
		return 3
	}
	return 0
}
