package credential

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/claudeinference"
	"github.com/freeside-ai/freeside/daemon/internal/execfixture"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
)

//nolint:paralleltest // Serial: live calls to the provider; not run in parallel
func TestLiveClaudeHostCredential(t *testing.T) {
	if os.Getenv("FREESIDE_CLAUDE_HOST_LIVE_TEST") != "1" {
		t.Skip("set FREESIDE_CLAUDE_HOST_LIVE_TEST=1, FREESIDE_JUDGMENT_CLI, and FREESIDE_JUDGMENT_CLI_SHA256; calls the provider")
	}
	binary := os.Getenv("FREESIDE_JUDGMENT_CLI")
	cli, err := claudeinference.New(claudeinference.Config{
		Binary: binary, SHA256: os.Getenv("FREESIDE_JUDGMENT_CLI_SHA256"),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Run("invalid token", func(t *testing.T) {
		var random [48]byte
		if _, err := rand.Read(random[:]); err != nil {
			t.Fatal(err)
		}
		token, err := runnerio.NewSetupToken([]byte(runnerio.SetupTokenPrefix + "01-" + hex.EncodeToString(random[:])))
		if err != nil {
			t.Fatal(err)
		}
		err = probeSetupToken(t.Context(), cli, token)
		if !errors.Is(err, ErrSetupTokenRejected) {
			t.Fatalf("invalid setup token = %v, want a rejection", err)
		}
		t.Log(err)
	})
	t.Run("valid token", func(t *testing.T) {
		raw := os.Getenv("CLAUDE_CODE_OAUTH_TOKEN")
		if raw == "" {
			t.Skip("set CLAUDE_CODE_OAUTH_TOKEN to also prove a valid token passes and lists its models")
		}
		token, err := runnerio.NewSetupToken([]byte(raw))
		if err != nil {
			t.Fatal(err)
		}
		if err := probeSetupToken(t.Context(), cli, token); err != nil {
			t.Fatal(err)
		}
		for name, driver := range map[string]*claudeinference.Driver{
			"nonessential traffic off": cli, "nonessential traffic on": nonessentialTrafficCLI(t, binary),
		} {
			report, err := DiscoverClaudeModels(t.Context(), driver, token)
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			for _, model := range report.Models {
				t.Logf("%s: CLI %s lists %s, efforts %v", name, report.CLIBuild, model.ID, model.EffortLevels)
			}
		}
	})
}

func nonessentialTrafficCLI(t *testing.T, binary string) *claudeinference.Driver {
	t.Helper()
	path := filepath.Join(t.TempDir(), "claude")
	script := []byte("#!/bin/sh\nunset CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC\nexec '" +
		strings.ReplaceAll(binary, "'", `'\''`) + "' \"$@\"\n")
	execfixture.Write(t, path, script, 0o700)
	sum := sha256.Sum256(script)
	driver, err := claudeinference.New(claudeinference.Config{Binary: path, SHA256: hex.EncodeToString(sum[:])})
	if err != nil {
		t.Fatal(err)
	}
	return driver
}
