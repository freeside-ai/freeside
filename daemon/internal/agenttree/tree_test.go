package agenttree_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/agenttree"
	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/gitenv"
)

const (
	enrollmentID = "openai-chatgpt-a/codex_cli"
	routeName    = "openai_chatgpt_codex"
)

func reviewerNames() domain.AgentSelectionNames {
	return domain.AgentSelectionNames{Enrollment: enrollmentID, Model: "gpt-5.6-sol", Effort: "xhigh"}
}

func digestOf(text string) domain.Digest { return domain.Digest(contentaddr.Sum([]byte(text))) }

func must[T any](value T, err error) T {
	if err != nil {
		panic(err)
	}
	return value
}

func fixtureTree(t *testing.T) agenttree.Tree {
	t.Helper()
	route := domain.RouteFragment{
		EncodingVersion: domain.AgentFragmentEncodingVersion,
		ServiceOperator: "openai", Protocol: "chatgpt_backend",
		InferenceAuthorities: []string{"chatgpt.com"},
		BillingMode:          "subscription", FallbackPolicy: "fail_closed",
		TermsBasisDate: "2026-08-22",
	}
	route.Digest = must(route.ComputeDigest())
	adapter := domain.AdapterFragment{
		EncodingVersion: domain.AgentFragmentEncodingVersion,
		AdapterBuild:    "codex_proto_v1@build-7", HarnessBuild: "codex-cli 0.29.0",
		ClientKind: domain.HarnessClientCodexCLI, Vendor: domain.AgentVendorCodex,
		LaunchCapabilities: domain.NewLaunchCapabilitySet(
			domain.LaunchCapReadTools, domain.LaunchCapInstructionDelivery,
			domain.LaunchCapStructuredOutput, domain.LaunchCapRouteStoreContract,
		),
		SendableEfforts: []domain.EffortLevel{domain.EffortHigh, domain.EffortMax},
	}
	adapter.Digest = must(adapter.ComputeDigest())
	tree := agenttree.Tree{
		Routes:   []agenttree.Route{{Name: routeName, Fragment: route}},
		Adapters: []agenttree.Adapter{{Name: "codex_proto_v1", Fragment: adapter}},
	}
	tree.Lineup = []agenttree.LineupLine{{
		Key: string(domain.RoleReviewer),
		Selection: domain.LineupSelection{
			Names:      reviewerNames(),
			PromptName: "review", PromptDigest: digestOf("prompt"),
		},
	}}
	return tree
}

func TestRenderParseRoundTrip(t *testing.T) {
	tree := fixtureTree(t)
	files := must(agenttree.Render(tree))
	parsed := must(agenttree.Parse(files))
	if !reflect.DeepEqual(parsed, tree) {
		t.Fatalf("Parse(Render(tree)) =\n%+v\nwant\n%+v", parsed, tree)
	}
	again := must(agenttree.Render(parsed))
	if !reflect.DeepEqual(again, files) {
		t.Fatal("rendering the parsed tree changed its bytes")
	}
	if lock := string(files["agents.lock"]); strings.Count(lock, "\n") != 2 ||
		!strings.HasPrefix(lock, "adapter codex_proto_v1 sha256:") ||
		!strings.Contains(lock, "\nroute "+routeName+" sha256:") {
		t.Fatalf("agents.lock =\n%s", lock)
	}
}

func TestParseFailsClosed(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(agenttree.Files)
		want   error
	}{
		{"file outside the layout", func(f agenttree.Files) { f["notes"] = []byte("x\n") }, agenttree.ErrMalformed},
		{"no lineup", func(f agenttree.Files) { delete(f, "lineup") }, agenttree.ErrMalformed},
		{"no lock", func(f agenttree.Files) { delete(f, "agents.lock") }, agenttree.ErrMalformed},
		{"missing fragment the lock names", func(f agenttree.Files) {
			delete(f, "fragments/routes/"+routeName)
		}, agenttree.ErrLockMismatch},
		{"fragment with an unknown field", func(f agenttree.Files) {
			f["fragments/routes/"+routeName] = bytes.Replace(
				f["fragments/routes/"+routeName], []byte("{"), []byte(`{"note":"x",`), 1)
		}, agenttree.ErrMalformed},
		{"fragment whose digest is of other content", func(f agenttree.Files) {
			f["fragments/routes/"+routeName] = bytes.Replace(
				f["fragments/routes/"+routeName], []byte("2026-08-22"), []byte("2026-08-23"), 1)
		}, domain.ErrAgentDigestMismatch},
		{"fragment without a final newline", func(f agenttree.Files) {
			body := f["fragments/routes/"+routeName]
			f["fragments/routes/"+routeName] = body[:len(body)-1]
		}, agenttree.ErrMalformed},
		{"lineup role outside the vocabulary", func(f agenttree.Files) {
			f["lineup"] = bytes.Replace(f["lineup"], []byte("reviewer"), []byte("critic"), 1)
		}, agenttree.ErrMalformed},
		{"lineup line without a prompt", func(f agenttree.Files) {
			f["lineup"] = []byte("reviewer openai-chatgpt-a/codex_cli/gpt-5.6-sol/xhigh\n")
		}, domain.ErrInvalidLineupKey},
		{"lineup line naming an agent", func(f agenttree.Files) {
			f["lineup"] = []byte("reviewer sol-via-codex@" + string(digestOf("a")) + "/review@" + string(digestOf("p")) + "\n")
		}, domain.ErrInvalidLineupKey},
		{"lock missing an entry", func(f agenttree.Files) {
			f["agents.lock"] = f["agents.lock"][bytes.IndexByte(f["agents.lock"], '\n')+1:]
		}, agenttree.ErrLockMismatch},
		{"lock naming another digest", func(f agenttree.Files) {
			lines := strings.SplitAfter(string(f["agents.lock"]), "\n")
			fields := strings.Fields(lines[1])
			lines[1] = fields[0] + " " + fields[1] + " " + string(digestOf("other")) + "\n"
			f["agents.lock"] = []byte(strings.Join(lines, ""))
		}, agenttree.ErrLockMismatch},
		{"oversized file", func(f agenttree.Files) {
			f["lineup"] = bytes.Repeat([]byte("x"), domain.MaxAgentFragmentBytes+1)
		}, agenttree.ErrMalformed},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			files := must(agenttree.Render(fixtureTree(t)))
			tc.mutate(files)
			if _, err := agenttree.Parse(files); !errors.Is(err, tc.want) {
				t.Fatalf("Parse = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestFragmentEditWithoutLockUpdateFails(t *testing.T) {
	tree := fixtureTree(t)
	files := must(agenttree.Render(tree))
	tree.Routes[0].Fragment.TermsBasisDate = "2026-09-01"
	tree.Routes[0].Fragment.Digest = must(tree.Routes[0].Fragment.ComputeDigest())
	edited := must(tree.Routes[0].Fragment.Encode())
	files["fragments/routes/"+routeName] = append(edited, '\n')
	if _, err := agenttree.Parse(files); !errors.Is(err, agenttree.ErrLockMismatch) {
		t.Fatalf("Parse = %v, want %v", err, agenttree.ErrLockMismatch)
	}
}

func TestRouteModelLists(t *testing.T) {
	tree := fixtureTree(t)
	tree.Routes[0].Models = &domain.RouteModelList{
		Mode: domain.ModelListAllow, Models: []string{"gpt-5.6-sol", "gpt-5.6-mini"},
	}
	files := must(agenttree.Render(tree))
	parsed := must(agenttree.Parse(files))
	if got := parsed.RouteModels(routeName); got == nil || !got.Admits("gpt-5.6-mini") || got.Admits("gpt-5.6-luna") {
		t.Fatalf("RouteModels = %+v", got)
	}
	path := "models/" + routeName
	for _, tc := range []struct {
		name, body string
		want       error
	}{
		{"a duplicate id", "deny gpt-5.6-sol\ndeny gpt-5.6-sol\n", domain.ErrInvalidRouteModelList},
		{"an unknown verb", "only gpt-5.6-sol\n", domain.ErrInvalidRouteModelList},
		{"an id a launch reads as an option", "allow -gpt\n", domain.ErrInvalidRouteModelList},
	} {
		t.Run(tc.name, func(t *testing.T) {
			files := must(agenttree.Render(fixtureTree(t)))
			files[path] = []byte(tc.body)
			if _, err := agenttree.Parse(files); !errors.Is(err, tc.want) {
				t.Fatalf("Parse = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestAdapterForLaunch(t *testing.T) {
	tree := fixtureTree(t)
	launch := func(writer bool) domain.LaunchSpec {
		l := domain.LaunchSpec{
			EncodingVersion: domain.LaunchEncodingVersion, Stage: domain.StageNameReview, Writer: writer,
			OutputContract: "review-findings/v3", SessionMode: domain.SessionOneShot,
			AuxiliaryInference: domain.AuxiliaryForbidden,
		}
		l.Digest = must(l.ComputeDigest())
		return l
	}
	review := launch(false)
	got, err := tree.AdapterForLaunch(domain.HarnessClientCodexCLI, review, "high", domain.LaunchCapAuxiliaryInferenceControl)
	if err != nil || got.Digest != tree.Adapters[0].Fragment.Digest {
		t.Fatalf("review launch = %s %v, want the tree's codex adapter", got.AdapterBuild, err)
	}
	if _, err := tree.AdapterForLaunch(domain.HarnessClientCodexCLI, review, "high"); !errors.Is(err, domain.ErrNoAdapterForLaunch) {
		t.Fatalf("review launch, nothing waived = %v, want ErrNoAdapterForLaunch", err)
	}
	if _, err := tree.AdapterForLaunch(
		domain.HarnessClientClaudeCode, review, "high", domain.LaunchCapAuxiliaryInferenceControl,
	); !errors.Is(err, domain.ErrNoAdapterForLaunch) {
		t.Fatalf("a client kind the tree has no adapter for = %v, want ErrNoAdapterForLaunch", err)
	}
	if _, err := tree.AdapterForLaunch(
		domain.HarnessClientCodexCLI, launch(true), "high", domain.LaunchCapAuxiliaryInferenceControl,
	); !errors.Is(err, domain.ErrNoAdapterForLaunch) {
		t.Fatalf("a writer launch on a read-only adapter = %v, want ErrNoAdapterForLaunch", err)
	}
	second := tree.Adapters[0]
	second.Name = "codex_proto_v2"
	second.Fragment.AdapterBuild = "codex_proto_v2@build-1"
	second.Fragment.Digest = must(second.Fragment.ComputeDigest())
	tree.Adapters = append(tree.Adapters, second)
	if _, err := tree.AdapterForLaunch(
		domain.HarnessClientCodexCLI, review, "high", domain.LaunchCapAuxiliaryInferenceControl,
	); !errors.Is(err, domain.ErrAmbiguousAdapterForLaunch) {
		t.Fatalf("two covering codex adapters = %v, want ErrAmbiguousAdapterForLaunch", err)
	}
}

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", append([]string{"-C", dir}, args...)...) //nolint:gosec // G204: test fixture running git over test-owned repos with test-chosen arguments
	cmd.Env = append(gitenv.Scrubbed(),
		"GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_SYSTEM="+os.DevNull,
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com",
		"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func applyAndCommit(t *testing.T, repo string, patch []byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "tree.patch")
	if err := os.WriteFile(path, patch, 0o600); err != nil {
		t.Fatal(err)
	}
	git(t, repo, "apply", "--index", path)
	git(t, repo, "commit", "-q", "--allow-empty", "-m", "tree")
	return git(t, repo, "rev-parse", "HEAD")
}

func newRepo(t *testing.T) string {
	t.Helper()
	repo := t.TempDir()
	git(t, repo, "init", "-q")
	if err := os.MkdirAll(filepath.Join(repo, "policy"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "policy", "README.md"), []byte("# Policy\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	git(t, repo, "add", ".")
	git(t, repo, "commit", "-q", "-m", "init")
	return repo
}

func TestPatchAppliesAndReadsBackAtTheCommit(t *testing.T) {
	ctx := context.Background()
	repo := newRepo(t)
	tree := fixtureTree(t)
	files := must(agenttree.Render(tree))
	commit := applyAndCommit(t, repo, must(agenttree.Patch(nil, files)))

	read := must(agenttree.ReadCommit(ctx, repo, t.TempDir(), commit))
	if !reflect.DeepEqual(read, files) {
		t.Fatalf("ReadCommit = %v, want the rendered files", read)
	}
	if parsed := must(agenttree.Parse(read)); !reflect.DeepEqual(parsed, tree) {
		t.Fatal("tree read at the commit differs from the rendered tree")
	}

	next := tree
	renamed := tree.Adapters[0]
	renamed.Name = "codex_proto_v2"
	next.Adapters = []agenttree.Adapter{renamed}
	next.Routes = []agenttree.Route{tree.Routes[0]}
	next.Routes[0].Models = &domain.RouteModelList{Mode: domain.ModelListDeny, Models: []string{"gpt-5.6-mini"}}
	next.Lineup = []agenttree.LineupLine{tree.Lineup[0]}
	next.Lineup[0].Selection.PromptName = "renamed-review"
	nextFiles := must(agenttree.Render(next))
	second := applyAndCommit(t, repo, must(agenttree.Patch(files, nextFiles)))
	if read := must(agenttree.ReadCommit(ctx, repo, t.TempDir(), second)); !reflect.DeepEqual(read, nextFiles) {
		t.Fatalf("second revision read back differs from its rendered files:\n%q\n%q", read, nextFiles)
	}
	if read := must(agenttree.ReadCommit(ctx, repo, t.TempDir(), commit)); !reflect.DeepEqual(read, files) {
		t.Fatal("first revision changed after a later commit")
	}
	if patch := must(agenttree.Patch(nextFiles, nextFiles)); len(patch) != 0 {
		t.Fatalf("patch between equal revisions = %q", patch)
	}
}

func TestReadCommitRefusals(t *testing.T) {
	ctx := context.Background()
	repo := newRepo(t)
	files := must(agenttree.Render(fixtureTree(t)))
	commit := applyAndCommit(t, repo, must(agenttree.Patch(nil, files)))
	git(t, repo, "tag", "-a", "v1", "-m", "v1")

	for name, source := range map[string]string{
		"branch name":  "HEAD",
		"abbreviation": commit[:12],
		"tag object":   git(t, repo, "rev-parse", "v1"),
		"tree object":  git(t, repo, "rev-parse", commit+"^{tree}"),
		"absent":       strings.Repeat("0", len(commit)),
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := agenttree.ReadCommit(ctx, repo, t.TempDir(), source); !errors.Is(err, agenttree.ErrCommit) {
				t.Fatalf("ReadCommit(%s) = %v, want %v", source, err, agenttree.ErrCommit)
			}
		})
	}

	t.Run("symlink in the tree", func(t *testing.T) {
		if err := os.Symlink("../README.md", filepath.Join(repo, "policy", "fragments", "routes", "linked")); err != nil {
			t.Fatal(err)
		}
		git(t, repo, "add", ".")
		git(t, repo, "commit", "-q", "-m", "link")
		linked := git(t, repo, "rev-parse", "HEAD")
		if _, err := agenttree.ReadCommit(ctx, repo, t.TempDir(), linked); !errors.Is(err, agenttree.ErrMalformed) {
			t.Fatalf("ReadCommit = %v, want %v", err, agenttree.ErrMalformed)
		}
	})
}
