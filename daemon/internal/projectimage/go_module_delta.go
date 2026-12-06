package projectimage

import (
	"cmp"
	"fmt"
	"maps"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

var (
	goModulePathPattern = regexp.MustCompile(
		`^[a-z0-9-]+(?:\.[a-z0-9-]+)+(?:/[A-Za-z0-9_~-]+(?:\.[A-Za-z0-9_~-]+)*)*$`)
	goModuleVersionPattern = regexp.MustCompile(
		`^v(?:0|[1-9][0-9]*)\.(?:0|[1-9][0-9]*)\.(?:0|[1-9][0-9]*)` +
			`(?:-` + goPrereleaseIdentifier + `(?:\.` + goPrereleaseIdentifier + `)*)?(?:\+incompatible)?$`)
	goSumHashPattern = regexp.MustCompile(`^h1:[A-Za-z0-9+/]{43}=$`)
)

const (
	goPrereleaseIdentifier = `(?:0|[1-9][0-9]*|[0-9]*[A-Za-z-][0-9A-Za-z-]*)`
	goEmptyGoModHash       = "h1:G7mAYYxgmS0lVkHyy2hEOLQCFB0DlQFTMLWggykrydY="
)

var goModVerbs = []string{
	"module", "go", "toolchain", "godebug", "require", "exclude", "replace", "retract", "tool", "ignore",
}

type goModuleVersion struct {
	path, version string
}

func (m goModuleVersion) String() string { return m.path + "@" + m.version }

func compareGoModuleVersions(a, b goModuleVersion) int {
	return cmp.Or(strings.Compare(a.path, b.path), strings.Compare(a.version, b.version))
}

type goSumKey struct {
	module goModuleVersion
	goMod  bool
}

type goModuleManifests struct {
	requires []goModuleVersion
	sums     map[goSumKey]string
}

func readGoModuleManifests(goMod, goSum []byte) (goModuleManifests, error) {
	requires, err := goModuleRequirements(goMod)
	if err != nil {
		return goModuleManifests{}, err
	}
	sums, err := parseGoSum(goSum)
	if err != nil {
		return goModuleManifests{}, err
	}
	return goModuleManifests{requires: requires, sums: sums}, nil
}

func readGoModuleChange(
	read func(commitSHA, name string) ([]byte, error),
	moduleDir string,
	observed domain.ProjectImageBaseInputs,
	baseSHA string,
) (base, head goModuleManifests, refusal *lockfileRefusal, err error) {
	goModPath, goSumPath := path.Join(moduleDir, "go.mod"), path.Join(moduleDir, "go.sum")
	for _, manifest := range []struct{ name, hash string }{
		{goModPath, observed.GoModSHA256}, {goSumPath, observed.GoSumSHA256},
	} {
		if manifest.hash == "" {
			return base, head, refuseLockfile(RebuildRefusalGoDependencyChanged,
				"the candidate holds no %s, which every Go image builds from", manifest.name), nil
		}
	}
	var contents [4][]byte
	for index, file := range []struct{ commitSHA, name string }{
		{observed.CommitSHA, goModPath}, {observed.CommitSHA, goSumPath}, {baseSHA, goModPath}, {baseSHA, goSumPath},
	} {
		if contents[index], err = read(file.commitSHA, file.name); err != nil {
			return base, head, nil, err
		}
	}
	if head, err = readGoModuleManifests(contents[0], contents[1]); err != nil {
		return base, head, refuseLockfile(RebuildRefusalGoDependencyChanged,
			"the candidate's Go module is not one an image serves: %s", quotedLockfileText(err.Error())), nil
	}
	if base, err = readGoModuleManifests(contents[2], contents[3]); err != nil {
		return base, head, refuseLockfile(RebuildRefusalGoDependencyChanged,
			"the base's Go module is not one the gate reads, so the change cannot be bounded: %s",
			quotedLockfileText(err.Error())), nil
	}
	return base, head, nil, nil
}

func parseGoSum(goSum []byte) (map[goSumKey]string, error) {
	sums := map[goSumKey]string{}
	for index, line := range strings.Split(string(goSum), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		malformed := fmt.Errorf("go.sum line %d is not a module path, a version, and an h1 hash", index+1)
		if len(fields) != 3 {
			return nil, malformed
		}
		if fields[2] == goEmptyGoModHash {
			continue
		}
		version, goMod := strings.CutSuffix(fields[1], "/go.mod")
		if !goModulePathPattern.MatchString(fields[0]) || !goModuleVersionPattern.MatchString(version) ||
			!goSumHashPattern.MatchString(fields[2]) {
			return nil, malformed
		}
		key := goSumKey{module: goModuleVersion{path: fields[0], version: version}, goMod: goMod}
		if held, repeated := sums[key]; repeated && held != fields[2] {
			return nil, fmt.Errorf("go.sum line %d pins %s a second time with another hash", index+1, fields[1])
		}
		sums[key] = fields[2]
	}
	return sums, nil
}

func goModuleRequirements(goMod []byte) ([]goModuleVersion, error) {
	if err := checkGoModule(goMod); err != nil {
		return nil, err
	}
	directives, err := goModDirectives(goMod)
	if err != nil {
		return nil, err
	}
	module := func(path, version string) (goModuleVersion, bool) {
		return goModuleVersion{path: path, version: version},
			goModulePathPattern.MatchString(path) && goModuleVersionPattern.MatchString(version)
	}
	var requires []goModuleVersion
	pathReplace := map[string]goModuleVersion{}
	versionReplace := map[goModuleVersion]goModuleVersion{}
	for _, directive := range directives {
		switch directive.verb {
		case "require":
			if len(directive.args) != 2 {
				return nil, fmt.Errorf("go.mod line %d: malformed require directive", directive.line)
			}
			required, ok := module(directive.args[0], directive.args[1])
			if !ok {
				return nil, fmt.Errorf("go.mod line %d: require is not a module path and a canonical version",
					directive.line)
			}
			requires = append(requires, required)
		case "exclude":
			if len(directive.args) != 2 {
				return nil, fmt.Errorf("go.mod line %d: malformed exclude directive", directive.line)
			}
			if _, ok := module(directive.args[0], directive.args[1]); !ok {
				return nil, fmt.Errorf("go.mod line %d: exclude is not a module path and a canonical version",
					directive.line)
			}
		case "retract":
			if !goRetractIsCanonical(directive.args) {
				return nil, fmt.Errorf("go.mod line %d: retract is not a canonical version or interval",
					directive.line)
			}
		case "replace":
			args := directive.args
			arrow := slices.Index(args, "=>")
			if (arrow != 1 && arrow != 2) || len(args) != arrow+3 {
				return nil, fmt.Errorf("go.mod line %d: malformed replace directive", directive.line)
			}
			target, ok := module(args[arrow+1], args[arrow+2])
			if !ok || !goModulePathPattern.MatchString(args[0]) ||
				(arrow == 2 && !goModuleVersionPattern.MatchString(args[1])) {
				return nil, fmt.Errorf("go.mod line %d: replace is not module paths and canonical versions",
					directive.line)
			}
			conflicting := false
			if arrow == 2 {
				old := goModuleVersion{path: args[0], version: args[1]}
				previous, repeated := versionReplace[old]
				conflicting = repeated && previous != target
				versionReplace[old] = target
			} else {
				previous, repeated := pathReplace[args[0]]
				conflicting = repeated && previous != target
				pathReplace[args[0]] = target
			}
			if conflicting {
				return nil, fmt.Errorf("go.mod line %d: conflicting replacements for %s",
					directive.line, quotedLockfileText(strings.Join(args[:arrow], " ")))
			}
		default:
			if !slices.Contains(goModVerbs, directive.verb) {
				return nil, fmt.Errorf("go.mod line %d: unknown directive %s",
					directive.line, quotedLockfileText(directive.verb))
			}
		}
	}
	for index, required := range requires {
		if target, replaced := versionReplace[required]; replaced {
			requires[index] = target
		} else if target, replaced := pathReplace[required.path]; replaced {
			requires[index] = target
		}
	}
	return requires, nil
}

func goRetractIsCanonical(args []string) bool {
	switch len(args) {
	case 1:
		return goModuleVersionPattern.MatchString(args[0])
	case 2:
		low, opened := strings.CutPrefix(args[0], "[")
		low, separated := strings.CutSuffix(low, ",")
		high, closed := strings.CutSuffix(args[1], "]")
		return opened && separated && closed &&
			goModuleVersionPattern.MatchString(low) && goModuleVersionPattern.MatchString(high)
	default:
		return false
	}
}

func evaluateGoModuleDelta(
	base, head goModuleManifests, registries *domain.RegistrySet,
) (LockfileDelta, gateFindings) {
	var findings gateFindings
	requires := slices.SortedFunc(slices.Values(head.requires), compareGoModuleVersions)
	for _, required := range requires {
		if _, pinned := head.sums[goSumKey{module: required, goMod: true}]; !pinned {
			findings.add(refuseLockfile(RebuildRefusalUnpinnedSource,
				"module %s, which go.mod requires, has no go.mod hash in go.sum",
				quotedLockfileText(required.String())))
			break
		}
	}
	held, changed, removed := map[goModuleVersion]bool{}, map[goModuleVersion]bool{}, map[goModuleVersion]bool{}
	for key, hash := range head.sums {
		held[key.module] = true
		if previous, existed := base.sums[key]; !existed || previous != hash {
			changed[key.module] = true
		}
	}
	for key := range base.sums {
		if !held[key.module] {
			removed[key.module] = true
		}
	}
	for _, required := range head.requires {
		if !slices.Contains(base.requires, required) {
			changed[required] = true
		}
	}
	if len(changed) != 0 && registries != nil && !slices.Contains(registries.Hosts, goModuleProxyHost) {
		first := slices.SortedFunc(maps.Keys(changed), compareGoModuleVersions)[0]
		findings.add(refuseLockfile(RebuildRefusalUndeclaredAuthority,
			"module %s resolves from %s, which the project's registry set does not declare",
			quotedLockfileText(first.String()), quotedLockfileText(goModuleProxyHost)))
	}
	if len(findings) != 0 {
		return LockfileDelta{}, findings
	}
	delta := LockfileDelta{Changed: len(changed), Removed: len(removed)}
	if len(changed) != 0 {
		delta.Hosts = []string{goModuleProxyHost}
	}
	return delta, nil
}
