//go:build darwin

package daemoncompose

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/cordon"
)

func TestLookupCordonAccountResolvesTheAccountsOwnDirectories(t *testing.T) {
	t.Parallel()
	account, err := cordon.LookupAccount()
	if err != nil {
		t.Fatal(err)
	}
	for name, dir := range map[string]string{"Home": account.Home, "UserTemp": account.UserTemp, "UserCache": account.UserCache} {
		resolved, err := filepath.EvalSymlinks(dir)
		if err != nil || resolved != dir {
			t.Errorf("%s = %q, want a resolved directory (%q, %v)", name, dir, resolved, err)
		}
	}
	if filepath.Base(account.UserTemp) != "T" || filepath.Base(account.UserCache) != "C" {
		t.Errorf("UserTemp %q and UserCache %q are not confstr's per-user directories", account.UserTemp, account.UserCache)
	}
}

func TestComposeConfiguredCordonNamesTheCordonCheck(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		edit     func(t *testing.T, cfg *cordon.BackendConfig, state string)
		evidence string
	}{
		"missing agent CLI": {
			edit: func(_ *testing.T, cfg *cordon.BackendConfig, _ string) {
				cfg.AgentCLI = filepath.Join(filepath.Dir(cfg.AgentCLI), "missing")
			},
			evidence: "-cordon-agent-cli (cordon.agent_cli)",
		},
		"protected root inside the runs root": {
			edit: func(t *testing.T, cfg *cordon.BackendConfig, state string) {
				runsRoot, err := cordon.RunsRoot(state)
				if err != nil {
					t.Fatal(err)
				}
				runs := filepath.Join(runsRoot, "nested")
				if err := os.MkdirAll(runs, 0o700); err != nil {
					t.Fatal(err)
				}
				cfg.ProtectedRoots = append(cfg.ProtectedRoots, runs)
			},
			evidence: "inside RunsRoot",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cordonCfg, account, state := cordonFixture(t)
			tc.edit(t, &cordonCfg, state)
			_, err := composeCordonForAccount(
				t.Context(), nil, ClaudeDriverConfig{StateDir: state, Cordon: cordonCfg}, account, refusingSeeder{},
			)
			named := namedCompositionFailure(err)
			if named == nil || named.Check != "cordon" || !strings.Contains(named.Evidence, tc.evidence) ||
				!strings.Contains(named.Fix, "freesided settings set -section cordon") {
				t.Fatalf("failure %v, want the cordon check naming %q and the settings fix", err, tc.evidence)
			}
			if !errors.Is(err, named.Err) {
				t.Fatal("the named check drops its cause")
			}
		})
	}
}

func TestLookupCordonAccountIgnoresTmpdir(t *testing.T) {
	replaced, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMPDIR", replaced)
	account, err := cordon.LookupAccount()
	if err != nil {
		t.Fatal(err)
	}
	for name, dir := range map[string]string{"UserTemp": account.UserTemp, "UserCache": account.UserCache} {
		if strings.HasPrefix(dir, replaced) {
			t.Errorf("%s = %q, read from TMPDIR %q", name, dir, replaced)
		}
	}
}
