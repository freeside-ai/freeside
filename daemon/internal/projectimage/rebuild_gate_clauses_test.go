package projectimage

import (
	"reflect"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/verify"
)

func TestRebuildDecisionThatDoesNotApplySetsNothingButItsHead(t *testing.T) {
	t.Parallel()
	const declared = `["registry.npmjs.org"]`
	repo, base, image := newGateRepo(t)
	passing := map[string]string{
		"package.json": gateHeadPackageJSON, "package-lock.json": gateHeadLock(gateDeclaredEntry),
	}
	symlinkedLock := func() string {
		repo.git("checkout", "-q", "--detach", base)
		repo.git("rm", "-q", "package-lock.json")
		repo.git("update-index", "--add", "--cacheinfo", "120000,"+
			repo.git("hash-object", "-w", "package.json")+",package-lock.json")
		repo.git("commit", "-q", "-m", "symlink")
		return repo.git("rev-parse", "HEAD")
	}
	for _, test := range []struct {
		name   string
		head   func() string
		legacy bool
	}{
		{name: "source-only head", head: func() string {
			repo.git("checkout", "-q", "--detach", base)
			return repo.commit(map[string]string{"src/index.js": "export default 1;\n"})
		}},
		{name: "image without environment evidence", legacy: true, head: func() string {
			repo.git("checkout", "-q", "--detach", base)
			return repo.commit(passing)
		}},
		{name: "unreadable manifest on an image without environment evidence", legacy: true, head: symlinkedLock},
	} {
		head := test.head()
		admitted := image
		if test.legacy {
			admitted.Environment = nil
		}
		decision, err := EvaluateRebuild(
			t.Context(), "git", repo.dir, admitted, base, head, gatePolicy(t, declared), nil)
		if err != nil {
			t.Fatalf("%s: EvaluateRebuild: %v", test.name, err)
		}
		if decision.Head.CommitSHA != head || !reflect.DeepEqual(decision, RebuildDecision{Head: decision.Head}) {
			t.Fatalf("%s: decision = %+v, want only the head %s", test.name, decision, head)
		}
	}
}

func TestRebuildGateReportsOneFindingPerClause(t *testing.T) {
	t.Parallel()
	repo, base, image := newGateRepo(t)
	head := repo.commit(map[string]string{
		"package.json": gateHeadPackageJSON,
		"package-lock.json": gateHeadLock(
			gateResolvedFrom("https://registry.example.com/right/-/right-2.0.0.tgz"),
			`"node_modules/right/node_modules/inner":`+
				gatePinned("1.0.0", "https://mirror.example.org/inner/-/inner-1.0.0.tgz")),
	})
	decision, err := EvaluateRebuild(
		t.Context(), "git", repo.dir, image, base, head, gatePolicy(t, `["registry.npmjs.org"]`), nil)
	if err != nil {
		t.Fatalf("EvaluateRebuild: %v", err)
	}
	undeclared := 0
	for _, finding := range decision.Findings {
		if finding.Clause != RebuildRefusalUndeclaredAuthority {
			continue
		}
		undeclared++
		if !strings.Contains(finding.Detail, "example.") {
			t.Fatalf("undeclared-authority detail %q names neither undeclared host", finding.Detail)
		}
	}
	if undeclared != 1 {
		t.Fatalf("findings = %+v, want exactly one undeclared-authority finding for two undeclared hosts",
			decision.Findings)
	}
}

func TestRebuildGateRefusesARecipeNoBuildCanRead(t *testing.T) {
	t.Parallel()
	oversized := `{"commands":[["true"]],"capture":"none","pad":"` +
		strings.Repeat("x", verify.DefaultMaxRecipeBytes) + `"}`
	for _, test := range []struct {
		name string
		head func(repo baseInputsRepo) string
	}{
		{name: "symlinked recipe", head: func(repo baseInputsRepo) string {
			repo.commit(map[string]string{
				"package.json": gateHeadPackageJSON, "package-lock.json": gateHeadLock(gateDeclaredEntry),
			})
			repo.git("rm", "-q", verify.DefaultRecipePath)
			repo.git("update-index", "--add", "--cacheinfo", "120000,"+
				repo.git("hash-object", "-w", "package.json")+","+verify.DefaultRecipePath)
			repo.git("commit", "-q", "-m", "symlink recipe")
			return repo.git("rev-parse", "HEAD")
		}},
		{name: "oversized recipe", head: func(repo baseInputsRepo) string {
			return repo.commit(map[string]string{
				"package.json": gateHeadPackageJSON, "package-lock.json": gateHeadLock(gateDeclaredEntry),
				verify.DefaultRecipePath: oversized,
			})
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			repo, base, image := newGateRepo(t)
			head := test.head(repo)
			decision, err := EvaluateRebuild(
				t.Context(), "git", repo.dir, image, base, head, gatePolicy(t, `["registry.npmjs.org"]`), nil)
			if err != nil {
				t.Fatalf("EvaluateRebuild: %v", err)
			}
			if !decision.Needed || decision.Refusal != RebuildRefusalLockfileInconsistent ||
				decision.Head.CommitSHA != head {
				t.Fatalf("decision = %+v, want a lockfile refusal at %s", decision, head)
			}
		})
	}
}

func TestRebuildGateRefusesAMalformedRegistrySetEvenWithAnAdoptedHost(t *testing.T) {
	t.Parallel()
	repo, base, image := newGateRepo(t)
	head := repo.commit(map[string]string{
		"package.json": gateHeadPackageJSON,
		"package-lock.json": gateHeadLock(
			gateResolvedFrom("https://registry.example.com/right/-/right-2.0.0.tgz")),
	})
	decision, err := EvaluateRebuild(t.Context(), "git", repo.dir, image, base, head,
		gatePolicy(t, `["Registry.npmjs.org"]`), []string{"registry.example.com"})
	if err != nil {
		t.Fatalf("EvaluateRebuild: %v", err)
	}
	if !decision.Needed || decision.Refusal != RebuildRefusalNoRegistrySet {
		t.Fatalf("decision = %+v, want the malformed registry set refused despite the adoption", decision)
	}
}
