package projectimage

import (
	"context"
	"fmt"
	"slices"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/verify"
)

type UpkeepAdoption struct {
	RecipeDigest *domain.Digest
	Hosts        []string
}

func DeriveUpkeepAdoption(
	ctx context.Context,
	gitPath string,
	checkoutDir string,
	image domain.ProjectImage,
	tipSHA string,
	policy domain.ResolvedPolicy,
	adoptedHosts []string,
) (adoption UpkeepAdoption, adoptable bool, err error) {
	reader, err := verify.OpenCommitReader(ctx, gitPath, checkoutDir)
	if err != nil {
		return UpkeepAdoption{}, false, fmt.Errorf("observe project-image inputs at tip %s: %w", tipSHA, err)
	}
	defer reader.Close()
	measured, err := measuredForUpkeep(ctx, reader, image)
	if err != nil {
		return UpkeepAdoption{}, false, err
	}
	layout := image.InputLayout()
	head, err := observeBaseInputs(ctx, reader, tipSHA, layout)
	if err != nil {
		return UpkeepAdoption{}, false, fmt.Errorf("observe project-image inputs at tip %s: %w", tipSHA, err)
	}
	base, err := observeBaseInputs(ctx, reader, image.CommitSHA, layout)
	if err != nil {
		return UpkeepAdoption{}, false, fmt.Errorf(
			"observe project-image inputs at build commit %s: %w", image.CommitSHA, err)
	}
	adoption.Hosts = []string{}
	if head.RecipeDigest != base.RecipeDigest {
		digest := head.RecipeDigest
		adoption.RecipeDigest = &digest
	}
	if len(measured.Environment.ChangedManifests(head)) == 0 {
		return adoption, true, nil
	}
	registries, declared, err := domain.EffectiveRegistrySet(policy, adoptedHosts)
	if err != nil {
		return UpkeepAdoption{}, false, nil
	}
	delta, answerable, err := hostDelta(
		ctx, reader, layout, head, measured.Environment.ChangedManifests(head), image.CommitSHA, tipSHA)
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

func hostDelta(
	ctx context.Context, reader *verify.CommitReader, layout domain.ProjectImageInputLayout,
	head domain.ProjectImageBaseInputs, changed []string, baseSHA, tipSHA string,
) (delta LockfileDelta, answerable bool, err error) {
	var findings gateFindings
	switch layout.Toolchain {
	case domain.ProjectToolchainNPM:
		delta, findings, err = readLockfileDelta(ctx, reader, baseSHA, tipSHA, nil)
		if err != nil {
			return LockfileDelta{}, false, err
		}
		return delta, len(findings) == 0, nil
	case domain.ProjectToolchainGo, domain.ProjectToolchainGoSwift:
		if _, swiftChanged := splitGoSwiftInputs(layout, changed); len(swiftChanged) != 0 ||
			len(head.UnsupportedInputs) != 0 {
			return LockfileDelta{}, false, nil
		}
		read := func(commitSHA, name string) ([]byte, error) {
			return readManifest(ctx, reader, commitSHA, name)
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
