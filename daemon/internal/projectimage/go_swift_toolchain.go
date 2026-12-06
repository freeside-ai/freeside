package projectimage

import (
	"fmt"
	"path"
	"slices"
	"strings"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/ward"
)

const swiftLauncherContextFile = "swift-launcher"

func goSwiftPrepareScript(moduleDir, packageDir string) string {
	return "#!/usr/bin/busybox sh\nset -eu\n" + goPrepareChecks(moduleDir) +
		"(cd \"$module_dir\" && go mod download)\n" + swiftPrepareBody(packageDir)
}

func renderGoSwiftContainerfile(request Request, recipeDigest domain.Digest) string {
	return fmt.Sprintf(`# Generated runtime artifact for %s at %s.
# It deliberately contributes no ENV, WORKDIR, ENTRYPOINT, CMD, USER, or
# VOLUME: project images pass the same ward realized-shape gate as agent bases.
ARG BASE_IMAGE
ARG PROJECT_TOOLCHAIN_BASE_IMAGE=%s
`, request.Repository, request.CommitSHA, nodeToolchainBaseImage) + withoutCommentLines(
		goToolchainArgs()+swiftToolchainArgs()+"\n"+
			goToolchainStage("project-go-toolchain")+"\n"+
			swiftToolchainStage("project-swift-toolchain")+"\n"+
			swiftRuntimeStage("project-swift-toolchain", swiftLauncherContextFile)+"\n"+
			swiftDiscoveryStage()+`
FROM project-swift-runtime

ARG BASE_DIGEST
ARG PROJECT_REPOSITORY
ARG PROJECT_REPOSITORY_ID
ARG PROJECT_COMMIT
ARG PROJECT_RECIPE_DIGEST
`+goFinalArgs+swiftFinalArgs+"\n"+
			goToolchainInstall("project-go-toolchain", "toolchain-launcher")+"\n"+
			swiftMirrorsBake()+"\n"+
			goSeedCopy+swiftSeedCopy+
			fmt.Sprintf("COPY recipe.json %s\nCOPY prepare %s\n\n", ward.ProjectRecipePath, PreparationPath)+
			goModuleWarm()+`
LABEL org.opencontainers.image.title="freeside-project-image" \
	ai.freeside.base.digest="${BASE_DIGEST}" \
`+goLabels()+swiftLabels+projectLabels) +
		"# Bound recipe digest: " + string(recipeDigest) + "\n"
}

const containerfileByteLimit = 16384

func withoutCommentLines(text string) string {
	var kept strings.Builder
	for line := range strings.Lines(text) {
		if !strings.HasPrefix(strings.TrimLeft(line, " \t"), "#") {
			kept.WriteString(line)
		}
	}
	return kept.String()
}

func splitGoSwiftInputs(layout domain.ProjectImageInputLayout, names []string) (goNames, swiftNames []string) {
	goOwned := append(goUnsupportedEntries(layout.GoModuleDir),
		path.Join(layout.GoModuleDir, "go.mod"), path.Join(layout.GoModuleDir, "go.sum"),
		goLocalReplaceInput(layout.GoModuleDir))
	for _, name := range names {
		if slices.Contains(goOwned, name) {
			goNames = append(goNames, name)
		} else {
			swiftNames = append(swiftNames, name)
		}
	}
	return goNames, swiftNames
}
