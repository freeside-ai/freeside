package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func deputySettingsFixture(t *testing.T) map[string]any {
	t.Helper()
	image := func(name string) string { return "registry.local/" + name + "@sha256:" + strings.Repeat("a", 64) }
	return map[string]any{
		"version":   deputySettingsVersion,
		"listen":    "127.0.0.1:7340",
		"seed_root": "/rig/seed",
		"images": map[string]any{
			"agent": image("agent"), "exporter": image("exporter"), "review": image("review"),
		},
		"approved_recipe": "sha256:" + strings.Repeat("b", 64),
		"repository": map[string]any{
			"repo": "acme/widgets", "repository_id": 42, "base_ref": "main",
			"base_sha": strings.Repeat("c", 40), "allowed_paths": []string{"src/**"},
			"checkout": "/src/widgets", "project": "project-widgets",
		},
		"prompts": map[string]any{
			"prompt_package": "/prompts/impl.json", "specification_prompt_package": "/prompts/spec.json",
			"remediation_prompt_package": "/prompts/rem.json", "vendor_instructions": "/prompts/CLAUDE.md",
		},
		"agent_tree": map[string]any{
			"checkout": "/src/freeside", "commit": strings.Repeat("d", 40),
			"auth_identity": "claude-1", "review_auth_identity": "codex-1",
			"cost_owner": "owner", "review_cost_owner": "owner", "claude_account": "me@example.test",
			"terms_basis_date": "2026-10-01", "pricing_revision": "2026-10",
			"offer_not_after": "2027-10-01T00:00:00Z", "auth_volume": "claude-auth",
		},
		"review": map[string]any{
			"input_root": "/review", "auth_mode": "subscription", "auth_snapshot": "/review/auth.json",
			"instructions": "/review/AGENTS.md", "model": "gpt-5", "effort": "high",
		},
		"writers": map[string]any{
			"specifier":   map[string]any{"model": "claude-fable", "effort": "high"},
			"implementer": map[string]any{"model": "claude-opus", "effort": "high"},
			"remediator":  map[string]any{"model": "claude-opus", "effort": "high"},
		},
		"judgment": map[string]any{
			"claude_bin": "", "claude_sha256": "", "model": "", "effort": "", "publication_author_prompt": "",
		},
		"prod": map[string]any{ //nolint:gosec // G101 false positive: fixture directory paths, not credentials.
			"app_state_dir": "/prod/daemon", "app_credentials_dir": "/prod/credentials",
			"installed_daemon": "/Applications/Freeside.app/Contents/MacOS/freesided",
		},
		"timeouts":                 map[string]any{"writer_stop": "20m", "writer_stall": "0s"},
		"manual_submission_config": "",
		"memory_budget_mib":        8192,
		"build":                    map[string]any{"proxy": "", "base_build_ref": "", "dns": []string{}},
	}
}

func writeDeputySettings(t *testing.T, settings map[string]any, mode os.FileMode) (string, []byte) {
	t.Helper()
	body, err := json.Marshal(settings)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "settings.json")
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
	return path, body
}

func TestLoadDeputySettingsAcceptsCompleteFile(t *testing.T) {
	t.Parallel()
	path, body := writeDeputySettings(t, deputySettingsFixture(t), 0o600)
	loaded, err := loadDeputySettings(path)
	if err != nil {
		t.Fatal(err)
	}
	if want := domain.Digest(contentaddr.Sum(body)); loaded.Digest != want {
		t.Fatalf("digest %s, want the file bytes' %s", loaded.Digest, want)
	}
	if loaded.Repository.Repo != "acme/widgets" || loaded.stopTime.String() != "20m0s" || loaded.stallFor != 0 {
		t.Fatalf("decoded %+v", loaded)
	}
}

func TestLoadDeputySettingsRefusesNamingTheField(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		edit func(map[string]any)
		want string
	}{
		"missing top-level key": {func(s map[string]any) { delete(s, "listen") }, "listen is required"},
		"missing nested key": {func(s map[string]any) {
			delete(s["agent_tree"].(map[string]any), "commit")
		}, "agent_tree.commit is required"},
		"null value":       {func(s map[string]any) { s["manual_submission_config"] = nil }, "manual_submission_config is required"},
		"unknown key":      {func(s map[string]any) { s["diagnostic_dir"] = "/tmp" }, `unknown object member name "diagnostic_dir"`},
		"no memory budget": {func(s map[string]any) { delete(s, "memory_budget_mib") }, "memory_budget_mib is required"},
		"zero memory budget": {func(s map[string]any) {
			s["memory_budget_mib"] = 0
		}, "memory_budget_mib must be positive"},
		"unknown nested key": {func(s map[string]any) {
			s["review"].(map[string]any)["reasoning"] = "high"
		}, `unknown object member name "reasoning"`},
		"wrong version": {func(s map[string]any) { s["version"] = "freeside-deputy-settings-v0" }, "version"},
		"relative cordon agent CLI": {func(s map[string]any) {
			s["cordon"] = map[string]any{"agent_cli": "claude", "agent_cli_sha256": strings.Repeat("c", 64), "projects": "/p"}
		}, "cordon.agent_cli must be an absolute path"},
		"cordon without projects": {func(s map[string]any) {
			s["cordon"] = map[string]any{"agent_cli": "/c", "agent_cli_sha256": strings.Repeat("c", 64)}
		}, "cordon.projects is required"},
		"relative launcher socket": {func(s map[string]any) {
			s["execution_host_launcher"] = map[string]any{"socket": "launcher.sock"}
		}, "execution_host_launcher.socket must be an absolute path"},
		"retained recipe not a digest": {func(s map[string]any) {
			s["retained_recipes"] = []string{"sha256:short"}
		}, "retained_recipes holds a value that is not a sha256 digest"},
		"retained recipe is the approved recipe": {func(s map[string]any) {
			s["retained_recipes"] = []any{s["approved_recipe"]}
		}, "retained_recipes repeats"},
		"retained recipe twice": {func(s map[string]any) {
			s["retained_recipes"] = []string{"sha256:" + strings.Repeat("e", 64), "sha256:" + strings.Repeat("e", 64)}
		}, "retained_recipes repeats"},
		"tag-only image": {func(s map[string]any) {
			s["images"].(map[string]any)["review"] = "registry.local/review:latest"
		}, "images.review is not a digest-pinned image reference"},
		"tag-only agent base": {func(s map[string]any) {
			s["images"].(map[string]any)["agent_base"] = "registry.local/agent-claude:latest"
		}, "images.agent_base is not a digest-pinned image reference"},
		"empty agent base": {func(s map[string]any) {
			s["images"].(map[string]any)["agent_base"] = ""
		}, "images.agent_base is not a digest-pinned image reference"},
		"relative path": {func(s map[string]any) {
			s["prod"].(map[string]any)["app_state_dir"] = "prod/daemon"
		}, "prod.app_state_dir must be an absolute path"},
		"partial judgment": {func(s map[string]any) {
			s["judgment"].(map[string]any)["model"] = "claude-opus"
		}, "judgment fields must be all empty or all set"},
		"same identity twice": {func(s map[string]any) {
			s["agent_tree"].(map[string]any)["review_auth_identity"] = "claude-1"
		}, "agent_tree.review_auth_identity must differ"},
		"same identity twice with a Codex reviewer": {func(s map[string]any) {
			s["agent_tree"].(map[string]any)["review_harness"] = "codex_cli"
			s["agent_tree"].(map[string]any)["review_auth_identity"] = "claude-1"
		}, "agent_tree.review_auth_identity must differ"},
		"shared Claude reviewer identity with another cost owner": {func(s map[string]any) {
			s["agent_tree"].(map[string]any)["review_harness"] = "claude_code"
			s["agent_tree"].(map[string]any)["review_auth_identity"] = "claude-1"
			s["agent_tree"].(map[string]any)["review_cost_owner"] = "someone-else"
			s["review"].(map[string]any)["auth_mode"] = "setup_token"
		}, "agent_tree.review_cost_owner must equal agent_tree.cost_owner"},
		"bad auth mode": {func(s map[string]any) {
			s["review"].(map[string]any)["auth_mode"] = "oauth"
		}, "review.auth_mode"},
		"unsupported api key": {func(s map[string]any) {
			s["review"].(map[string]any)["auth_mode"] = "api_key"
		}, "review.auth_mode must be subscription; api_key enrollment is not supported yet (#1677)"},
		"subscription with a Claude reviewer": {func(s map[string]any) {
			s["agent_tree"].(map[string]any)["review_harness"] = "claude_code"
		}, "review.auth_mode must be setup_token with agent_tree.review_harness claude_code"},
		"setup token with a Codex reviewer": {func(s map[string]any) {
			s["agent_tree"].(map[string]any)["review_harness"] = "codex_cli"
			s["review"].(map[string]any)["auth_mode"] = "setup_token"
		}, "review.auth_mode must be subscription"},
		"setup token with the harness absent": {func(s map[string]any) {
			s["review"].(map[string]any)["auth_mode"] = "setup_token"
		}, "review.auth_mode must be subscription"},
		"unknown review harness": {func(s map[string]any) {
			s["agent_tree"].(map[string]any)["review_harness"] = "gemini_cli"
		}, `agent_tree.review_harness "gemini_cli" is not codex_cli or claude_code`},
		"antigravity review harness": {func(s map[string]any) {
			s["agent_tree"].(map[string]any)["review_harness"] = "antigravity_cli"
		}, `agent_tree.review_harness "antigravity_cli" is not codex_cli or claude_code`},
		"null review harness": {func(s map[string]any) {
			s["agent_tree"].(map[string]any)["review_harness"] = nil
		}, "agent_tree.review_harness is required"},
		"root vendor instructions": {func(s map[string]any) {
			s["prompts"].(map[string]any)["vendor_instructions"] = "/"
		}, "prompts.vendor_instructions must not be the root directory"},
		"bad duration": {func(s map[string]any) {
			s["timeouts"].(map[string]any)["writer_stop"] = "twenty minutes"
		}, "timeouts.writer_stop"},
		"dns without base": {func(s map[string]any) {
			s["build"].(map[string]any)["dns"] = []string{"1.1.1.1"}
		}, "build.dns requires build.base_build_ref"},
		"empty allowed paths": {func(s map[string]any) {
			s["repository"].(map[string]any)["allowed_paths"] = []string{}
		}, "repository.allowed_paths is empty"},
		"a runner class in place of a mode": {func(s map[string]any) {
			s["repository"].(map[string]any)["execution_mode"] = "fresh_vm_read_only_volume_handoff"
		}, `repository.execution_mode "fresh_vm_read_only_volume_handoff" is not`},
		"unknown execution mode": {func(s map[string]any) {
			s["repository"].(map[string]any)["execution_mode"] = "warded"
		}, `repository.execution_mode "warded" is not`},
		"match-everything paths": {func(s map[string]any) {
			s["repository"].(map[string]any)["allowed_paths"] = []string{"**"}
		}, "repository.allowed_paths must name explicit declared paths"},
		"no specifier model": {func(s map[string]any) {
			s["writers"].(map[string]any)["specifier"].(map[string]any)["model"] = ""
		}, "writers.specifier.model and writers.specifier.effort are required"},
		"no remediator effort": {func(s map[string]any) {
			s["writers"].(map[string]any)["remediator"].(map[string]any)["effort"] = ""
		}, "writers.remediator.model and writers.remediator.effort are required"},
		"no implementer key": {func(s map[string]any) {
			delete(s["writers"].(map[string]any), "implementer")
		}, "writers.implementer is required"},
		"escalated specifier without effort": {func(s map[string]any) {
			s["writers"].(map[string]any)["specifier_escalated"] = map[string]any{"model": "claude-opus"}
		}, "writers.specifier_escalated.effort is required"},
		"escalated specifier with empty model": {func(s map[string]any) {
			s["writers"].(map[string]any)["specifier_escalated"] = map[string]any{"model": "", "effort": "high"}
		}, "writers.specifier_escalated.model and writers.specifier_escalated.effort are required"},
		"null escalated specifier": {func(s map[string]any) {
			s["writers"].(map[string]any)["specifier_escalated"] = nil
		}, "writers.specifier_escalated is required"},
		"escalated specifier equal to the specifier": {func(s map[string]any) {
			s["writers"].(map[string]any)["specifier_escalated"] = map[string]any{"model": "claude-fable", "effort": "high"}
		}, "writers.specifier_escalated equals writers.specifier"},
		"judgment effort alone": {func(s map[string]any) {
			s["judgment"].(map[string]any)["effort"] = "medium"
		}, "judgment fields must be all empty or all set"},
		"second writer without a volume key": {func(s map[string]any) {
			second := secondWriterFixture()
			delete(second, "auth_volume")
			s["agent_tree"].(map[string]any)["second_writer"] = second
		}, "agent_tree.second_writer.auth_volume is required"},
		"second writer with an empty account": {func(s map[string]any) {
			second := secondWriterFixture()
			second["claude_account"] = ""
			s["agent_tree"].(map[string]any)["second_writer"] = second
		}, "agent_tree.second_writer.claude_account is required"},
		"null macos_verification": {func(s map[string]any) {
			s["macos_verification"] = nil
		}, "macos_verification is required"},
		"empty macos_verification": {func(s map[string]any) {
			s["macos_verification"] = map[string]any{}
		}, "macos_verification.root is required"},
		"macos_verification with a relative root": {func(s map[string]any) {
			s["macos_verification"] = macosVerificationWith("root", "Library/Freeside/macverify")
		}, "macos_verification.root must be an absolute path"},
		"macos_verification with an empty root": {func(s map[string]any) {
			s["macos_verification"] = macosVerificationWith("root", "")
		}, "macos_verification.root must be an absolute path"},
		"macos_verification with an unclean root": {func(s map[string]any) {
			s["macos_verification"] = macosVerificationWith("root", "/Library/Freeside/macverify/")
		}, "macos_verification.root must be a clean path"},
		"macos_verification with no slots": {func(s map[string]any) {
			s["macos_verification"] = macosVerificationWith("slots", []string{})
		}, "macos_verification.slots is empty"},
		"macos_verification with an empty slot": {func(s map[string]any) {
			s["macos_verification"] = macosVerificationWith("slots", []string{"fvslot1", ""})
		}, "macos_verification.slots holds an empty name"},
		"macos_verification with a repeated slot": {func(s map[string]any) {
			s["macos_verification"] = macosVerificationWith("slots", []string{"fvslot1", "fvslot2", "fvslot1"})
		}, `macos_verification.slots names "fvslot1" twice`},
		"macos_verification with an empty xcode_build": {func(s map[string]any) {
			s["macos_verification"] = macosVerificationWith("xcode_build", "")
		}, "macos_verification.xcode_build is required"},
		"macos_verification with an empty swift": {func(s map[string]any) {
			s["macos_verification"] = macosVerificationWith("swift", "")
		}, "macos_verification.swift is required"},
		"null second writer": {func(s map[string]any) {
			s["agent_tree"].(map[string]any)["second_writer"] = nil
		}, "agent_tree.second_writer is required"},
		"second writer on the writer identity": {func(s map[string]any) {
			second := secondWriterFixture()
			second["auth_identity"] = "claude-1"
			s["agent_tree"].(map[string]any)["second_writer"] = second
		}, "agent_tree.second_writer.auth_identity must differ from agent_tree.auth_identity"},
		"second writer on the review identity": {func(s map[string]any) {
			second := secondWriterFixture()
			second["auth_identity"] = "codex-1"
			s["agent_tree"].(map[string]any)["second_writer"] = second
		}, "agent_tree.second_writer.auth_identity must differ from agent_tree.review_auth_identity"},
		"second writer on the writer volume": {func(s map[string]any) {
			second := secondWriterFixture()
			second["auth_volume"] = "claude-auth"
			s["agent_tree"].(map[string]any)["second_writer"] = second
		}, "agent_tree.second_writer.auth_volume must differ from agent_tree.auth_volume"},
		"second writer on the writer volume in another case": {func(s map[string]any) {
			second := secondWriterFixture()
			second["auth_volume"] = "Claude-Auth"
			s["agent_tree"].(map[string]any)["second_writer"] = second
		}, "agent_tree.second_writer.auth_volume must differ from agent_tree.auth_volume"},
		"second writer on the writer account": {func(s map[string]any) {
			second := secondWriterFixture()
			second["claude_account"] = "me@example.test"
			s["agent_tree"].(map[string]any)["second_writer"] = second
		}, "agent_tree.second_writer.claude_account must differ from agent_tree.claude_account"},
	}
	for _, key := range []string{"root", "slots", "xcode_build", "swift"} {
		for _, value := range []any{"missing", nil} {
			label := "macos_verification without " + key
			if value == nil {
				label = "macos_verification with a null " + key
			}
			cases[label] = struct {
				edit func(map[string]any)
				want string
			}{
				edit: func(s map[string]any) {
					section := macosVerificationFixture()
					if value == nil {
						section[key] = nil
					} else {
						delete(section, key)
					}
					s["macos_verification"] = section
				},
				want: "macos_verification." + key + " is required",
			}
		}
	}
	for _, field := range []string{
		"seed_root", "repository.checkout",
		"prompts.prompt_package", "prompts.specification_prompt_package", "prompts.remediation_prompt_package",
		"prompts.vendor_instructions", "agent_tree.checkout", "review.input_root", "review.auth_snapshot",
		"review.instructions", "prod.app_state_dir", "prod.app_credentials_dir", "prod.installed_daemon",
		"judgment.claude_bin", "judgment.publication_author_prompt", "manual_submission_config",
	} {
		for _, value := range []string{"relative/path", "/configured/../path", "/configured//path", "/configured/path/"} {
			want := field + " must be a clean path"
			if !filepath.IsAbs(value) {
				want = field + " must be an absolute path"
			}
			cases[field+" "+value] = struct {
				edit func(map[string]any)
				want string
			}{
				edit: func(s map[string]any) {
					if strings.HasPrefix(field, "judgment.") {
						s["judgment"] = map[string]any{
							"claude_bin": "/bin/claude", "claude_sha256": strings.Repeat("a", 64),
							"model": "claude-opus", "effort": "medium", "publication_author_prompt": "/prompts/author.md",
						}
					}
					object, key := s, field
					if group, nested, ok := strings.Cut(field, "."); ok {
						object, key = s[group].(map[string]any), nested
					}
					object[key] = value
				},
				want: want,
			}
		}
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			settings := deputySettingsFixture(t)
			tc.edit(settings)
			path, _ := writeDeputySettings(t, settings, 0o600)
			_, err := loadDeputySettings(path)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error %v, want one naming %q", err, tc.want)
			}
			if strings.Contains(err.Error(), "\n") {
				t.Fatalf("refusal spans lines: %q", err)
			}
		})
	}
}

func TestLoadDeputySettingsRefusesWrongModeAndDuplicateKeys(t *testing.T) {
	t.Parallel()
	path, _ := writeDeputySettings(t, deputySettingsFixture(t), 0o644)
	if _, err := loadDeputySettings(path); err == nil || !strings.Contains(err.Error(), "want 0600") {
		t.Fatalf("0644 file: %v", err)
	}
	duplicate := filepath.Join(t.TempDir(), "settings.json")
	if err := os.WriteFile(duplicate, []byte(`{"version":"a","version":"b"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadDeputySettings(duplicate); err == nil || !strings.Contains(err.Error(), "duplicate") {
		t.Fatalf("duplicate key: %v", err)
	}
	link := filepath.Join(t.TempDir(), "settings.json")
	if err := os.Symlink(path, link); err != nil {
		t.Fatal(err)
	}
	if _, err := loadDeputySettings(link); err == nil || !strings.Contains(err.Error(), "not a regular file") {
		t.Fatalf("symlink: %v", err)
	}
	fifo := filepath.Join(t.TempDir(), "settings.json")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadDeputySettings(fifo); err == nil || !strings.Contains(err.Error(), "not a regular file") {
		t.Fatalf("fifo: %v", err)
	}
}

func macosVerificationFixture() map[string]any {
	return map[string]any{
		"root": "/Library/Freeside/macverify", "slots": []string{"fvslot2", "fvslot1"},
		"xcode_build": "17F42", "swift": "swiftlang-6.1.2.1.2",
	}
}

func macosVerificationWith(key string, value any) map[string]any {
	section := macosVerificationFixture()
	section[key] = value
	return section
}

func TestLoadDeputySettingsKeepsTheMacOSVerificationSection(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		section map[string]any
		want    *domain.MacosVerificationSettings
	}{
		"absent": {nil, nil},
		"present": {macosVerificationFixture(), &domain.MacosVerificationSettings{
			Root: "/Library/Freeside/macverify", Slots: []string{"fvslot2", "fvslot1"},
			XcodeBuild: "17F42", Swift: "swiftlang-6.1.2.1.2",
		}},
		"port base": {macosVerificationWith("port_base", 46000), &domain.MacosVerificationSettings{
			Root: "/Library/Freeside/macverify", Slots: []string{"fvslot2", "fvslot1"},
			XcodeBuild: "17F42", Swift: "swiftlang-6.1.2.1.2", PortBase: 46000,
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			settings := deputySettingsFixture(t)
			if tc.section != nil {
				settings["macos_verification"] = tc.section
			}
			path, body := writeDeputySettings(t, settings, 0o600)
			if tc.section == nil && strings.Contains(string(body), "macos_verification") {
				t.Fatal("the absent case's file names the key")
			}
			loaded, err := loadDeputySettings(path)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(loaded.MacosVerification, tc.want) {
				t.Fatalf("macos_verification = %+v, want %+v", loaded.MacosVerification, tc.want)
			}
		})
	}
}

func secondWriterFixture() map[string]any {
	return map[string]any{
		"auth_identity": "claude-2", "auth_volume": "claude-auth-second",
		"claude_account": "second@example.test", "cost_owner": "owner",
	}
}

func TestDeputyStoreReadsEvidenceUnderARetainedRecipe(t *testing.T) {
	t.Parallel()
	dbPath := filepath.Join(t.TempDir(), "freeside.db")
	earlier := seedRecipeGatedEvidence(t, dbPath)
	listItems := func(retained []domain.Digest) error {
		settings := deputySettingsFixture(t)
		if retained != nil {
			settings["retained_recipes"] = retained
		}
		path, _ := writeDeputySettings(t, settings, 0o600)
		loaded, err := loadDeputySettings(path)
		if err != nil {
			t.Fatal(err)
		}
		if loaded.ApprovedRecipe == earlier {
			t.Fatal("the fixture's approved_recipe must differ from the seeded evidence's recipe")
		}
		config, err := parseAuthAdoptConfig(deputyAdoptArgs(loaded, newDeputyPaths(t.TempDir())), io.Discard, time.Now())
		if err != nil {
			t.Fatalf("auth adopt refuses the deputy's args: %v", err)
		}
		if !maps.Equal(map[domain.Digest]bool(config.ApprovedRecipes), loaded.storeRecipes()) {
			t.Fatalf("auth adopt approves %v, want the store's %v", config.ApprovedRecipes, loaded.storeRecipes())
		}
		ctx := context.Background()
		return withDeputyStore(ctx, dbPath, loaded, func(st *store.Store) error {
			return st.Read(ctx, func(tx *store.ReadTx) error {
				_, err := tx.ListAttentionItems(ctx)
				return err
			})
		})
	}
	if err := listItems(nil); !errors.Is(err, domain.ErrPublishEligibleInconsistent) &&
		!errors.Is(err, domain.ErrUnapprovedRecipe) {
		t.Fatalf("a store approving only approved_recipe read evidence under another recipe: %v", err)
	}
	if err := listItems([]domain.Digest{earlier}); err != nil {
		t.Fatalf("a store retaining the evidence's recipe refused it: %v", err)
	}
}

func deputySettingsFixtureWithEveryOption(t *testing.T) map[string]any {
	t.Helper()
	settings := deputySettingsFixture(t)
	settings["judgment"] = map[string]any{
		"claude_bin": "/bin/claude", "claude_sha256": strings.Repeat("a", 64),
		"model": "claude-opus", "effort": "medium", "publication_author_prompt": "/prompts/author.md",
	}
	settings["manual_submission_config"] = "/config/manual.json"
	settings["build"] = map[string]any{"proxy": "", "base_build_ref": "base:local", "dns": []string{"1.1.1.1"}}
	settings["macos_verification"] = macosVerificationFixture()
	settings["cordon"] = map[string]any{
		"agent_cli": "/opt/claude/bin/claude", "agent_cli_sha256": strings.Repeat("c", 64),
		"projects": "/Users/run/projects", "protected_roots": []string{"/prod"},
	}
	settings["execution_host_launcher"] = map[string]any{"socket": "/var/run/freeside/launcher.sock"}
	settings["images"].(map[string]any)["agent_base"] = deputyAgentBaseFixture
	settings["repository"].(map[string]any)["hand_back_label"] = "needs-rework"
	settings["repository"].(map[string]any)["execution_mode"] = "ward"
	return settings
}

const deputyAgentBaseFixture = "registry.local/agent-claude@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
