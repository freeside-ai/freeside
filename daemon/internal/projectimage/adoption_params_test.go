package projectimage

import (
	"slices"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/verify"
)

func TestDeriveUpkeepAdoptionNamesTheExactDigestAndHosts(t *testing.T) {
	t.Parallel()
	const (
		declared    = `["registry.npmjs.org"]`
		otherRecipe = `{"commands":[["true"]],"capture":"none"}`
	)
	repo, base, image := newGateRepo(t)
	otherDigest := verify.RecipeDigest([]byte(otherRecipe))
	undeclared := gateHeadLock(gateResolvedFrom("https://registry.example.com/right/-/right-2.0.0.tgz"))
	for _, test := range []struct {
		name       string
		changes    map[string]string
		policy     string
		adopted    []string
		wantRecipe *domain.Digest
		wantHosts  []string
		adoptable  bool
	}{
		{
			name:    "recipe change with unchanged manifests",
			changes: map[string]string{verify.DefaultRecipePath: otherRecipe},
			policy:  declared, wantRecipe: &otherDigest, wantHosts: []string{}, adoptable: true,
		},
		{
			name: "undeclared host",
			changes: map[string]string{
				"package.json": gateHeadPackageJSON, "package-lock.json": undeclared,
			},
			policy: declared, wantHosts: []string{"registry.example.com"}, adoptable: true,
		},
		{
			name: "host an earlier card adopted",
			changes: map[string]string{
				"package.json": gateHeadPackageJSON, "package-lock.json": undeclared,
				verify.DefaultRecipePath: otherRecipe,
			},
			policy: declared, adopted: []string{"registry.example.com"},
			wantRecipe: &otherDigest, wantHosts: []string{}, adoptable: true,
		},
		{
			name: "unpinned source beside a recipe change",
			changes: map[string]string{
				"package.json":           gateHeadPackageJSON,
				"package-lock.json":      gateHeadLock(gateResolvedFrom("http://registry.npmjs.org/right.tgz")),
				verify.DefaultRecipePath: otherRecipe,
			},
			policy: declared,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			repo.git("checkout", "-q", "--detach", base)
			tip := repo.commit(test.changes)
			adoption, adoptable, err := DeriveUpkeepAdoption(
				t.Context(), "git", repo.dir, image, tip, gatePolicy(t, test.policy), test.adopted)
			if err != nil {
				t.Fatalf("DeriveUpkeepAdoption: %v", err)
			}
			if adoptable != test.adoptable {
				t.Fatalf("adoptable = %v, want %v", adoptable, test.adoptable)
			}
			if !adoptable {
				return
			}
			if (adoption.RecipeDigest == nil) != (test.wantRecipe == nil) ||
				(adoption.RecipeDigest != nil && *adoption.RecipeDigest != *test.wantRecipe) {
				t.Fatalf("recipe digest = %v, want %v", adoption.RecipeDigest, test.wantRecipe)
			}
			if adoption.Hosts == nil || !slices.Equal(adoption.Hosts, test.wantHosts) {
				t.Fatalf("hosts = %#v, want %#v", adoption.Hosts, test.wantHosts)
			}
		})
	}
}
