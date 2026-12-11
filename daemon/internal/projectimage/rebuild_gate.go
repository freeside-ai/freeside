package projectimage

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/verify"
)

type RebuildDecision struct {
	Needed   bool
	Refusal  RebuildRefusal
	Detail   string
	Findings []domain.ImageUpkeepClauseFinding
	Head     domain.ProjectImageBaseInputs
	Delta    LockfileDelta
}

func EvaluateRebuild(
	ctx context.Context,
	gitPath string,
	checkoutDir string,
	image domain.ProjectImage,
	baseSHA string,
	headSHA string,
	policy domain.ResolvedPolicy,
	adoptedHosts []string,
) (RebuildDecision, error) {
	reader, err := verify.OpenCommitReader(ctx, gitPath, checkoutDir)
	if err != nil {
		return RebuildDecision{}, fmt.Errorf("observe project-image inputs at head %s: observe %s at run base: %w",
			headSHA, unsupportedInputNames[0], err)
	}
	defer reader.Close()
	return evaluateGate(ctx, newCommitInputs(reader, image.InputLayout()),
		image, baseSHA, headSHA, policy, adoptedHosts, nil, false)
}

func EvaluateUpkeep(
	ctx context.Context,
	gitPath string,
	checkoutDir string,
	image domain.ProjectImage,
	tipSHA string,
	policy domain.ResolvedPolicy,
	adoptedHosts []string,
	adoptedSwift []domain.SwiftManifestAdoption,
) (RebuildDecision, error) {
	reader, err := verify.OpenCommitReader(ctx, gitPath, checkoutDir)
	if err != nil {
		return RebuildDecision{}, fmt.Errorf("observe project-image inputs at tip %s: %w", tipSHA, err)
	}
	defer reader.Close()
	inputs := newCommitInputs(reader, image.InputLayout())
	measured, err := measuredForUpkeep(ctx, inputs, image)
	if err != nil {
		return RebuildDecision{}, err
	}
	return evaluateGate(ctx, inputs, measured, image.CommitSHA, tipSHA, policy, adoptedHosts, adoptedSwift, true)
}

func measuredForUpkeep(
	ctx context.Context, inputs *commitInputs, image domain.ProjectImage,
) (domain.ProjectImage, error) {
	if image.Environment != nil {
		return image, nil
	}
	built, err := observeBaseInputs(ctx, inputs, image.CommitSHA)
	if err != nil {
		return domain.ProjectImage{}, fmt.Errorf(
			"observe project-image inputs at build commit %s: %w", image.CommitSHA, err)
	}
	image.Environment = &domain.ProjectImageEnvironment{
		PackageJSONSHA256: built.PackageJSONSHA256, PackageLockSHA256: built.PackageLockSHA256,
	}
	return image, nil
}

func evaluateGate(
	ctx context.Context,
	inputs *commitInputs,
	image domain.ProjectImage,
	baseSHA string,
	headSHA string,
	policy domain.ResolvedPolicy,
	adoptedHosts []string,
	adoptedSwift []domain.SwiftManifestAdoption,
	upkeep bool,
) (RebuildDecision, error) {
	var findings gateFindings
	decide := func(head domain.ProjectImageBaseInputs, delta LockfileDelta) RebuildDecision {
		decision := RebuildDecision{Needed: true, Head: head}
		if len(findings) == 0 {
			decision.Delta = delta
			return decision
		}
		decision.Refusal, decision.Detail = findings[0].clause, findings[0].detail
		for _, finding := range findings {
			decision.Findings = append(decision.Findings,
				domain.ImageUpkeepClauseFinding{Clause: finding.clause, Detail: finding.detail})
		}
		return decision
	}
	head, err := observeBaseInputs(ctx, inputs, headSHA)
	if errors.Is(err, verify.ErrCommitFileUnreadable) {
		if image.Environment == nil {
			return RebuildDecision{Head: domain.ProjectImageBaseInputs{CommitSHA: headSHA}}, nil
		}
		clause := RebuildRefusalLockfileInconsistent
		switch image.InputLayout().Toolchain {
		case domain.ProjectToolchainNPM:
		case domain.ProjectToolchainGo:
			clause = RebuildRefusalGoDependencyChanged
		case domain.ProjectToolchainSwift, domain.ProjectToolchainGoSwift:
			clause = RebuildRefusalSwiftDependencyChanged
		}
		findings.add(refuseLockfile(clause,
			"a dependency manifest or the recipe at the candidate is not a readable regular file"))
		return decide(domain.ProjectImageBaseInputs{CommitSHA: headSHA}, LockfileDelta{}), nil
	}
	if err != nil {
		return RebuildDecision{}, fmt.Errorf("observe project-image inputs at head %s: %w", headSHA, err)
	}
	if image.Environment == nil {
		return RebuildDecision{Head: head}, nil
	}
	changed := image.Environment.ChangedManifests(head)
	recipeClause := func() error {
		base, err := observeBaseInputs(ctx, inputs, baseSHA)
		if err != nil {
			return fmt.Errorf("observe project-image inputs at base %s: %w", baseSHA, err)
		}
		if head.RecipeDigest != base.RecipeDigest {
			findings.add(refuseLockfile(RebuildRefusalRecipeChanged,
				"the candidate declares verification recipe %s and its base declares %s",
				strconv.Quote(string(head.RecipeDigest)), strconv.Quote(string(base.RecipeDigest))))
		}
		return nil
	}
	registryClause := func() *domain.RegistrySet {
		registries, declared, err := domain.EffectiveRegistrySet(policy, adoptedHosts)
		switch {
		case err != nil:
			findings.add(refuseLockfile(RebuildRefusalNoRegistrySet,
				"the run's policy declares a malformed %s", domain.RegistrySetPolicyKey))
		case !declared:
			findings.add(refuseLockfile(RebuildRefusalNoRegistrySet,
				"the run's policy declares no %s", domain.RegistrySetPolicyKey))
		default:
			return &registries
		}
		return nil
	}
	read := func(commitSHA, name string) ([]byte, error) {
		return readManifest(ctx, inputs, commitSHA, name)
	}
	swiftClauses := func(changed, unsupported []string) {
		if len(unsupported) != 0 {
			findings.add(refuseLockfile(RebuildRefusalSwiftDependencyChanged,
				"the candidate contains %s", strings.Join(unsupported, ", ")))
		}
		if len(changed) != 0 && !slices.Contains(adoptedSwift, headSwiftManifests(image.InputLayout(), head)) {
			findings.add(refuseLockfile(RebuildRefusalSwiftDependencyChanged,
				"the candidate changes %s", strings.Join(changed, ", ")))
		}
	}
	goClauses := func(changed, unsupported []string) (RebuildDecision, error) {
		if len(unsupported) != 0 {
			findings.add(refuseLockfile(RebuildRefusalGoDependencyChanged,
				"the candidate contains %s", strings.Join(unsupported, ", ")))
		}
		var baseModule, headModule goModuleManifests
		readable := false
		if len(changed) != 0 {
			var refusal *lockfileRefusal
			var err error
			baseModule, headModule, refusal, err = readGoModuleChange(
				read, image.InputLayout().GoModuleDir, head, baseSHA)
			if err != nil {
				return RebuildDecision{}, err
			}
			findings.add(refusal)
			readable = refusal == nil
		}
		if err := recipeClause(); err != nil {
			return RebuildDecision{}, err
		}
		if len(changed) == 0 {
			return decide(head, LockfileDelta{}), nil
		}
		authority := registryClause()
		if !readable {
			return decide(head, LockfileDelta{}), nil
		}
		delta, moduleFindings := evaluateGoModuleDelta(baseModule, headModule, authority)
		for _, finding := range moduleFindings {
			findings.add(&finding)
		}
		return decide(head, delta), nil
	}
	layout := image.InputLayout()
	switch layout.Toolchain {
	case domain.ProjectToolchainNPM:
	case domain.ProjectToolchainSwift:
		if len(changed) == 0 && len(head.UnsupportedInputs) == 0 && !upkeep {
			return RebuildDecision{Head: head}, nil
		}
		swiftClauses(changed, head.UnsupportedInputs)
		if err := recipeClause(); err != nil {
			return RebuildDecision{}, err
		}
		return decide(head, LockfileDelta{}), nil
	case domain.ProjectToolchainGo:
		if len(changed) == 0 && len(head.UnsupportedInputs) == 0 && !upkeep {
			return RebuildDecision{Head: head}, nil
		}
		return goClauses(changed, head.UnsupportedInputs)
	case domain.ProjectToolchainGoSwift:
		if len(changed) == 0 && len(head.UnsupportedInputs) == 0 && !upkeep {
			return RebuildDecision{Head: head}, nil
		}
		goChanged, swiftChanged := splitGoSwiftInputs(layout, changed)
		goUnsupported, swiftUnsupported := splitGoSwiftInputs(layout, head.UnsupportedInputs)
		swiftClauses(swiftChanged, swiftUnsupported)
		return goClauses(goChanged, goUnsupported)
	}
	if len(changed) == 0 && !upkeep {
		return RebuildDecision{Head: head}, nil
	}
	if len(head.UnsupportedInputs) != 0 {
		findings.add(refuseLockfile(RebuildRefusalUnsupportedInput,
			"the candidate contains %s", strings.Join(head.UnsupportedInputs, ", ")))
	}
	if err := recipeClause(); err != nil {
		return RebuildDecision{}, err
	}
	if len(changed) == 0 {
		return decide(head, LockfileDelta{}), nil
	}
	authority := registryClause()
	delta, lockfileFindings, err := readLockfileDelta(ctx, inputs, baseSHA, headSHA, authority)
	if err != nil {
		return RebuildDecision{}, err
	}
	for _, finding := range lockfileFindings {
		findings.add(&finding)
	}
	return decide(head, delta), nil
}

func headSwiftManifests(
	layout domain.ProjectImageInputLayout, head domain.ProjectImageBaseInputs,
) domain.SwiftManifestAdoption {
	return domain.SwiftManifestAdoption{
		PackageDir: layout.SwiftPackageDir, PackageSwiftSHA256: head.PackageSwiftSHA256,
		PackageResolvedSHA256: head.PackageResolvedSHA256,
	}
}

func readManifest(ctx context.Context, inputs *commitInputs, commitSHA, name string) ([]byte, error) {
	content, present, err := inputs.read(ctx, commitSHA, name, maxManifestBytes)
	if err != nil {
		return nil, fmt.Errorf("read %s at %s: %w", name, commitSHA, err)
	}
	if !present {
		return nil, nil
	}
	return content, nil
}

func readLockfileDelta(
	ctx context.Context, inputs *commitInputs, baseSHA, headSHA string, registries *domain.RegistrySet,
) (LockfileDelta, gateFindings, error) {
	var files [4][]byte
	for index, file := range []struct{ commit, name string }{
		{baseSHA, "package.json"},
		{baseSHA, "package-lock.json"},
		{headSHA, "package.json"},
		{headSHA, "package-lock.json"},
	} {
		content, err := readManifest(ctx, inputs, file.commit, file.name)
		if err != nil {
			return LockfileDelta{}, nil, err
		}
		files[index] = content
	}
	delta, findings := evaluateLockfileDelta(files[0], files[1], files[2], files[3], registries)
	return delta, findings, nil
}

type BuildInputs struct {
	BaseBuildRef string
	BuildProxy   string
	DNS          []string
}

func (i BuildInputs) Validate() error {
	if err := validateBaseBuildRef(i.BaseBuildRef); err != nil {
		return err
	}
	if err := validateBuildDNS(i.DNS); err != nil {
		return err
	}
	return ValidateBuildProxy(i.BuildProxy)
}

func RebuildRequest(
	image domain.ProjectImage,
	headSHA string,
	sourceDir string,
	recipe []byte,
	inputs BuildInputs,
) (Request, error) {
	if got := verify.RecipeDigest(recipe); got != image.RecipeDigest {
		return Request{}, fmt.Errorf("rebuild recipe digest %s, want the image's %s: %w",
			got, image.RecipeDigest, ErrInvalidRequest)
	}
	return imageRequest(image, headSHA, sourceDir, recipe, "rebuild-", inputs)
}

func AdoptedRecipeRequest(
	ctx context.Context,
	gitPath string,
	image domain.ProjectImage,
	tipSHA string,
	sourceDir string,
	adopted domain.Digest,
	inputs BuildInputs,
) (Request, error) {
	reader, err := verify.OpenCommitReader(ctx, gitPath, sourceDir)
	if err != nil {
		return Request{}, fmt.Errorf("read the adopted recipe at %s: %w", tipSHA, err)
	}
	defer reader.Close()
	recipe, present, err := reader.ReadFile(ctx, tipSHA, verify.DefaultRecipePath, verify.DefaultMaxRecipeBytes)
	if err != nil {
		return Request{}, fmt.Errorf("read the adopted recipe at %s: %w", tipSHA, err)
	}
	if !present {
		return Request{}, fmt.Errorf("tip %s declares no recipe at %s: %w",
			tipSHA, verify.DefaultRecipePath, ErrInvalidRequest)
	}
	if got := verify.RecipeDigest(recipe); got != adopted {
		return Request{}, fmt.Errorf("recipe digest %s at tip %s, want the adopted %s: %w",
			got, tipSHA, adopted, ErrInvalidRequest)
	}
	return imageRequest(image, tipSHA, sourceDir, recipe, "adopt-", inputs)
}

func imageRequest(
	image domain.ProjectImage, headSHA, sourceDir string, recipe []byte, tagPrefix string, inputs BuildInputs,
) (Request, error) {
	if !commitPattern.MatchString(headSHA) {
		return Request{}, fmt.Errorf("rebuild commit %q is not a full lowercase SHA-1: %w",
			headSHA, ErrInvalidRequest)
	}
	if sourceDir == "" {
		return Request{}, fmt.Errorf("rebuild source checkout is required: %w", ErrInvalidRequest)
	}
	destination, _, _ := strings.Cut(string(image.ImageRef), "@")
	separator := strings.LastIndex(destination, "/")
	if separator <= 0 {
		return Request{}, fmt.Errorf("project image reference %q names no registry: %w",
			image.ImageRef, ErrInvalidRequest)
	}
	request := Request{
		Repository:   image.Repository,
		RepositoryID: image.RepositoryID,
		CommitSHA:    headSHA,
		SourceDir:    sourceDir,
		Recipe:       recipe,
		BaseImageRef: image.BaseImageRef,
		BaseBuildRef: inputs.BaseBuildRef,
		ImageName:    destination[separator+1:],
		RefTag:       tagPrefix + headSHA[:12],
		DNS:          append([]string{}, inputs.DNS...),
		BuildProxy:   inputs.BuildProxy,
	}
	if image.Environment != nil {
		request.GoModuleDir = image.Environment.GoModuleDir
		request.SwiftPackageDir = image.Environment.SwiftPackageDir
	}
	registry := destination[:separator]
	if port, local := strings.CutPrefix(registry, "127.0.0.1:"); local {
		request.LocalRegistryPort, _ = strconv.Atoi(port)
	} else {
		request.Registry = registry
	}
	if err := ValidatePublishedRef(request, image.ImageRef); err != nil {
		return Request{}, fmt.Errorf("derive rebuild destination from %q: %w: %w",
			image.ImageRef, err, ErrInvalidRequest)
	}
	return request, nil
}
