package clicontract_test

import (
	"os"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/cordon"
	"github.com/freeside-ai/freeside/daemon/internal/cordon/clicontract"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec/codex"
	"github.com/freeside-ai/freeside/daemon/internal/reviewjournal"
)

func TestInstalledCLIsKeepTheContractLive(t *testing.T) {
	if os.Getenv("FREESIDE_CLI_CONTRACT_LIVE_TEST") == "" {
		t.Skip("set FREESIDE_CLI_CONTRACT_LIVE_TEST=1 to check the installed Claude and Codex CLIs offline, with no credential")
	}
	t.Parallel()
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	for _, vendor := range []domain.AgentVendor{domain.AgentVendorClaude, domain.AgentVendorCodex} {
		t.Run(string(vendor), func(t *testing.T) {
			t.Parallel()
			source, err := cordon.VendorPinSource(vendor, home)
			if err != nil {
				t.Fatal(err)
			}
			installed, err := cordon.FindInstalledBuild(vendor, source)
			if err != nil {
				t.Fatal(err)
			}
			state := t.TempDir()
			kept, err := installed.Retain(state)
			if err != nil {
				t.Fatal(err)
			}
			version, err := kept.Version(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			started := time.Now()
			if err := clicontract.Check(t.Context(), state, clicontract.Subject{
				Vendor: vendor, CLI: kept.Path, Build: kept.Build(), OwnerHome: home,
				Schema: reviewjournal.ReviewFindingsJSONSchema,
				Args: func(l clicontract.Launch) ([]string, error) {
					if vendor == domain.AgentVendorCodex {
						return codex.CordonReviewArgs("gpt-6-codex", "high", l.Checkout, l.Schema)
					}
					return cordon.AgentArgs(l.Instructions, []string{
						"-p", "--output-format", "stream-json", "--verbose", "--dangerously-skip-permissions",
						"--safe-mode", "--session-id", l.Session, "--model", "claude-opus-5-5",
					}), nil
				},
			}); err != nil {
				t.Fatalf("%s %s: %v", vendor, version, err)
			}
			t.Logf("%s %s kept the contract in %s", vendor, version, time.Since(started))
		})
	}
}
