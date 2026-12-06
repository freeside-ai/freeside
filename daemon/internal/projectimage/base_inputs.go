package projectimage

import (
	"context"
	"errors"
	"fmt"
	"path"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/verify"
)

func ObserveBaseInputs(
	ctx context.Context,
	gitPath string,
	checkoutDir string,
	commitSHA string,
	layout domain.ProjectImageInputLayout,
) (domain.ProjectImageBaseInputs, error) {
	if err := layout.Validate(); err != nil {
		return domain.ProjectImageBaseInputs{}, fmt.Errorf("observe run base: %w", err)
	}
	reader, err := verify.OpenCommitReader(ctx, gitPath, checkoutDir)
	if err != nil {
		return domain.ProjectImageBaseInputs{}, fmt.Errorf("observe run base inputs: %w", err)
	}
	defer reader.Close()
	return observeBaseInputs(ctx, reader, commitSHA, layout)
}

func observeBaseInputs(
	ctx context.Context,
	reader *verify.CommitReader,
	commitSHA string,
	layout domain.ProjectImageInputLayout,
) (domain.ProjectImageBaseInputs, error) {
	inputs := domain.ProjectImageBaseInputs{CommitSHA: commitSHA}
	type manifest struct {
		name string
		hash *string
	}
	var (
		unsupported []string
		manifests   []manifest
		goMod       string
		resolved    string
	)
	for _, member := range layout.Toolchain.Members() {
		switch member {
		case domain.ProjectToolchainNPM:
			unsupported = append(unsupported, unsupportedInputNames...)
			manifests = append(manifests,
				manifest{"package.json", &inputs.PackageJSONSHA256},
				manifest{"package-lock.json", &inputs.PackageLockSHA256})
		case domain.ProjectToolchainGo:
			unsupported = append(unsupported, goUnsupportedEntries(layout.GoModuleDir)...)
			goMod = path.Join(layout.GoModuleDir, "go.mod")
			manifests = append(manifests,
				manifest{goMod, &inputs.GoModSHA256},
				manifest{path.Join(layout.GoModuleDir, "go.sum"), &inputs.GoSumSHA256})
		case domain.ProjectToolchainSwift:
			unsupported = append(unsupported, swiftUnsupportedEntries(layout.SwiftPackageDir)...)
			resolved = path.Join(layout.SwiftPackageDir, "Package.resolved")
			manifests = append(manifests,
				manifest{path.Join(layout.SwiftPackageDir, "Package.swift"), &inputs.PackageSwiftSHA256},
				manifest{resolved, &inputs.PackageResolvedSHA256})
		case domain.ProjectToolchainGoSwift:
		}
	}
	for _, name := range unsupported {
		_, present, err := reader.ReadFile(ctx, commitSHA, name, 1)
		if errors.Is(err, verify.ErrCommitFileUnreadable) {
			present = true
		} else if err != nil {
			return domain.ProjectImageBaseInputs{}, fmt.Errorf("observe %s at run base: %w", name, err)
		}
		if present {
			inputs.UnsupportedInputs = append(inputs.UnsupportedInputs, name)
		}
	}
	for _, m := range manifests {
		name := m.name
		content, present, err := reader.ReadFile(ctx, commitSHA, name, maxManifestBytes)
		if err != nil {
			return domain.ProjectImageBaseInputs{}, fmt.Errorf("observe %s at run base: %w", name, err)
		}
		if !present {
			continue
		}
		*m.hash = manifestSHA256(content)
		if name == goMod && goModHasLocalReplace(content) {
			inputs.UnsupportedInputs = append(inputs.UnsupportedInputs,
				goLocalReplaceInput(layout.GoModuleDir))
		}
		if name == resolved && checkSwiftPackageResolved(content) != nil {
			inputs.UnsupportedInputs = append(inputs.UnsupportedInputs,
				swiftUnsupportedResolvedInput(layout.SwiftPackageDir))
		}
	}
	recipe, present, err := reader.ReadFile(
		ctx, commitSHA, verify.DefaultRecipePath, verify.DefaultMaxRecipeBytes)
	if err != nil {
		return domain.ProjectImageBaseInputs{}, fmt.Errorf("observe recipe at run base: %w", err)
	}
	if present {
		inputs.RecipeDigest = verify.RecipeDigest(recipe)
	}
	return inputs, nil
}
