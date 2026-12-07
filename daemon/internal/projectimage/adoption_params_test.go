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
				t.Context(), "git", repo.dir, image, tip, gatePolicy(t, test.policy), test.adopted, nil)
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

func TestDeriveUpkeepAdoptionCarriesTheTipsSwiftManifestsBesideGoHosts(t *testing.T) {
	t.Parallel()
	edited := testPackageSwift + "// edit\n"
	goChange := map[string]string{
		"daemon/go.mod": testGoMod + "require github.com/google/uuid v1.6.0\n", "daemon/go.sum": testGoSum + uuidSum,
	}
	for _, test := range []struct {
		name      string
		changes   map[string]string
		wantHosts []string
		adoptable bool
	}{
		{"a Swift manifest alone", map[string]string{"app/Package.swift": edited}, []string{}, true},
		{"a Swift manifest and a Go module outside policy", map[string]string{
			"app/Package.swift": edited, "daemon/go.mod": goChange["daemon/go.mod"], "daemon/go.sum": goChange["daemon/go.sum"],
		}, []string{"proxy.golang.org"}, true},
		{"a Swift manifest and a Go input no image serves", map[string]string{
			"app/Package.swift": edited, "daemon/vendor/modules.txt": "x\n",
		}, nil, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			repo := newBaseInputsRepo(t)
			base := repo.commit(goSwiftBaseTree())
			image := domain.ProjectImage{
				CommitSHA: base, RecipeDigest: verify.RecipeDigest([]byte(testRecipe)), Environment: goSwiftTestEnvironment(),
			}
			tip := repo.commit(test.changes)
			adoption, adoptable, err := DeriveUpkeepAdoption(t.Context(), "git", repo.dir, image, tip, gatePolicy(t, ""), nil, nil)
			if err != nil || adoptable != test.adoptable {
				t.Fatalf("DeriveUpkeepAdoption = %+v, %v, %v; want adoptable %v", adoption, adoptable, err, test.adoptable)
			}
			if !adoptable {
				return
			}
			want := domain.SwiftManifestAdoption{
				PackageDir: "app", PackageSwiftSHA256: manifestSHA256([]byte(edited)),
				PackageResolvedSHA256: manifestSHA256([]byte(testPackageResolved)),
			}
			if adoption.SwiftManifests == nil || *adoption.SwiftManifests != want ||
				!slices.Equal(adoption.Hosts, test.wantHosts) || adoption.RecipeDigest != nil {
				t.Fatalf("adoption = %+v, want Swift manifests %+v and hosts %v", adoption, want, test.wantHosts)
			}
		})
	}
}
