package projectimage

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"slices"
	"strings"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/gitrun"
	"github.com/freeside-ai/freeside/daemon/internal/verify"
)

type UpkeepAdoption struct {
	RecipeDigest   *domain.Digest
	Hosts          []string
	SwiftManifests *domain.SwiftManifestAdoption
}

func DeriveUpkeepAdoption(
	ctx context.Context,
	gitPath string,
	checkoutDir string,
	image domain.ProjectImage,
	tipSHA string,
	policy domain.ResolvedPolicy,
	adoptedHosts []string,
	adoptedSwift []domain.SwiftManifestAdoption,
) (adoption UpkeepAdoption, adoptable bool, err error) {
	reader, err := verify.OpenCommitReader(ctx, gitPath, checkoutDir)
	if err != nil {
		return UpkeepAdoption{}, false, fmt.Errorf("observe project-image inputs at tip %s: %w", tipSHA, err)
	}
	defer reader.Close()
	inputs := newCommitInputs(reader, image.InputLayout())
	measured, err := measuredForUpkeep(ctx, inputs, image)
	if err != nil {
		return UpkeepAdoption{}, false, err
	}
	layout := image.InputLayout()
	head, err := observeBaseInputs(ctx, inputs, tipSHA)
	if errors.Is(err, verify.ErrCommitFileUnreadable) {
		return UpkeepAdoption{}, false, nil
	}
	if err != nil {
		return UpkeepAdoption{}, false, fmt.Errorf("observe project-image inputs at tip %s: %w", tipSHA, err)
	}
	if len(head.UnsupportedInputs) != 0 {
		return UpkeepAdoption{}, false, nil
	}
	base, err := observeBaseInputs(ctx, inputs, image.CommitSHA)
	if err != nil {
		return UpkeepAdoption{}, false, fmt.Errorf(
			"observe project-image inputs at build commit %s: %w", image.CommitSHA, err)
	}
	adoption.Hosts = []string{}
	if head.RecipeDigest != base.RecipeDigest {
		digest := head.RecipeDigest
		adoption.RecipeDigest = &digest
	}
	changed, swiftChanged := splitSwiftInputs(layout, measured.Environment.ChangedManifests(head))
	if manifests := headSwiftManifests(layout, head); len(swiftChanged) != 0 && !slices.Contains(adoptedSwift, manifests) {
		if manifests.Validate() != nil {
			return UpkeepAdoption{}, false, nil
		}
		versioned, err := holdsSwiftVersionSpecificManifest(ctx, gitPath, checkoutDir, tipSHA, layout.SwiftPackageDir)
		if err != nil || versioned {
			return UpkeepAdoption{}, false, err
		}
		adoption.SwiftManifests = &manifests
	}
	if len(changed) == 0 {
		return adoption, true, nil
	}
	registries, declared, err := domain.EffectiveRegistrySet(policy, adoptedHosts)
	if err != nil {
		return UpkeepAdoption{}, false, nil
	}
	delta, answerable, err := hostDelta(ctx, inputs, head, image.CommitSHA, tipSHA)
	if err != nil || !answerable {
		return UpkeepAdoption{}, false, err
	}
	for _, host := range delta.Hosts {
		if !declared || !slices.Contains(registries.Hosts, host) {
			adoption.Hosts = append(adoption.Hosts, host)
		}
	}
	return adoption, true, nil
}

func splitSwiftInputs(layout domain.ProjectImageInputLayout, names []string) (other, swift []string) {
	switch layout.Toolchain {
	case domain.ProjectToolchainSwift:
		return nil, names
	case domain.ProjectToolchainGoSwift:
		return splitGoSwiftInputs(layout, names)
	case domain.ProjectToolchainNPM, domain.ProjectToolchainGo:
	}
	return names, nil
}

func hostDelta(
	ctx context.Context, inputs *commitInputs,
	head domain.ProjectImageBaseInputs, baseSHA, tipSHA string,
) (delta LockfileDelta, answerable bool, err error) {
	layout := inputs.layout
	var findings gateFindings
	switch layout.Toolchain {
	case domain.ProjectToolchainNPM:
		delta, findings, err = readLockfileDelta(ctx, inputs, baseSHA, tipSHA, nil)
		if err != nil {
			return LockfileDelta{}, false, err
		}
		return delta, len(findings) == 0, nil
	case domain.ProjectToolchainGo, domain.ProjectToolchainGoSwift:
		read := func(commitSHA, name string) ([]byte, error) {
			return readManifest(ctx, inputs, commitSHA, name)
		}
		base, tip, refusal, err := readGoModuleChange(read, layout.GoModuleDir, head, baseSHA)
		if err != nil || refusal != nil {
			return LockfileDelta{}, false, err
		}
		delta, findings = evaluateGoModuleDelta(base, tip, nil)
		return delta, len(findings) == 0, nil
	case domain.ProjectToolchainSwift:
		return LockfileDelta{}, false, nil
	}
	return LockfileDelta{}, false, fmt.Errorf("project image toolchain %q: %w", layout.Toolchain, domain.ErrProjectImageInvalid)
}

func holdsSwiftVersionSpecificManifest(
	ctx context.Context, gitPath, checkoutDir, tipSHA, packageDir string,
) (bool, error) {
	scratch, err := os.MkdirTemp("", "freeside-swift-manifests-*")
	if err != nil {
		return false, fmt.Errorf("create Swift manifest listing scratch: %w", err)
	}
	defer func() { _ = os.RemoveAll(scratch) }()
	runner, err := gitrun.New(gitrun.Options{
		GitPath: gitPath, Scratch: scratch, Class: verify.ErrGitPlumbing,
		EnvExtra: []string{"GIT_LITERAL_PATHSPECS=1"},
	})
	if err != nil {
		return false, err
	}
	if _, err := runner.PinCheckout(ctx, checkoutDir); err != nil {
		return false, fmt.Errorf("open checkout: %w", err)
	}
	args := []string{"ls-tree", "-z", "--name-only", "--full-tree", tipSHA}
	if packageDir != "" {
		args = append(args, "--", packageDir+"/")
	}
	out, err := runner.Run(ctx, nil, args...)
	if err != nil {
		return false, fmt.Errorf("list Swift package directory at tip %s: %w", tipSHA, err)
	}
	for name := range strings.SplitSeq(strings.TrimSuffix(string(out), "\x00"), "\x00") {
		if isSwiftVersionSpecificManifest(path.Base(name)) {
			return true, nil
		}
	}
	return false, nil
}
