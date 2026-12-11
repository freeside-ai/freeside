package projectimage

import (
	"context"
	"errors"
	"fmt"
	"path"
	"slices"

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
	return observeBaseInputs(ctx, newCommitInputs(reader, layout), commitSHA)
}

type commitInputs struct {
	reader   *verify.CommitReader
	layout   domain.ProjectImageInputLayout
	paths    []string
	listings map[string]*verify.CommitFiles
}

func newCommitInputs(reader *verify.CommitReader, layout domain.ProjectImageInputLayout) *commitInputs {
	files := layoutInputFiles(layout, &domain.ProjectImageBaseInputs{})
	paths := slices.Clone(files.unsupported)
	for _, m := range files.manifests {
		paths = append(paths, m.name)
	}
	paths = append(paths, verify.DefaultRecipePath)
	return &commitInputs{reader: reader, layout: layout, paths: paths, listings: map[string]*verify.CommitFiles{}}
}

func (c *commitInputs) read(ctx context.Context, commitSHA, name string, max int64) ([]byte, bool, error) {
	files, listed := c.listings[commitSHA]
	if !listed {
		var err error
		if files, err = c.reader.ListFiles(ctx, commitSHA, c.paths); err != nil {
			return nil, false, err
		}
		c.listings[commitSHA] = files
	}
	return files.Read(ctx, name, max)
}

type baseInputManifest struct {
	name string
	hash *string
}

type baseInputFiles struct {
	unsupported []string
	manifests   []baseInputManifest
	goMod       string
	resolved    string
}

func layoutInputFiles(
	layout domain.ProjectImageInputLayout, inputs *domain.ProjectImageBaseInputs,
) baseInputFiles {
	var files baseInputFiles
	for _, member := range layout.Toolchain.Members() {
		switch member {
		case domain.ProjectToolchainNPM:
			files.unsupported = append(files.unsupported, unsupportedInputNames...)
			files.manifests = append(files.manifests,
				baseInputManifest{"package.json", &inputs.PackageJSONSHA256},
				baseInputManifest{"package-lock.json", &inputs.PackageLockSHA256})
		case domain.ProjectToolchainGo:
			files.unsupported = append(files.unsupported, goUnsupportedEntries(layout.GoModuleDir)...)
			files.goMod = path.Join(layout.GoModuleDir, "go.mod")
			files.manifests = append(files.manifests,
				baseInputManifest{files.goMod, &inputs.GoModSHA256},
				baseInputManifest{path.Join(layout.GoModuleDir, "go.sum"), &inputs.GoSumSHA256})
		case domain.ProjectToolchainSwift:
			files.unsupported = append(files.unsupported, swiftUnsupportedEntries(layout.SwiftPackageDir)...)
			files.resolved = path.Join(layout.SwiftPackageDir, "Package.resolved")
			files.manifests = append(files.manifests,
				baseInputManifest{path.Join(layout.SwiftPackageDir, "Package.swift"), &inputs.PackageSwiftSHA256},
				baseInputManifest{files.resolved, &inputs.PackageResolvedSHA256})
		case domain.ProjectToolchainGoSwift:
		}
	}
	return files
}

func observeBaseInputs(
	ctx context.Context,
	inputFiles *commitInputs,
	commitSHA string,
) (domain.ProjectImageBaseInputs, error) {
	layout := inputFiles.layout
	inputs := domain.ProjectImageBaseInputs{CommitSHA: commitSHA}
	files := layoutInputFiles(layout, &inputs)
	for _, name := range files.unsupported {
		_, present, err := inputFiles.read(ctx, commitSHA, name, 1)
		if errors.Is(err, verify.ErrCommitFileUnreadable) {
			present = true
		} else if err != nil {
			return domain.ProjectImageBaseInputs{}, fmt.Errorf("observe %s at run base: %w", name, err)
		}
		if present {
			inputs.UnsupportedInputs = append(inputs.UnsupportedInputs, name)
		}
	}
	for _, m := range files.manifests {
		name := m.name
		content, present, err := inputFiles.read(ctx, commitSHA, name, maxManifestBytes)
		if err != nil {
			return domain.ProjectImageBaseInputs{}, fmt.Errorf("observe %s at run base: %w", name, err)
		}
		if !present {
			continue
		}
		*m.hash = manifestSHA256(content)
		if name == files.goMod && goModHasLocalReplace(content) {
			inputs.UnsupportedInputs = append(inputs.UnsupportedInputs,
				goLocalReplaceInput(layout.GoModuleDir))
		}
		if name == files.resolved && checkSwiftPackageResolved(content) != nil {
			inputs.UnsupportedInputs = append(inputs.UnsupportedInputs,
				swiftUnsupportedResolvedInput(layout.SwiftPackageDir))
		}
	}
	recipe, present, err := inputFiles.read(
		ctx, commitSHA, verify.DefaultRecipePath, verify.DefaultMaxRecipeBytes)
	if err != nil {
		return domain.ProjectImageBaseInputs{}, fmt.Errorf("observe recipe at run base: %w", err)
	}
	if present {
		inputs.RecipeDigest = verify.RecipeDigest(recipe)
	}
	return inputs, nil
}
