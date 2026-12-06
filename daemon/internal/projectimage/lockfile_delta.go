package projectimage

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
	"github.com/freeside-ai/freeside/daemon/internal/ward"
)

type RebuildRefusal = domain.RebuildRefusal

const (
	RebuildRefusalUndeclaredAuthority    = domain.RebuildRefusalUndeclaredAuthority
	RebuildRefusalUnpinnedSource         = domain.RebuildRefusalUnpinnedSource
	RebuildRefusalRecipeChanged          = domain.RebuildRefusalRecipeChanged
	RebuildRefusalLockfileInconsistent   = domain.RebuildRefusalLockfileInconsistent
	RebuildRefusalUnsupportedInput       = domain.RebuildRefusalUnsupportedInput
	RebuildRefusalGoDependencyChanged    = domain.RebuildRefusalGoDependencyChanged
	RebuildRefusalSwiftDependencyChanged = domain.RebuildRefusalSwiftDependencyChanged
	RebuildRefusalNoRegistrySet          = domain.RebuildRefusalNoRegistrySet
	RebuildRefusalNotConfigured          = domain.RebuildRefusalNotConfigured
	RebuildRefusalProofFailed            = domain.RebuildRefusalProofFailed
)

var AllRebuildRefusals = domain.AllRebuildRefusals

type LockfileDelta struct {
	Changed int      `json:"changed"`
	Removed int      `json:"removed"`
	Hosts   []string `json:"hosts"`
}

type lockfileRefusal struct {
	clause RebuildRefusal
	detail string
}

func refuseLockfile(clause RebuildRefusal, format string, args ...any) *lockfileRefusal {
	return &lockfileRefusal{clause: clause, detail: fmt.Sprintf(format, args...)}
}

type gateFindings []lockfileRefusal

func (f *gateFindings) add(refusal *lockfileRefusal) {
	if refusal == nil || slices.ContainsFunc(*f, func(held lockfileRefusal) bool {
		return held.clause == refusal.clause
	}) {
		return
	}
	*f = append(*f, *refusal)
}

func quotedLockfileText(text string) string {
	const limit = 200
	if len(text) > limit {
		text = strings.ToValidUTF8(text[:limit], "") + "..."
	}
	return strconv.Quote(text)
}

const (
	packageNamePattern = `[A-Za-z0-9][A-Za-z0-9._-]*`
	scopedNamePattern  = `(?:@` + packageNamePattern + `/)?` + packageNamePattern
)

var (
	lockfileKeyPattern = regexp.MustCompile(
		`^node_modules/` + scopedNamePattern + `(?:/node_modules/` + scopedNamePattern + `)*$`)
	packageNameRegexp   = regexp.MustCompile(`^` + scopedNamePattern + `$`)
	exactVersionPattern = regexp.MustCompile(
		`^[0-9]+\.[0-9]+\.[0-9]+(?:-[0-9A-Za-z.-]+)?(?:\+[0-9A-Za-z.-]+)?$`)
	registrySpecPattern    = regexp.MustCompile(`^[0-9A-Za-z^~<>=|*+ .-]*$`)
	tarballSpecPattern     = regexp.MustCompile(`(?i)[.](?:tgz|tar.gz|tar)$`)
	sha512IntegrityPattern = regexp.MustCompile(`^sha512-[A-Za-z0-9+/]{86}==$`)
)

var dependencyFields = []string{
	"dependencies", "devDependencies", "optionalDependencies", "peerDependencies",
}

var gitForgeHosts = []string{"github.com", "gist.github.com", "gitlab.com", "bitbucket.org", "git.sr.ht"}

var inertEntryFields = []string{
	"dev", "optional", "devOptional", "peer", "hasInstallScript", "deprecated",
	"license", "engines", "os", "cpu", "libc", "bin", "funding", "peerDependenciesMeta",
}

func decodeObject(raw []byte) (map[string]json.RawMessage, error) {
	if !bytes.HasPrefix(bytes.TrimLeft(raw, " \t\r\n"), []byte("{")) {
		return nil, errors.New("is not a JSON object")
	}
	if err := ward.RejectDuplicateJSONKeys(raw); err != nil {
		return nil, errors.New("is not one JSON object with distinct keys")
	}
	var members map[string]json.RawMessage
	if err := strictjson.Decode(raw, &members, strictjson.RejectInvalidUTF8, maxManifestBytes); err != nil {
		return nil, errors.New("is not a JSON object")
	}
	return members, nil
}

func jsonString(raw json.RawMessage) (string, bool) {
	var value string
	if len(raw) == 0 || raw[0] != '"' || json.Unmarshal(raw, &value) != nil {
		return "", false
	}
	return value, true
}

func sameJSON(a, b json.RawMessage) bool {
	if len(a) == 0 || len(b) == 0 {
		return len(a) == len(b)
	}
	var compactA, compactB bytes.Buffer
	if json.Compact(&compactA, a) != nil || json.Compact(&compactB, b) != nil {
		return false
	}
	return bytes.Equal(compactA.Bytes(), compactB.Bytes())
}

func registrySpec(spec string) bool {
	return registrySpecPattern.MatchString(spec) && !strings.HasPrefix(spec, ".") &&
		!tarballSpecPattern.MatchString(spec)
}

func dependencySpecs(pkg map[string]json.RawMessage, field string) (map[string]string, error) {
	raw, present := pkg[field]
	if !present {
		return map[string]string{}, nil
	}
	members, err := decodeObject(raw)
	if err != nil {
		return nil, fmt.Errorf("%s %w", field, err)
	}
	specs := make(map[string]string, len(members))
	for name, value := range members {
		spec, isString := jsonString(value)
		if !isString {
			return nil, fmt.Errorf("%s is not an object of version specs", field)
		}
		specs[name] = spec
	}
	return specs, nil
}

func declaredDependencies(pkg map[string]json.RawMessage) (map[string]map[string]string, error) {
	declared := make(map[string]map[string]string, len(dependencyFields))
	for _, field := range dependencyFields {
		specs, err := dependencySpecs(pkg, field)
		if err != nil {
			return nil, err
		}
		declared[field] = specs
	}
	return declared, nil
}

type parsedLockfile struct {
	root     map[string]json.RawMessage
	packages map[string]json.RawMessage
}

func parseLockfile(content []byte) (parsedLockfile, error) {
	top, err := decodeObject(content)
	if err != nil {
		return parsedLockfile{}, fmt.Errorf("package-lock.json %w", err)
	}
	if version := string(top["lockfileVersion"]); version != "2" && version != "3" {
		return parsedLockfile{}, errors.New("package-lock.json lockfileVersion is not 2 or 3")
	}
	packages, err := decodeObject(top["packages"])
	if err != nil {
		return parsedLockfile{}, fmt.Errorf("package-lock.json packages %w", err)
	}
	rawRoot, hasRoot := packages[""]
	if !hasRoot {
		return parsedLockfile{}, errors.New("package-lock.json has no root package entry")
	}
	root, err := decodeObject(rawRoot)
	if err != nil {
		return parsedLockfile{}, fmt.Errorf("package-lock.json root package %w", err)
	}
	delete(packages, "")
	return parsedLockfile{root: root, packages: packages}, nil
}

func enclosingPackage(key string) (string, bool) {
	cut := strings.LastIndex(key, "/node_modules/")
	if cut < 0 {
		return "", false
	}
	return key[:cut], true
}

func examineChangedPackage(
	key string, raw json.RawMessage, registries *domain.RegistrySet, findings *gateFindings,
) string {
	quotedKey := quotedLockfileText(key)
	if !lockfileKeyPattern.MatchString(key) {
		findings.add(refuseLockfile(RebuildRefusalUnpinnedSource,
			"package %s is not installed under node_modules by a plain package name", quotedKey))
	}
	entry, err := decodeObject(raw)
	if err != nil {
		findings.add(refuseLockfile(RebuildRefusalLockfileInconsistent,
			"package-lock.json package %s %v", quotedKey, err))
		return ""
	}
	var version, resolved, integrity string
	for _, field := range slices.Sorted(maps.Keys(entry)) {
		value := entry[field]
		switch {
		case field == "version" || field == "resolved" || field == "integrity":
			text, isString := jsonString(value)
			if !isString {
				findings.add(refuseLockfile(RebuildRefusalLockfileInconsistent,
					"package-lock.json package %s has a malformed %s", quotedKey, field))
				continue
			}
			switch field {
			case "version":
				version = text
			case "resolved":
				resolved = text
			case "integrity":
				integrity = text
			}
		case field == "link" || field == "inBundle" || field == "hasShrinkwrap" || field == "extraneous":
			if string(value) != "false" {
				findings.add(refuseLockfile(RebuildRefusalUnpinnedSource,
					"package %s is marked %s, so the lockfile does not pin its source", quotedKey, field))
			}
		case slices.Contains(dependencyFields, field):
			specs, err := dependencySpecs(entry, field)
			if err != nil {
				findings.add(refuseLockfile(RebuildRefusalLockfileInconsistent,
					"package-lock.json package %s %v", quotedKey, err))
				continue
			}
			for _, name := range slices.Sorted(maps.Keys(specs)) {
				if !packageNameRegexp.MatchString(name) || !registrySpec(specs[name]) {
					findings.add(refuseLockfile(RebuildRefusalUnpinnedSource,
						"package %s depends on %s as %s, which is not a registry version, range, or tag",
						quotedKey, quotedLockfileText(name), quotedLockfileText(specs[name])))
					break
				}
			}
		case slices.Contains(inertEntryFields, field):
		default:
			findings.add(refuseLockfile(RebuildRefusalUnpinnedSource,
				"package %s carries %s, which the gate does not admit on a changed package",
				quotedKey, quotedLockfileText(field)))
		}
	}
	if !exactVersionPattern.MatchString(version) {
		findings.add(refuseLockfile(RebuildRefusalUnpinnedSource,
			"package %s has version %s, which is not an exact version", quotedKey, quotedLockfileText(version)))
	}
	if resolved == "" || !sha512IntegrityPattern.MatchString(integrity) {
		findings.add(refuseLockfile(RebuildRefusalUnpinnedSource,
			"package %s has no resolved URL or no sha512 integrity value", quotedKey))
	}
	source, err := url.Parse(resolved)
	if err != nil || source.Scheme != "https" || source.Opaque != "" || source.User != nil {
		findings.add(refuseLockfile(RebuildRefusalUnpinnedSource,
			"package %s resolves from %s, which is not an https registry URL",
			quotedKey, quotedLockfileText(resolved)))
		return ""
	}
	if registries != nil && (!slices.Contains(registries.Hosts, source.Host) ||
		!strings.HasPrefix(resolved, "https://"+source.Host+"/")) {
		findings.add(refuseLockfile(RebuildRefusalUndeclaredAuthority,
			"package %s resolves from %s, which the project's registry set does not declare",
			quotedKey, quotedLockfileText(source.Host)))
	}
	if slices.Contains(gitForgeHosts, strings.TrimPrefix(source.Host, "www.")) {
		findings.add(refuseLockfile(RebuildRefusalUnpinnedSource,
			"package %s resolves from %s, where npm reads a URL as a git repository",
			quotedKey, quotedLockfileText(source.Host)))
	}
	return source.Host
}

func optionalPeers(pkg map[string]json.RawMessage) map[string]bool {
	optional := map[string]bool{}
	meta, err := decodeObject(pkg["peerDependenciesMeta"])
	if err != nil {
		return optional
	}
	for name, raw := range meta {
		if flags, err := decodeObject(raw); err == nil && string(flags["optional"]) == "true" {
			optional[name] = true
		}
	}
	return optional
}

func resolveDependency(packages map[string]json.RawMessage, key, name string) (string, bool) {
	for {
		candidate := "node_modules/" + name
		if key != "" {
			candidate = key + "/" + candidate
		}
		if _, held := packages[candidate]; held {
			return candidate, true
		}
		if key == "" {
			return "", false
		}
		key, _ = enclosingPackage(key)
	}
}

func evaluateLockfileDelta(
	basePackageJSON, basePackageLock, headPackageJSON, headPackageLock []byte,
	registries *domain.RegistrySet,
) (LockfileDelta, gateFindings) {
	var findings gateFindings
	inconsistent := func(format string, args ...any) (LockfileDelta, gateFindings) {
		findings.add(refuseLockfile(RebuildRefusalLockfileInconsistent, format, args...))
		return LockfileDelta{}, findings
	}
	head, err := parseLockfile(headPackageLock)
	if err != nil {
		return inconsistent("%v", err)
	}
	base, err := parseLockfile(basePackageLock)
	if err != nil {
		return inconsistent("the base's %v, so the change cannot be bounded", err)
	}
	manifest, err := decodeObject(headPackageJSON)
	if err != nil {
		return inconsistent("package.json %v", err)
	}
	baseManifest, err := decodeObject(basePackageJSON)
	if err != nil {
		return inconsistent("the base's package.json %v, so the change cannot be bounded", err)
	}
	for _, field := range []string{"overrides", "workspaces", "packageManager"} {
		if !sameJSON(manifest[field], baseManifest[field]) {
			findings.add(refuseLockfile(RebuildRefusalUnsupportedInput,
				"the candidate changes package.json %s", field))
		}
	}
	declared, err := declaredDependencies(manifest)
	if err != nil {
		return inconsistent("package.json %v", err)
	}
	baseDeclared, err := declaredDependencies(baseManifest)
	if err != nil {
		return inconsistent("the base's package.json %v, so the change cannot be bounded", err)
	}
	locked, err := declaredDependencies(head.root)
	if err != nil {
		return inconsistent("package-lock.json root %v", err)
	}
	for _, field := range dependencyFields {
		for _, name := range slices.Sorted(maps.Keys(declared[field])) {
			spec := declared[field][name]
			if previous, existed := baseDeclared[field][name]; existed && previous == spec {
				continue
			}
			if !packageNameRegexp.MatchString(name) || !registrySpec(spec) {
				findings.add(refuseLockfile(RebuildRefusalUnpinnedSource,
					"package.json declares %s as %s, which is not a registry version, range, or tag",
					quotedLockfileText(name), quotedLockfileText(spec)))
			}
		}
	}
	for _, side := range []map[string]map[string]string{declared, locked} {
		maps.Copy(side["dependencies"], side["optionalDependencies"])
		delete(side, "optionalDependencies")
	}
	for _, field := range slices.Sorted(maps.Keys(declared)) {
		if !maps.Equal(declared[field], locked[field]) {
			findings.add(refuseLockfile(RebuildRefusalLockfileInconsistent,
				"package-lock.json was not generated from this package.json: their %s differ", field))
			break
		}
	}

	var delta LockfileDelta
	unchanged := func(key string) bool {
		previous, existed := base.packages[key]
		current, kept := head.packages[key]
		return existed && kept && sameJSON(previous, current)
	}
	for key := range base.packages {
		if _, kept := head.packages[key]; !kept {
			delta.Removed++
		}
	}
	hosts := map[string]bool{}
	for _, key := range slices.Sorted(maps.Keys(head.packages)) {
		if !unchanged(key) {
			delta.Changed++
			if host := examineChangedPackage(key, head.packages[key], registries, &findings); host != "" {
				hosts[host] = true
			}
			continue
		}
		entry, err := decodeObject(head.packages[key])
		if err != nil {
			findings.add(refuseLockfile(RebuildRefusalLockfileInconsistent,
				"package-lock.json package %s %v", quotedLockfileText(key), err))
			continue
		}
		if _, sourced := entry["resolved"]; sourced || string(entry["inBundle"]) != "true" {
			continue
		}
		if enclosing, nested := enclosingPackage(key); !nested || !unchanged(enclosing) {
			findings.add(refuseLockfile(RebuildRefusalUnpinnedSource,
				"bundled package %s no longer ships inside an unchanged package", quotedLockfileText(key)))
		}
	}
	findings.add(checkDependencyEdges(base, head, manifest, declared, unchanged))
	if len(findings) != 0 {
		return LockfileDelta{}, findings
	}
	delta.Hosts = slices.Sorted(maps.Keys(hosts))
	return delta, nil
}

func checkDependencyEdges(
	base, head parsedLockfile,
	manifest map[string]json.RawMessage,
	declared map[string]map[string]string,
	unchanged func(string) bool,
) *lockfileRefusal {
	missing := func(from, name string) *lockfileRefusal {
		return refuseLockfile(RebuildRefusalLockfileInconsistent,
			"package-lock.json holds no package for %s, which %s depends on",
			quotedLockfileText(name), from)
	}
	rootOptionalPeers := optionalPeers(manifest)
	for _, field := range []string{"dependencies", "devDependencies", "peerDependencies"} {
		for _, name := range slices.Sorted(maps.Keys(declared[field])) {
			if field == "peerDependencies" && rootOptionalPeers[name] {
				continue
			}
			if _, held := resolveDependency(head.packages, "", name); !held {
				return missing("package.json", name)
			}
		}
	}
	for _, key := range slices.Sorted(maps.Keys(head.packages)) {
		entry, err := decodeObject(head.packages[key])
		if err != nil {
			return refuseLockfile(RebuildRefusalLockfileInconsistent,
				"package-lock.json package %s %v", quotedLockfileText(key), err)
		}
		kept := unchanged(key)
		optional := optionalPeers(entry)
		for _, field := range []string{"dependencies", "optionalDependencies", "peerDependencies"} {
			specs, err := dependencySpecs(entry, field)
			if err != nil {
				if kept {
					continue
				}
				return refuseLockfile(RebuildRefusalLockfileInconsistent,
					"package-lock.json package %s %v", quotedLockfileText(key), err)
			}
			for _, name := range slices.Sorted(maps.Keys(specs)) {
				target, held := resolveDependency(head.packages, key, name)
				if !held {
					_, heldBefore := resolveDependency(base.packages, key, name)
					if kept && !heldBefore {
						continue
					}
					if !kept && field == "peerDependencies" && optional[name] {
						continue
					}
					return missing("package "+quotedLockfileText(key), name)
				}
				if field == "peerDependencies" && target == key+"/node_modules/"+name &&
					(!kept || !unchanged(target)) {
					return refuseLockfile(RebuildRefusalLockfileInconsistent,
						"package %s has its peer dependency %s nested under it, where npm does not accept a peer",
						quotedLockfileText(key), quotedLockfileText(name))
				}
			}
		}
	}
	return nil
}
