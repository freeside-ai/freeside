package projectimage

import (
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/verify"
)

var gateIntegrity = "sha512-" + strings.Repeat("A", 86) + "=="

func gatePinned(version, resolved string, extra ...string) string {
	entry := `{"version":"` + version + `","resolved":"` + resolved + `","integrity":"` + gateIntegrity + `"`
	for _, member := range extra {
		entry += "," + member
	}
	return entry + "}"
}

func gateLock(root string, members ...string) string {
	return `{"lockfileVersion":3,"packages":{"":` + root + "," + strings.Join(members, ",") + `}}`
}

const (
	gateBasePackageJSON = `{"name":"app","dependencies":{"left":"^1.0.0"}}`
	gateHeadPackageJSON = `{"name":"app","dependencies":{"left":"^1.0.0","right":"^2.0.0"}}`
	gateBundledInner    = `"node_modules/left/node_modules/inner":{"version":"1.0.0","inBundle":true}`
)

var (
	gateLeftMember      = `"node_modules/left":` + gatePinned("1.0.0", "https://registry.npmjs.org/left/-/left-1.0.0.tgz")
	gateBasePackageLock = gateLock(gateBasePackageJSON, gateLeftMember)
	gateDeclaredEntry   = gatePinned("2.0.0", "https://registry.npmjs.org/right/-/right-2.0.0.tgz")
)

var (
	gateLeftWithPeer = `"node_modules/left":` + gatePinned("1.0.0",
		"https://registry.npmjs.org/left/-/left-1.0.0.tgz", `"peerDependencies":{"inner":"*"}`)
	gateNestedInner = `"node_modules/left/node_modules/inner":` +
		gatePinned("1.0.0", "https://registry.npmjs.org/inner/-/inner-1.0.0.tgz")
)

func gateDeclaredWith(extra ...string) string {
	return gatePinned("2.0.0", "https://registry.npmjs.org/right/-/right-2.0.0.tgz", extra...)
}

func gateResolvedFrom(resolved string) string {
	return gatePinned("2.0.0", resolved)
}

func gateHeadLock(added string, members ...string) string {
	return gateLock(gateHeadPackageJSON,
		append([]string{gateLeftMember, `"node_modules/right":` + added}, members...)...)
}

func gateRegistrySet(t *testing.T, hosts ...string) *domain.RegistrySet {
	t.Helper()
	set, err := domain.NewRegistrySet(hosts)
	if err != nil {
		t.Fatal(err)
	}
	return &set
}

func firstRefusal(findings gateFindings) *lockfileRefusal {
	if len(findings) == 0 {
		return nil
	}
	return &findings[0]
}

func TestLockfileDeltaAdmitsOnlyPinnedPackagesFromDeclaredHosts(t *testing.T) {
	t.Parallel()
	registries := gateRegistrySet(t, "registry.npmjs.org")
	const overridden = `{"name":"app","overrides":{"left":"1.0.0"},"dependencies":{"left":"^1.0.0"`
	for _, test := range []struct {
		name                                                               string
		basePackageJSON, basePackageLock, headPackageJSON, headPackageLock string
		want                                                               RebuildRefusal
	}{
		{name: "one package from a declared host"},
		{
			name: "entry with registry dependencies and inert metadata",
			headPackageLock: gateHeadLock(gateDeclaredWith(
				`"dependencies":{"left":"^1.0.0 || >=3"}`, `"optionalDependencies":{"left":"latest"}`,
				`"peerDependencies":{"left":"*","absent":"*"}`,
				`"peerDependenciesMeta":{"absent":{"optional":true}}`, `"engines":{"node":">=18"}`,
				`"dev":true`, `"hasInstallScript":true`, `"license":"MIT"`, `"inBundle":false`)),
		},
		{
			name:            "peer nested under its dependent in the base already",
			basePackageLock: gateLock(gateBasePackageJSON, gateLeftWithPeer, gateNestedInner),
			headPackageLock: gateLock(gateHeadPackageJSON, gateLeftWithPeer, gateNestedInner,
				`"node_modules/right":`+gateDeclaredEntry),
		},
		{
			name:            "bundled package that still ships inside its unchanged package",
			basePackageLock: gateLock(gateBasePackageJSON, gateLeftMember, gateBundledInner),
			headPackageLock: gateHeadLock(gateDeclaredEntry, gateBundledInner),
		},
		{
			name:            "overrides the base already holds",
			basePackageJSON: overridden + `}}`,
			headPackageJSON: `{"name":"app","overrides": { "left": "1.0.0" },"dependencies":{"left":"^1.0.0","right":"^2.0.0"}}`,
		},
		{
			name:            "non-registry dependency the base already declares",
			basePackageJSON: `{"name":"app","dependencies":{"left":"github:owner/left#v1"}}`,
			headPackageJSON: `{"name":"app","dependencies":{"left":"github:owner/left#v1","right":"^2.0.0"}}`,
			headPackageLock: gateLock(
				`{"name":"app","dependencies":{"left":"github:owner/left#v1","right":"^2.0.0"}}`,
				gateLeftMember, `"node_modules/right":`+gateDeclaredEntry),
		},

		{
			name:            "undeclared host",
			headPackageLock: gateHeadLock(gateResolvedFrom("https://registry.example.com/right.tgz")),
			want:            RebuildRefusalUndeclaredAuthority,
		},
		{
			name:            "declared host on another port",
			headPackageLock: gateHeadLock(gateResolvedFrom("https://registry.npmjs.org:8443/right.tgz")),
			want:            RebuildRefusalUndeclaredAuthority,
		},
		{
			name:            "declared host in another case",
			headPackageLock: gateHeadLock(gateResolvedFrom("https://Registry.npmjs.org/right.tgz")),
			want:            RebuildRefusalUndeclaredAuthority,
		},
		{
			name:            "declared host as a subdomain label",
			headPackageLock: gateHeadLock(gateResolvedFrom("https://registry.npmjs.org.example.com/right.tgz")),
			want:            RebuildRefusalUndeclaredAuthority,
		},
		{
			name: "existing package repinned to an undeclared host",
			headPackageLock: gateLock(gateHeadPackageJSON,
				`"node_modules/left":`+gatePinned("1.0.0", "https://registry.example.com/left.tgz"),
				`"node_modules/right":`+gateDeclaredEntry),
			want: RebuildRefusalUndeclaredAuthority,
		},
		{
			name:            "declared host before a backslash and an at sign",
			headPackageLock: gateHeadLock(gateResolvedFrom(`https://registry.npmjs.org\\@registry.example.com/right.tgz`)),
			want:            RebuildRefusalUnpinnedSource,
		},
		{
			name:            "userinfo before a declared host",
			headPackageLock: gateHeadLock(gateResolvedFrom("https://user@registry.npmjs.org/right.tgz")),
			want:            RebuildRefusalUnpinnedSource,
		},
		{
			name:            "git source",
			headPackageLock: gateHeadLock(gateResolvedFrom("git+https://registry.npmjs.org/right.git#abc")),
			want:            RebuildRefusalUnpinnedSource,
		},
		{
			name:            "file source",
			headPackageLock: gateHeadLock(gateResolvedFrom("file:../right")),
			want:            RebuildRefusalUnpinnedSource,
		},
		{
			name:            "plain http",
			headPackageLock: gateHeadLock(gateResolvedFrom("http://registry.npmjs.org/right.tgz")),
			want:            RebuildRefusalUnpinnedSource,
		},
		{
			name:            "missing integrity",
			headPackageLock: gateHeadLock(`{"version":"2.0.0","resolved":"https://registry.npmjs.org/right.tgz"}`),
			want:            RebuildRefusalUnpinnedSource,
		},
		{
			name:            "integrity npm does not recognize",
			headPackageLock: gateHeadLock(`{"version":"2.0.0","resolved":"https://registry.npmjs.org/right.tgz","integrity":"x"}`),
			want:            RebuildRefusalUnpinnedSource,
		},
		{
			name:            "sha1 integrity",
			headPackageLock: gateHeadLock(`{"version":"2.0.0","resolved":"https://registry.npmjs.org/right.tgz","integrity":"sha1-2jmj7l5rSw0yVb/vlWAYkK/YBwk="}`),
			want:            RebuildRefusalUnpinnedSource,
		},
		{
			name: "two integrity values",
			headPackageLock: gateHeadLock(`{"version":"2.0.0","resolved":"https://registry.npmjs.org/right.tgz","integrity":"` +
				gateIntegrity + ` sha1-2jmj7l5rSw0yVb/vlWAYkK/YBwk="}`),
			want: RebuildRefusalUnpinnedSource,
		},
		{
			name:            "missing resolved",
			headPackageLock: gateHeadLock(`{"version":"2.0.0","integrity":"` + gateIntegrity + `"}`),
			want:            RebuildRefusalUnpinnedSource,
		},
		{
			name:            "missing version",
			headPackageLock: gateHeadLock(`{"resolved":"https://registry.npmjs.org/right.tgz","integrity":"` + gateIntegrity + `"}`),
			want:            RebuildRefusalUnpinnedSource,
		},
		{
			name:            "version that is a URL",
			headPackageLock: gateHeadLock(gatePinned("https://registry.example.com/right.tgz", "https://registry.npmjs.org/right.tgz")),
			want:            RebuildRefusalUnpinnedSource,
		},
		{
			name:            "version that is a range",
			headPackageLock: gateHeadLock(gatePinned("^2.0.0", "https://registry.npmjs.org/right.tgz")),
			want:            RebuildRefusalUnpinnedSource,
		},
		{
			name:            "link",
			headPackageLock: gateHeadLock(gateDeclaredWith(`"link":true`)),
			want:            RebuildRefusalUnpinnedSource,
		},
		{
			name:            "added bundled package",
			headPackageLock: gateHeadLock(`{"version":"2.0.0","inBundle":true}`),
			want:            RebuildRefusalUnpinnedSource,
		},
		{
			name:            "added bundled package whose version is a URL",
			headPackageLock: gateHeadLock(`{"version":"https://registry.example.com/right.tgz","inBundle":true}`),
			want:            RebuildRefusalUnpinnedSource,
		},
		{
			name:            "added bundled package with a declared pin",
			headPackageLock: gateHeadLock(gateDeclaredWith(`"inBundle":true`)),
			want:            RebuildRefusalUnpinnedSource,
		},
		{
			name:            "bundled package of the base with its version rewritten",
			basePackageLock: gateLock(gateBasePackageJSON, gateLeftMember, gateBundledInner),
			headPackageLock: gateHeadLock(gateDeclaredEntry,
				`"node_modules/left/node_modules/inner":{"version":"https://registry.example.com/inner.tgz","inBundle":true}`),
			want: RebuildRefusalUnpinnedSource,
		},
		{
			name:            "bundled package whose enclosing package changed",
			basePackageLock: gateLock(gateBasePackageJSON, gateLeftMember, gateBundledInner),
			headPackageLock: gateLock(gateHeadPackageJSON,
				`"node_modules/left":`+gatePinned("1.0.1", "https://registry.npmjs.org/left/-/left-1.0.1.tgz"),
				`"node_modules/right":`+gateDeclaredEntry, gateBundledInner),
			want: RebuildRefusalUnpinnedSource,
		},
		{
			name: "bundled package with no enclosing package",
			basePackageLock: gateLock(gateBasePackageJSON, gateLeftMember,
				`"node_modules/inner":{"version":"1.0.0","inBundle":true}`),
			headPackageLock: gateHeadLock(gateDeclaredEntry, `"node_modules/inner":{"version":"1.0.0","inBundle":true}`),
			want:            RebuildRefusalUnpinnedSource,
		},
		{
			name:            "added package with its own shrinkwrap",
			headPackageLock: gateHeadLock(gateDeclaredWith(`"hasShrinkwrap":true`)),
			want:            RebuildRefusalUnpinnedSource,
		},
		{
			name: "existing package newly marked as shrinkwrapped",
			headPackageLock: gateLock(gateHeadPackageJSON,
				`"node_modules/left":`+gatePinned("1.0.0", "https://registry.npmjs.org/left/-/left-1.0.0.tgz", `"hasShrinkwrap":true`),
				`"node_modules/right":`+gateDeclaredEntry),
			want: RebuildRefusalUnpinnedSource,
		},
		{
			name:            "entry fetched under another name",
			headPackageLock: gateHeadLock(gateDeclaredWith(`"name":"other"`)),
			want:            RebuildRefusalUnpinnedSource,
		},
		{
			name:            "entry that bundles dependencies",
			headPackageLock: gateHeadLock(gateDeclaredWith(`"bundleDependencies":["inner"]`)),
			want:            RebuildRefusalUnpinnedSource,
		},
		{
			name:            "field the gate does not know",
			headPackageLock: gateHeadLock(gateDeclaredWith(`"resolvedFrom":"https://registry.example.com/right.tgz"`)),
			want:            RebuildRefusalUnpinnedSource,
		},
		{
			name:            "field that differs from a known one only by case",
			headPackageLock: gateHeadLock(gateDeclaredWith(`"Resolved":"https://registry.example.com/right.tgz"`)),
			want:            RebuildRefusalLockfileInconsistent,
		},
		{
			name:            "entry that depends on a URL",
			headPackageLock: gateHeadLock(gateDeclaredWith(`"dependencies":{"inner":"https://registry.example.com/inner.tgz"}`)),
			want:            RebuildRefusalUnpinnedSource,
		},
		{
			name:            "entry with a peer dependency on a repository",
			headPackageLock: gateHeadLock(gateDeclaredWith(`"peerDependencies":{"inner":"owner/inner"}`)),
			want:            RebuildRefusalUnpinnedSource,
		},
		{
			name:            "entry with an aliased dependency",
			headPackageLock: gateHeadLock(gateDeclaredWith(`"optionalDependencies":{"inner":"npm:other@^1.0.0"}`)),
			want:            RebuildRefusalUnpinnedSource,
		},
		{
			name:            "entry whose dependency name is a source",
			headPackageLock: gateHeadLock(gateDeclaredWith(`"dependencies":{"https://registry.example.com/inner.tgz#":"1"}`)),
			want:            RebuildRefusalUnpinnedSource,
		},
		{
			name:            "entry whose dependencies are not a map",
			headPackageLock: gateHeadLock(gateDeclaredWith(`"dependencies":["inner"]`)),
			want:            RebuildRefusalLockfileInconsistent,
		},
		{
			name:            "dependency with no lock entry",
			headPackageLock: gateHeadLock(gateDeclaredWith(`"dependencies":{"inner":"*"}`)),
			want:            RebuildRefusalLockfileInconsistent,
		},
		{
			name:            "optional dependency with no lock entry",
			headPackageLock: gateHeadLock(gateDeclaredWith(`"optionalDependencies":{"inner":"*"}`)),
			want:            RebuildRefusalLockfileInconsistent,
		},
		{
			name:            "required peer dependency with no lock entry",
			headPackageLock: gateHeadLock(gateDeclaredWith(`"peerDependencies":{"inner":"*"}`)),
			want:            RebuildRefusalLockfileInconsistent,
		},
		{
			name:            "root dependency with no lock entry",
			headPackageJSON: `{"name":"app","dependencies":{"left":"^1.0.0","right":"^2.0.0","ghost":"1"}}`,
			headPackageLock: gateLock(`{"name":"app","dependencies":{"left":"^1.0.0","right":"^2.0.0","ghost":"1"}}`,
				gateLeftMember, `"node_modules/right":`+gateDeclaredEntry),
			want: RebuildRefusalLockfileInconsistent,
		},
		{
			name: "peer dependency nested under its dependent",
			headPackageLock: gateHeadLock(gateDeclaredWith(`"peerDependencies":{"inner":"*"}`),
				`"node_modules/right/node_modules/inner":`+gatePinned("1.0.0", "https://registry.npmjs.org/inner/-/inner-1.0.0.tgz"),
				`"node_modules/inner":`+gatePinned("1.0.0", "https://registry.npmjs.org/inner/-/inner-1.0.0.tgz")),
			want: RebuildRefusalLockfileInconsistent,
		},
		{
			name: "peer nested under an unchanged dependent by the candidate",
			basePackageLock: gateLock(gateBasePackageJSON, gateLeftWithPeer,
				`"node_modules/inner":`+gatePinned("1.0.0", "https://registry.npmjs.org/inner/-/inner-1.0.0.tgz")),
			headPackageLock: gateLock(gateHeadPackageJSON, gateLeftWithPeer, gateNestedInner,
				`"node_modules/inner":`+gatePinned("1.0.0", "https://registry.npmjs.org/inner/-/inner-1.0.0.tgz"),
				`"node_modules/right":`+gateDeclaredEntry),
			want: RebuildRefusalLockfileInconsistent,
		},
		{
			name: "unchanged package whose dependency lost its entry",
			basePackageLock: gateLock(gateBasePackageJSON, gateLeftWithPeer,
				`"node_modules/inner":`+gatePinned("1.0.0", "https://registry.npmjs.org/inner/-/inner-1.0.0.tgz")),
			headPackageLock: gateLock(gateHeadPackageJSON, gateLeftWithPeer, `"node_modules/right":`+gateDeclaredEntry),
			want:            RebuildRefusalLockfileInconsistent,
		},
		{
			name:            "key that is a URL",
			headPackageLock: gateHeadLock(gateDeclaredEntry, `"node_modules/https:registry.example.com#":`+gateDeclaredEntry),
			want:            RebuildRefusalUnpinnedSource,
		},
		{
			name:            "key with a spec after the package name",
			headPackageLock: gateHeadLock(gateDeclaredEntry, `"node_modules/@a/b@..":`+gateDeclaredEntry),
			want:            RebuildRefusalUnpinnedSource,
		},
		{
			name:            "key that leaves node_modules",
			headPackageLock: gateHeadLock(gateDeclaredEntry, `"node_modules/../right":`+gateDeclaredEntry),
			want:            RebuildRefusalUnpinnedSource,
		},
		{
			name:            "key outside node_modules",
			headPackageLock: gateHeadLock(gateDeclaredEntry, `"packages/member":`+gateDeclaredEntry),
			want:            RebuildRefusalUnpinnedSource,
		},
		{
			name:            "repeated package key",
			headPackageLock: gateHeadLock(gateDeclaredEntry, `"node_modules/right":`+gateResolvedFrom("https://registry.example.com/right.tgz")),
			want:            RebuildRefusalLockfileInconsistent,
		},
		{
			name: "package keys only one parser tells apart",
			headPackageLock: gateHeadLock(gateDeclaredEntry,
				`"node_modules/\ud800":`+gateDeclaredEntry, `"node_modules/\ufffd":`+gateDeclaredEntry),
			want: RebuildRefusalLockfileInconsistent,
		},
		{
			name:            "repeated field",
			headPackageLock: gateHeadLock(gateDeclaredWith(`"resolved":"https://registry.example.com/right.tgz"`)),
			want:            RebuildRefusalLockfileInconsistent,
		},
		{
			name:            "null resolved",
			headPackageLock: gateHeadLock(`{"version":"2.0.0","resolved":null,"integrity":"` + gateIntegrity + `"}`),
			want:            RebuildRefusalLockfileInconsistent,
		},
		{
			name:            "lockfile root disagrees with package.json",
			headPackageJSON: `{"dependencies":{"left":"^1.0.0","right":"^3.0.0"}}`,
			want:            RebuildRefusalLockfileInconsistent,
		},
		{
			name:            "dependency declared only in package.json",
			headPackageJSON: `{"dependencies":{"left":"^1.0.0","right":"^2.0.0"},"devDependencies":{"extra":"1"}}`,
			want:            RebuildRefusalLockfileInconsistent,
		},
		{
			name:            "peer dependency declared only in package.json",
			headPackageJSON: `{"dependencies":{"left":"^1.0.0","right":"^2.0.0"},"peerDependencies":{"extra":"1"}}`,
			want:            RebuildRefusalLockfileInconsistent,
		},
		{
			name:            "overrides added",
			headPackageJSON: overridden + `,"right":"^2.0.0"}}`,
			want:            RebuildRefusalUnsupportedInput,
		},
		{
			name:            "overrides changed",
			basePackageJSON: overridden + `}}`,
			headPackageJSON: `{"name":"app","overrides":{"left":"https://registry.example.com/left.tgz"},"dependencies":{"left":"^1.0.0","right":"^2.0.0"}}`,
			want:            RebuildRefusalUnsupportedInput,
		},
		{
			name:            "overrides removed",
			basePackageJSON: overridden + `}}`,
			want:            RebuildRefusalUnsupportedInput,
		},
		{
			name:            "workspaces added",
			headPackageJSON: `{"name":"app","workspaces":["packages/*"],"dependencies":{"left":"^1.0.0","right":"^2.0.0"}}`,
			want:            RebuildRefusalUnsupportedInput,
		},
		{
			name:            "package manager added",
			headPackageJSON: `{"name":"app","packageManager":"npm@https://registry.example.com/npm.tgz","dependencies":{"left":"^1.0.0","right":"^2.0.0"}}`,
			want:            RebuildRefusalUnsupportedInput,
		},
		{
			name:            "lockfile version 1",
			headPackageLock: `{"lockfileVersion":1,"dependencies":{}}`,
			want:            RebuildRefusalLockfileInconsistent,
		},
		{
			name:            "lockfile version as a string",
			headPackageLock: strings.Replace(gateHeadLock(gateDeclaredEntry), `"lockfileVersion":3`, `"lockfileVersion":"3"`, 1),
			want:            RebuildRefusalLockfileInconsistent,
		},
		{
			name:            "lockfile without a root entry",
			headPackageLock: `{"lockfileVersion":3,"packages":{"node_modules/right":` + gateDeclaredEntry + `}}`,
			want:            RebuildRefusalLockfileInconsistent,
		},
		{
			name:            "lockfile that is not JSON",
			headPackageLock: `{"lockfileVersion":3,`,
			want:            RebuildRefusalLockfileInconsistent,
		},
		{
			name:            "lockfile with content after its object",
			headPackageLock: gateHeadLock(gateDeclaredEntry) + `{}`,
			want:            RebuildRefusalLockfileInconsistent,
		},
		{
			name:            "absent head lockfile",
			headPackageLock: "absent",
			want:            RebuildRefusalLockfileInconsistent,
		},
		{
			name:            "unreadable base lockfile",
			basePackageLock: `{"lockfileVersion":1}`,
			want:            RebuildRefusalLockfileInconsistent,
		},
		{
			name:            "absent base package.json",
			basePackageJSON: "absent",
			want:            RebuildRefusalLockfileInconsistent,
		},
		{
			name:            "package.json that is not an object",
			headPackageJSON: `[]`,
			want:            RebuildRefusalLockfileInconsistent,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			pick := func(value, fallback string) []byte {
				switch value {
				case "":
					return []byte(fallback)
				case "absent":
					return nil
				}
				return []byte(value)
			}
			delta, findings := evaluateLockfileDelta(
				pick(test.basePackageJSON, gateBasePackageJSON),
				pick(test.basePackageLock, gateBasePackageLock),
				pick(test.headPackageJSON, gateHeadPackageJSON),
				pick(test.headPackageLock, gateHeadLock(gateDeclaredEntry)),
				registries,
			)
			refusal := firstRefusal(findings)
			if test.want == "" {
				if refusal != nil {
					t.Fatalf("refused under %s: %s", refusal.clause, refusal.detail)
				}
				if delta.Changed != 1 || delta.Removed != 0 {
					t.Fatalf("delta = %+v, want one changed package", delta)
				}
				return
			}
			if refusal == nil {
				t.Fatalf("admitted with delta %+v, want refusal %s", delta, test.want)
			}
			if refusal.clause != test.want || refusal.detail == "" {
				t.Fatalf("refusal = %s (%s), want %s", refusal.clause, refusal.detail, test.want)
			}
		})
	}
}

func TestLockfileDeltaAdmitsOnlyRegistrySpecsInWhatTheCandidateDeclares(t *testing.T) {
	t.Parallel()
	registries := gateRegistrySet(t, "registry.npmjs.org")
	evaluate := func(t *testing.T, field, spec string) *lockfileRefusal {
		t.Helper()
		declared := map[string]map[string]string{"dependencies": {"left": "^1.0.0"}}
		if declared[field] == nil {
			declared[field] = map[string]string{}
		}
		declared[field]["right"] = spec
		manifest, err := json.Marshal(declared)
		if err != nil {
			t.Fatal(err)
		}
		lock := gateLock(string(manifest), gateLeftMember, `"node_modules/right":`+gateDeclaredEntry)
		_, findings := evaluateLockfileDelta(
			[]byte(gateBasePackageJSON), []byte(gateBasePackageLock), manifest, []byte(lock), registries)
		return firstRefusal(findings)
	}
	for _, field := range dependencyFields {
		for _, spec := range []string{"^2.0.0", "2.0.0", "", "*", "latest", ">=2.0.0 <3.0.0", "1.x || 2.x", "~2.0.0-rc.1"} {
			if refusal := evaluate(t, field, spec); refusal != nil {
				t.Errorf("%s %q refused under %s: %s", field, spec, refusal.clause, refusal.detail)
			}
		}
		for _, spec := range []string{
			"https://registry.example.com/right.tgz",
			"http://registry.example.com/right.tgz",
			"git+https://github.com/owner/right.git#abc",
			"git://github.com/owner/right.git",
			"github:owner/right",
			"owner/right",
			"file:../right",
			"./right",
			"../right",
			"/right",
			"~/right",
			"right.tgz",
			"right.tar.gz",
			"right.tar-gz",
			"link:../right",
			"workspace:*",
			"npm:other@^2.0.0",
			"npm:other@https://registry.example.com/right.tgz",
			"2.0.0\n",
		} {
			refusal := evaluate(t, field, spec)
			if refusal == nil || refusal.clause != RebuildRefusalUnpinnedSource {
				t.Errorf("%s %q: refusal = %+v, want %s", field, spec, refusal, RebuildRefusalUnpinnedSource)
			}
		}
	}
}

func TestLockfileDeltaSummarizesTheChange(t *testing.T) {
	t.Parallel()
	head := `{"lockfileVersion":2,"packages":{` +
		`"":{"dependencies":{"right":"^2.0.0"},"optionalDependencies":{"@scope/other":"1"}},` +
		`"node_modules/right":` + gateDeclaredEntry + `,` +
		`"node_modules/@scope/other":` + gatePinned("1.2.3", "https://npm.pkg.github.com/other.tgz") + `}}`
	manifest := `{"dependencies":{"right":"^2.0.0","@scope/other":"1"}}`
	delta, findings := evaluateLockfileDelta(
		[]byte(gateBasePackageJSON), []byte(gateBasePackageLock), []byte(manifest), []byte(head),
		gateRegistrySet(t, "npm.pkg.github.com", "registry.npmjs.org"),
	)
	if refusal := firstRefusal(findings); refusal != nil {
		t.Fatalf("refused under %s: %s", refusal.clause, refusal.detail)
	}
	want := LockfileDelta{Changed: 2, Removed: 1, Hosts: []string{"npm.pkg.github.com", "registry.npmjs.org"}}
	if delta.Changed != want.Changed || delta.Removed != want.Removed || !slices.Equal(delta.Hosts, want.Hosts) {
		t.Fatalf("delta = %+v, want %+v", delta, want)
	}
}

func TestLockfileDeltaRefusesARegistryOnAGitForgeHost(t *testing.T) {
	t.Parallel()
	registries := gateRegistrySet(t, "gitlab.com", "www.github.com")
	for _, resolved := range []string{"https://gitlab.com/owner/right", "https://www.github.com/owner/right.tgz"} {
		_, findings := evaluateLockfileDelta(
			[]byte(gateBasePackageJSON), []byte(gateBasePackageLock), []byte(gateHeadPackageJSON),
			[]byte(gateHeadLock(gateResolvedFrom(resolved))), registries)
		if refusal := firstRefusal(findings); refusal == nil || refusal.clause != RebuildRefusalUnpinnedSource {
			t.Errorf("%s: refusal = %+v, want %s", resolved, refusal, RebuildRefusalUnpinnedSource)
		}
	}
}

func TestLockfileRefusalBoundsCandidateText(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("a", 4096)
	for name, lock := range map[string]string{
		"host":  gateHeadLock(gateResolvedFrom("https://" + long + ".example.com/right.tgz")),
		"key":   gateHeadLock(gateDeclaredEntry, `"node_modules/`+long+`:":`+gateDeclaredEntry),
		"field": gateHeadLock(gateDeclaredWith(`"` + long + `":1`)),
		"spec":  gateHeadLock(gateDeclaredWith(`"dependencies":{"inner":"` + long + `:"}`)),
	} {
		_, findings := evaluateLockfileDelta(
			[]byte(gateBasePackageJSON), []byte(gateBasePackageLock), []byte(gateHeadPackageJSON),
			[]byte(lock), gateRegistrySet(t, "registry.npmjs.org"),
		)
		if len(findings) == 0 {
			t.Fatalf("%s: admitted, want a refusal", name)
		}
		for _, refusal := range findings {
			if len(refusal.detail) > 1000 {
				t.Fatalf("%s: refusal = %+v, want a bounded detail", name, refusal)
			}
		}
	}
}

func gatePolicy(t *testing.T, registrySet string) domain.ResolvedPolicy {
	t.Helper()
	if registrySet == "" {
		return domain.ResolvedPolicy{}
	}
	return domain.ResolvedPolicy{Keys: []domain.PolicyKey{
		{Key: domain.RegistrySetPolicyKey, Value: registrySet},
	}}
}

func TestEvaluateRebuildAppliesEachClauseAtTheExactCommits(t *testing.T) {
	t.Parallel()
	const declared = `["registry.npmjs.org"]`
	repo := newBaseInputsRepo(t)
	base := repo.commit(map[string]string{
		"package.json": gateBasePackageJSON, "package-lock.json": gateBasePackageLock,
		verify.DefaultRecipePath: testRecipe, "src/index.js": "export {};\n",
	})
	image, err := domain.NewProjectImage(domain.ProjectImageInput{
		Repository: "freeasinbird/gh-imgup", RepositoryID: 1278475858,
		CommitSHA: base, RecipeDigest: verify.RecipeDigest([]byte(testRecipe)),
		PreparationCommand: []string{PreparationPath},
		BaseImageRef:       validRequest().BaseImageRef,
		ImageRef:           domain.ImageRef("127.0.0.1:5100/project@" + testImageDigest),
		Environment: &domain.ProjectImageEnvironment{
			PackageJSONSHA256: manifestSHA256([]byte(gateBasePackageJSON)),
			PackageLockSHA256: manifestSHA256([]byte(gateBasePackageLock)),
			PreparationDigest: PreparationDigest(),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	passing := map[string]string{
		"package.json": gateHeadPackageJSON, "package-lock.json": gateHeadLock(gateDeclaredEntry),
	}
	for _, test := range []struct {
		name    string
		changes map[string]string
		policy  string
		legacy  bool
		needed  bool
		want    RebuildRefusal
	}{
		{name: "source-only head", changes: map[string]string{"src/index.js": "export default 1;\n"}, policy: declared},
		{
			name: "image without environment evidence", changes: passing, policy: declared, legacy: true,
		},
		{name: "declared dependency change", changes: passing, policy: declared, needed: true},
		{
			name: "undeclared host", policy: declared, needed: true,
			changes: map[string]string{
				"package.json":      gateHeadPackageJSON,
				"package-lock.json": gateHeadLock(gateResolvedFrom("https://registry.example.com/right.tgz")),
			},
			want: RebuildRefusalUndeclaredAuthority,
		},
		{name: "no registry set", changes: passing, needed: true, want: RebuildRefusalNoRegistrySet},
		{
			name: "malformed registry set", changes: passing, policy: `["Registry.npmjs.org"]`,
			needed: true, want: RebuildRefusalNoRegistrySet,
		},
		{
			name: "recipe changed", policy: declared, needed: true,
			changes: map[string]string{
				"package.json": gateHeadPackageJSON, "package-lock.json": gateHeadLock(gateDeclaredEntry),
				verify.DefaultRecipePath: `{"commands":[["true"]],"capture":"none"}`,
			},
			want: RebuildRefusalRecipeChanged,
		},
		{
			name: "recipe removed", policy: declared, needed: true,
			changes: map[string]string{
				"package.json": gateHeadPackageJSON, "package-lock.json": gateHeadLock(gateDeclaredEntry),
				verify.DefaultRecipePath: "",
			},
			want: RebuildRefusalRecipeChanged,
		},
		{
			name: "npmrc added", policy: declared, needed: true,
			changes: map[string]string{
				"package.json": gateHeadPackageJSON, "package-lock.json": gateHeadLock(gateDeclaredEntry),
				".npmrc": "registry=https://registry.example.com/\n",
			},
			want: RebuildRefusalUnsupportedInput,
		},
		{
			name: "shrinkwrap added", policy: declared, needed: true,
			changes: map[string]string{
				"package.json": gateHeadPackageJSON, "package-lock.json": gateHeadLock(gateDeclaredEntry),
				"npm-shrinkwrap.json": `{}`,
			},
			want: RebuildRefusalUnsupportedInput,
		},
		{
			name: "lockfile removed", policy: declared, needed: true,
			changes: map[string]string{"package.json": gateHeadPackageJSON, "package-lock.json": ""},
			want:    RebuildRefusalLockfileInconsistent,
		},
		{
			name: "package.json changed without its lockfile", policy: declared, needed: true,
			changes: map[string]string{"package.json": gateHeadPackageJSON},
			want:    RebuildRefusalLockfileInconsistent,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			repo.git("checkout", "-q", "--detach", base)
			head := repo.commit(test.changes)
			admitted := image
			if test.legacy {
				admitted.Environment = nil
			}
			decision, err := EvaluateRebuild(
				t.Context(), "git", repo.dir, admitted, base, head, gatePolicy(t, test.policy), nil)
			if err != nil {
				t.Fatalf("EvaluateRebuild: %v", err)
			}
			if decision.Needed != test.needed || decision.Refusal != test.want ||
				decision.Head.CommitSHA != head {
				t.Fatalf("decision = %+v, want needed=%t refusal=%q", decision, test.needed, test.want)
			}
			if (decision.Refusal == "") != (decision.Detail == "") {
				t.Fatalf("decision = %+v: a refusal and its detail travel together", decision)
			}
			if test.needed && test.want == "" &&
				(decision.Delta.Changed != 1 || !slices.Equal(decision.Delta.Hosts, []string{"registry.npmjs.org"})) {
				t.Fatalf("delta = %+v, want one package from registry.npmjs.org", decision.Delta)
			}
		})
	}
}

func TestEvaluateRebuildRefusesAnUnreadableManifest(t *testing.T) {
	t.Parallel()
	repo := newBaseInputsRepo(t)
	base := repo.commit(map[string]string{
		"package.json": gateBasePackageJSON, "package-lock.json": gateBasePackageLock,
	})
	repo.git("rm", "-q", "package-lock.json")
	repo.git("update-index", "--add", "--cacheinfo", "120000,"+
		repo.git("hash-object", "-w", "package.json")+",package-lock.json")
	repo.git("commit", "-q", "-m", "symlink")
	head := repo.git("rev-parse", "HEAD")
	image := domain.ProjectImage{Environment: &domain.ProjectImageEnvironment{
		PackageJSONSHA256: manifestSHA256([]byte(gateBasePackageJSON)),
		PackageLockSHA256: manifestSHA256([]byte(gateBasePackageLock)),
	}}
	decision, err := EvaluateRebuild(
		t.Context(), "git", repo.dir, image, base, head, gatePolicy(t, `["registry.npmjs.org"]`), nil)
	if err != nil {
		t.Fatalf("EvaluateRebuild: %v", err)
	}
	if !decision.Needed || decision.Refusal != RebuildRefusalLockfileInconsistent {
		t.Fatalf("decision = %+v, want a lockfile refusal", decision)
	}
	image.Environment = nil
	decision, err = EvaluateRebuild(
		t.Context(), "git", repo.dir, image, base, head, gatePolicy(t, `["registry.npmjs.org"]`), nil)
	if err != nil || decision.Needed || decision.Head.CommitSHA != head {
		t.Fatalf("decision = %+v, %v; want no gate for an image without environment evidence", decision, err)
	}
}

func TestEvaluateRebuildReturnsACheckoutFaultAsAnError(t *testing.T) {
	t.Parallel()
	repo := newBaseInputsRepo(t)
	base := repo.commit(map[string]string{"package.json": gateBasePackageJSON})
	_, err := EvaluateRebuild(t.Context(), "git", repo.dir, domain.ProjectImage{},
		base, strings.Repeat("0", 40), domain.ResolvedPolicy{}, nil)
	if err == nil {
		t.Fatal("a head the checkout does not hold produced a decision")
	}
}

func TestEvaluateRebuildPinsOnceAcrossBothCommitsAndClosesItsReader(t *testing.T) {
	repo := newBaseInputsRepo(t)
	base := repo.commit(map[string]string{
		"package.json": gateBasePackageJSON, "package-lock.json": gateBasePackageLock,
		verify.DefaultRecipePath: testRecipe,
	})
	head := repo.commit(map[string]string{
		"package.json": gateHeadPackageJSON, "package-lock.json": gateHeadLock(gateDeclaredEntry),
	})
	image := domain.ProjectImage{Environment: &domain.ProjectImageEnvironment{
		PackageJSONSHA256: manifestSHA256([]byte(gateBasePackageJSON)),
		PackageLockSHA256: manifestSHA256([]byte(gateBasePackageLock)),
	}}
	git, check := countedCommitGit(t)
	scratch := t.TempDir()
	t.Setenv("TMPDIR", scratch)
	decision, err := EvaluateRebuild(t.Context(), git, repo.dir, image, base, head, gatePolicy(t, `["registry.npmjs.org"]`), nil)
	if err != nil || !decision.Needed || decision.Refusal != "" || decision.Delta.Changed != 1 {
		t.Fatalf("decision = %+v, %v; want one admitted dependency", decision, err)
	}
	check(2, 1)
	if _, err := EvaluateRebuild(t.Context(), "git", repo.dir, image, base, strings.Repeat("0", 40), domain.ResolvedPolicy{}, nil); !errors.Is(err, verify.ErrGitPlumbing) {
		t.Fatalf("missing commit = %v, want plumbing fault", err)
	}
	entries, err := os.ReadDir(scratch)
	if err != nil || len(entries) != 0 {
		t.Fatalf("scratch after calls = %v, %v", entries, err)
	}
}

func rebuildTestImage(t *testing.T, ref string) domain.ProjectImage {
	t.Helper()
	image, err := domain.NewProjectImage(domain.ProjectImageInput{
		Repository: "freeasinbird/gh-imgup", RepositoryID: 1278475858,
		CommitSHA: testCommit, RecipeDigest: verify.RecipeDigest([]byte(testRecipe)),
		PreparationCommand: []string{PreparationPath},
		BaseImageRef:       validRequest().BaseImageRef,
		ImageRef:           domain.ImageRef(ref),
	})
	if err != nil {
		t.Fatal(err)
	}
	return image
}

func TestRebuildRequestKeepsEverythingTheImageBinds(t *testing.T) {
	t.Parallel()
	const head = "1111111111111111111111111111111111111111"
	inputs := BuildInputs{
		BaseBuildRef: "freeside-agent-claude:local",
		BuildProxy:   "http://192.168.64.1:3128", DNS: []string{"192.168.64.1"},
	}
	for _, test := range []struct {
		name, ref, registry string
		port                int
	}{
		{name: "local registry", ref: "127.0.0.1:5100/freeside-project-x@" + testImageDigest, port: 5100},
		{
			name: "remote registry", ref: "ghcr.io/freeside-ai/freeside-project-x@" + testImageDigest,
			registry: "ghcr.io/freeside-ai",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			image := rebuildTestImage(t, test.ref)
			request, err := RebuildRequest(image, head, "/checkout", []byte(testRecipe), inputs)
			if err != nil {
				t.Fatalf("RebuildRequest: %v", err)
			}
			if request.Repository != image.Repository || request.RepositoryID != image.RepositoryID ||
				request.CommitSHA != head || request.SourceDir != "/checkout" ||
				request.BaseImageRef != image.BaseImageRef ||
				request.Registry != test.registry || request.LocalRegistryPort != test.port ||
				request.ImageName != "freeside-project-x" || request.RefTag != "rebuild-111111111111" ||
				request.BaseBuildRef != inputs.BaseBuildRef || request.BuildProxy != inputs.BuildProxy ||
				!slices.Equal(request.DNS, inputs.DNS) {
				t.Fatalf("request = %+v", request)
			}
			if _, _, _, err := validateRequest(request); err != nil {
				t.Fatalf("derived request is not buildable: %v", err)
			}
		})
	}
}

func TestRebuildRequestRefusesInputsTheImageDoesNotBind(t *testing.T) {
	t.Parallel()
	const head = "1111111111111111111111111111111111111111"
	image := rebuildTestImage(t, "127.0.0.1:5100/freeside-project-x@"+testImageDigest)
	inputs := BuildInputs{BaseBuildRef: "freeside-agent-claude:local"}
	for name, build := range map[string]func() (Request, error){
		"another recipe": func() (Request, error) {
			return RebuildRequest(image, head, "/checkout", []byte(`{"commands":[["true"]],"capture":"none"}`), inputs)
		},
		"abbreviated commit": func() (Request, error) {
			return RebuildRequest(image, head[:12], "/checkout", []byte(testRecipe), inputs)
		},
		"no checkout": func() (Request, error) {
			return RebuildRequest(image, head, "", []byte(testRecipe), inputs)
		},
		"no base build reference": func() (Request, error) {
			return RebuildRequest(image, head, "/checkout", []byte(testRecipe), BuildInputs{})
		},
		"reference without a registry": func() (Request, error) {
			return RebuildRequest(rebuildTestImage(t, "project@"+testImageDigest),
				head, "/checkout", []byte(testRecipe), inputs)
		},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := build(); !errors.Is(err, ErrInvalidRequest) {
				t.Fatalf("error = %v, want ErrInvalidRequest", err)
			}
		})
	}
}

func newGateRepo(t *testing.T) (baseInputsRepo, string, domain.ProjectImage) {
	t.Helper()
	repo := newBaseInputsRepo(t)
	base := repo.commit(map[string]string{
		"package.json": gateBasePackageJSON, "package-lock.json": gateBasePackageLock,
		verify.DefaultRecipePath: testRecipe, "src/index.js": "export {};\n",
	})
	image, err := domain.NewProjectImage(domain.ProjectImageInput{
		Repository: "freeasinbird/gh-imgup", RepositoryID: 1278475858,
		CommitSHA: base, RecipeDigest: verify.RecipeDigest([]byte(testRecipe)),
		PreparationCommand: []string{PreparationPath},
		BaseImageRef:       validRequest().BaseImageRef,
		ImageRef:           domain.ImageRef("127.0.0.1:5100/project@" + testImageDigest),
		Environment: &domain.ProjectImageEnvironment{
			PackageJSONSHA256: manifestSHA256([]byte(gateBasePackageJSON)),
			PackageLockSHA256: manifestSHA256([]byte(gateBasePackageLock)),
			PreparationDigest: PreparationDigest(),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return repo, base, image
}

func findingClauses(findings []domain.ImageUpkeepClauseFinding) []RebuildRefusal {
	clauses := make([]RebuildRefusal, 0, len(findings))
	for _, finding := range findings {
		if finding.Detail == "" {
			return nil
		}
		clauses = append(clauses, finding.Clause)
	}
	return clauses
}

func TestEvaluateRebuildReportsEveryRefusingClause(t *testing.T) {
	t.Parallel()
	const declared = `["registry.npmjs.org"]`
	repo, base, image := newGateRepo(t)
	unpinned := gateHeadLock(gateResolvedFrom("http://registry.npmjs.org/right.tgz"))
	undeclared := gateHeadLock(gateResolvedFrom("https://registry.example.com/right.tgz"))
	for _, test := range []struct {
		name    string
		changes map[string]string
		policy  string
		want    []RebuildRefusal
		class   domain.ImageUpkeepRefusalClass
	}{
		{
			name: "recipe change with an unpinned source", policy: declared,
			changes: map[string]string{
				"package.json": gateHeadPackageJSON, "package-lock.json": unpinned,
				verify.DefaultRecipePath: `{"commands":[["true"]],"capture":"none"}`,
			},
			want:  []RebuildRefusal{RebuildRefusalRecipeChanged, RebuildRefusalUnpinnedSource},
			class: domain.ImageUpkeepRefusalRepair,
		},
		{
			name: "recipe change alone", policy: declared,
			changes: map[string]string{
				"package.json": gateHeadPackageJSON, "package-lock.json": gateHeadLock(gateDeclaredEntry),
				verify.DefaultRecipePath: `{"commands":[["true"]],"capture":"none"}`,
			},
			want:  []RebuildRefusal{RebuildRefusalRecipeChanged},
			class: domain.ImageUpkeepRefusalPolicy,
		},
		{
			name:    "no registry set with an undeclared host",
			changes: map[string]string{"package.json": gateHeadPackageJSON, "package-lock.json": undeclared},
			want:    []RebuildRefusal{RebuildRefusalNoRegistrySet},
			class:   domain.ImageUpkeepRefusalPolicy,
		},
		{
			name:    "no registry set with an inconsistent lockfile",
			changes: map[string]string{"package.json": gateHeadPackageJSON},
			want:    []RebuildRefusal{RebuildRefusalNoRegistrySet, RebuildRefusalLockfileInconsistent},
			class:   domain.ImageUpkeepRefusalRepair,
		},
		{
			name: "undeclared host and an unpinned package", policy: declared,
			changes: map[string]string{
				"package.json": gateHeadPackageJSON,
				"package-lock.json": gateHeadLock(gateResolvedFrom("https://registry.example.com/right.tgz"),
					`"node_modules/other":`+gatePinned("1.0.0", "http://registry.npmjs.org/other.tgz")),
			},
			want:  []RebuildRefusal{RebuildRefusalUnpinnedSource, RebuildRefusalUndeclaredAuthority},
			class: domain.ImageUpkeepRefusalRepair,
		},
		{
			name: "npmrc with a recipe change", policy: declared,
			changes: map[string]string{
				"package.json": gateHeadPackageJSON, "package-lock.json": gateHeadLock(gateDeclaredEntry),
				".npmrc": "registry=https://registry.example.com/\n", verify.DefaultRecipePath: `{"commands":[["true"]],"capture":"none"}`,
			},
			want:  []RebuildRefusal{RebuildRefusalUnsupportedInput, RebuildRefusalRecipeChanged},
			class: domain.ImageUpkeepRefusalUnsupportedNPMInput,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			repo.git("checkout", "-q", "--detach", base)
			head := repo.commit(test.changes)
			decision, err := EvaluateRebuild(
				t.Context(), "git", repo.dir, image, base, head, gatePolicy(t, test.policy), nil)
			if err != nil {
				t.Fatalf("EvaluateRebuild: %v", err)
			}
			if got := findingClauses(decision.Findings); !slices.Equal(got, test.want) {
				t.Fatalf("findings = %+v, want clauses %v", decision.Findings, test.want)
			}
			if decision.Refusal != test.want[0] || decision.Detail != decision.Findings[0].Detail {
				t.Fatalf("decision = %+v, want the first finding as its refusal", decision)
			}
			class, err := ClassifyUpkeepFindings(decision.Findings)
			if err != nil || class != test.class {
				t.Fatalf("class = %q, %v; want %q", class, err, test.class)
			}
		})
	}
}

func TestEvaluateUpkeepMeasuresTheTipFromTheBuildCommit(t *testing.T) {
	t.Parallel()
	const declared = `["registry.npmjs.org"]`
	repo, base, current := newGateRepo(t)
	upgraded := current
	upgradedEnvironment := *current.Environment
	upgradedEnvironment.PreparationDigest = domain.Digest("sha256:" + strings.Repeat("c", 64))
	upgraded.Environment = &upgradedEnvironment
	legacy := current
	legacy.Environment = nil
	for _, test := range []struct {
		name    string
		image   domain.ProjectImage
		changes map[string]string
		policy  string
		want    []RebuildRefusal
		changed int
	}{
		{name: "upgrade at the build commit", image: upgraded},
		{
			name: "upgrade at a source-only tip", image: upgraded,
			changes: map[string]string{"src/index.js": "export default 1;\n"},
		},
		{
			name: "upgrade with no registry set", image: upgraded,
			changes: map[string]string{"src/index.js": "export default 2;\n"},
		},
		{
			name: "dependency change within policy", image: current, policy: declared, changed: 1,
			changes: map[string]string{
				"package.json": gateHeadPackageJSON, "package-lock.json": gateHeadLock(gateDeclaredEntry),
			},
		},
		{
			name: "record without environment at an unchanged tip", image: legacy,
			changes: map[string]string{"src/index.js": "export default 3;\n"},
		},
		{
			name: "record without environment and a dependency change", image: legacy, policy: declared, changed: 1,
			changes: map[string]string{
				"package.json": gateHeadPackageJSON, "package-lock.json": gateHeadLock(gateDeclaredEntry),
			},
		},
		{
			name: "record without environment and an undeclared host", image: legacy, policy: declared,
			changes: map[string]string{
				"package.json":      gateHeadPackageJSON,
				"package-lock.json": gateHeadLock(gateResolvedFrom("https://registry.example.com/right.tgz")),
			},
			want: []RebuildRefusal{RebuildRefusalUndeclaredAuthority},
		},
		{
			name: "recipe change with unchanged manifests", image: upgraded, policy: declared,
			changes: map[string]string{verify.DefaultRecipePath: `{"commands":[["true"]],"capture":"none"}`},
			want:    []RebuildRefusal{RebuildRefusalRecipeChanged},
		},
		{
			name: "npmrc with unchanged manifests", image: upgraded, policy: declared,
			changes: map[string]string{".npmrc": "registry=https://registry.example.com/\n"},
			want:    []RebuildRefusal{RebuildRefusalUnsupportedInput},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			repo.git("checkout", "-q", "--detach", base)
			tip := base
			if test.changes != nil {
				tip = repo.commit(test.changes)
			}
			decision, err := EvaluateUpkeep(t.Context(), "git", repo.dir, test.image, tip, gatePolicy(t, test.policy), nil, nil)
			if err != nil {
				t.Fatalf("EvaluateUpkeep: %v", err)
			}
			if !decision.Needed || decision.Head.CommitSHA != tip {
				t.Fatalf("decision = %+v, want the gate applied at %s", decision, tip)
			}
			if got := findingClauses(decision.Findings); !slices.Equal(got, test.want) && len(got)+len(test.want) != 0 {
				t.Fatalf("findings = %+v, want clauses %v", decision.Findings, test.want)
			}
			if decision.Delta.Changed != test.changed {
				t.Fatalf("delta = %+v, want %d changed", decision.Delta, test.changed)
			}
		})
	}
}

func TestEvaluateUpkeepAdmitsAGoToolchainOnlyDelta(t *testing.T) {
	t.Parallel()
	const goMod = "module example.test/app\n\ngo 1.22\n"
	repo := newBaseInputsRepo(t)
	base := repo.commit(map[string]string{
		"go.mod": goMod, verify.DefaultRecipePath: testRecipe, "main.go": "package main\n",
	})
	image := domain.ProjectImage{
		CommitSHA: base, RecipeDigest: verify.RecipeDigest([]byte(testRecipe)),
		Environment: &domain.ProjectImageEnvironment{
			Toolchain: domain.ProjectToolchainGo, GoModSHA256: manifestSHA256([]byte(goMod)),
			PreparationDigest: domain.Digest("sha256:" + strings.Repeat("c", 64)),
		},
	}
	sourceOnly := repo.commit(map[string]string{"main.go": "package main\n\nfunc main() {}\n"})
	decision, err := EvaluateUpkeep(t.Context(), "git", repo.dir, image, sourceOnly, domain.ResolvedPolicy{}, nil, nil)
	if err != nil || !decision.Needed || len(decision.Findings) != 0 {
		t.Fatalf("decision = %+v, %v; want the toolchain-only delta admitted", decision, err)
	}
	recipe := repo.commit(map[string]string{verify.DefaultRecipePath: `{"commands":[["true"]],"capture":"none"}`})
	decision, err = EvaluateUpkeep(t.Context(), "git", repo.dir, image, recipe, domain.ResolvedPolicy{}, nil, nil)
	if err != nil || !slices.Equal(findingClauses(decision.Findings), []RebuildRefusal{RebuildRefusalRecipeChanged}) {
		t.Fatalf("decision = %+v, %v; want the recipe change refused", decision, err)
	}
	module := repo.commit(map[string]string{
		"go.mod": goMod + "\nrequire example.test/dep v1.0.0\n", "go.sum": strings.SplitAfter(testGoSum, "\n")[0],
	})
	decision, err = EvaluateUpkeep(t.Context(), "git", repo.dir, image, module, gatePolicy(t, `["proxy.golang.org"]`), nil, nil)
	if err != nil || !slices.Equal(findingClauses(decision.Findings),
		[]RebuildRefusal{RebuildRefusalRecipeChanged, RebuildRefusalUnpinnedSource}) {
		t.Fatalf("decision = %+v, %v; want the recipe change and the unpinned module refused", decision, err)
	}
}

func TestRebuildGateAdmitsAnAdoptedHost(t *testing.T) {
	t.Parallel()
	repo, base, image := newGateRepo(t)
	head := repo.commit(map[string]string{
		"package.json": gateHeadPackageJSON,
		"package-lock.json": gateHeadLock(
			gateResolvedFrom("https://registry.example.com/right/-/right-2.0.0.tgz")),
	})
	for _, test := range []struct {
		name    string
		policy  string
		adopted []string
		want    RebuildRefusal
	}{
		{name: "declared only", policy: `["registry.npmjs.org"]`, want: RebuildRefusalUndeclaredAuthority},
		{name: "none declared or adopted", want: RebuildRefusalNoRegistrySet},
		{name: "declared plus adopted", policy: `["registry.npmjs.org"]`, adopted: []string{"registry.example.com"}},
		{name: "adopted only", adopted: []string{"registry.example.com"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			rebuild, err := EvaluateRebuild(
				t.Context(), "git", repo.dir, image, base, head, gatePolicy(t, test.policy), test.adopted)
			if err != nil {
				t.Fatalf("EvaluateRebuild: %v", err)
			}
			upkeep, err := EvaluateUpkeep(t.Context(), "git", repo.dir, image, head, gatePolicy(t, test.policy), test.adopted, nil)
			if err != nil {
				t.Fatalf("EvaluateUpkeep: %v", err)
			}
			for _, decision := range []RebuildDecision{rebuild, upkeep} {
				if !decision.Needed || decision.Refusal != test.want {
					t.Fatalf("decision = %+v, want refusal %q", decision, test.want)
				}
			}
		})
	}
}

func TestAdoptedRecipeRequestBuildsOnlyTheTipsAdoptedRecipe(t *testing.T) {
	t.Parallel()
	repo, _, image := newGateRepo(t)
	adoptedRecipe := testRecipe + "\n"
	adopted := verify.RecipeDigest([]byte(adoptedRecipe))
	tip := repo.commit(map[string]string{verify.DefaultRecipePath: adoptedRecipe})
	inputs := BuildInputs{BaseBuildRef: "freeside-agent-claude:local"}
	request, err := AdoptedRecipeRequest(t.Context(), "git", image, tip, repo.dir, adopted, inputs)
	if err != nil {
		t.Fatalf("AdoptedRecipeRequest: %v", err)
	}
	if string(request.Recipe) != adoptedRecipe || request.CommitSHA != tip || request.RefTag != "adopt-"+tip[:12] {
		t.Fatalf("request = %+v", request)
	}
	if _, err := AdoptedRecipeRequest(
		t.Context(), "git", image, tip, repo.dir, image.RecipeDigest, inputs,
	); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("recipe other than the adopted one: err = %v, want ErrInvalidRequest", err)
	}
	repo.git("rm", "-q", verify.DefaultRecipePath)
	repo.git("commit", "-q", "-m", "drop recipe")
	bare := repo.git("rev-parse", "HEAD")
	if _, err := AdoptedRecipeRequest(
		t.Context(), "git", image, bare, repo.dir, adopted, inputs,
	); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("tip with no recipe: err = %v, want ErrInvalidRequest", err)
	}
}

func TestRebuildRequestRefusesADestinationItsParseCannotReproduce(t *testing.T) {
	t.Parallel()
	image := rebuildTestImage(t, "127.0.0.1:5100/team/freeside-project-x@"+testImageDigest)
	_, err := RebuildRequest(image, "1111111111111111111111111111111111111111", "/checkout", []byte(testRecipe),
		BuildInputs{BaseBuildRef: "freeside-agent-claude:local"})
	if !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("RebuildRequest = %v, want ErrInvalidRequest", err)
	}
}

func TestUpkeepMeasuresARecordWithoutEnvironmentAsNeverCurrent(t *testing.T) {
	t.Parallel()
	repo, base, image := newGateRepo(t)
	image.Environment = nil
	tip := repo.commit(map[string]string{"src/index.js": "export default 4;\n"})
	reader, err := verify.OpenCommitReader(t.Context(), "git", repo.dir)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	commitInputs := newCommitInputs(reader, image.InputLayout())
	measured, err := measuredForUpkeep(t.Context(), commitInputs, image)
	if err != nil {
		t.Fatalf("measuredForUpkeep: %v", err)
	}
	if measured.Environment == nil || measured.Environment.PreparationDigest != "" {
		t.Fatalf("measured environment = %+v, want the build commit's manifests and no preparation digest", measured.Environment)
	}
	inputs, err := observeBaseInputs(t.Context(), commitInputs, tip)
	if err != nil {
		t.Fatal(err)
	}
	err = measured.AdmissibleAt(inputs, PreparationDigest())
	if !errors.Is(err, domain.ErrProjectImageIncompatible) || !strings.Contains(err.Error(), "preparation sources") {
		t.Fatalf("AdmissibleAt(%s) = %v, want the measured record refused as not current", base, err)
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
