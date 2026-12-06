package projectimage

import (
	"errors"
	"fmt"
	"slices"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

var upkeepClassPrecedence = []domain.ImageUpkeepRefusalClass{
	domain.ImageUpkeepRefusalGoModuleDelta,
	domain.ImageUpkeepRefusalSwiftPackageDelta,
	domain.ImageUpkeepRefusalUnsupportedNPMInput,
	domain.ImageUpkeepRefusalHostFault,
	domain.ImageUpkeepRefusalRepair,
	domain.ImageUpkeepRefusalPolicy,
}

func ClassifyUpkeepFindings(findings []domain.ImageUpkeepClauseFinding) (domain.ImageUpkeepRefusalClass, error) {
	if len(findings) == 0 {
		return "", fmt.Errorf("classify upkeep refusal: no clause refused: %w", domain.ErrImageUpkeepRefusalInvalid)
	}
	rank := len(upkeepClassPrecedence)
	for _, finding := range findings {
		index := slices.Index(upkeepClassPrecedence, upkeepClauseClass(finding.Clause))
		if index < 0 {
			return "", fmt.Errorf("classify upkeep refusal clause %q: %w",
				finding.Clause, domain.ErrImageUpkeepRefusalInvalid)
		}
		rank = min(rank, index)
	}
	return upkeepClassPrecedence[rank], nil
}

func upkeepClauseClass(clause RebuildRefusal) domain.ImageUpkeepRefusalClass {
	switch clause {
	case RebuildRefusalGoDependencyChanged:
		return domain.ImageUpkeepRefusalGoModuleDelta
	case RebuildRefusalSwiftDependencyChanged:
		return domain.ImageUpkeepRefusalSwiftPackageDelta
	case RebuildRefusalUnsupportedInput:
		return domain.ImageUpkeepRefusalUnsupportedNPMInput
	case RebuildRefusalUnpinnedSource, RebuildRefusalLockfileInconsistent, RebuildRefusalProofFailed:
		return domain.ImageUpkeepRefusalRepair
	case RebuildRefusalRecipeChanged, RebuildRefusalUndeclaredAuthority, RebuildRefusalNoRegistrySet:
		return domain.ImageUpkeepRefusalPolicy
	case RebuildRefusalNotConfigured:
		return domain.ImageUpkeepRefusalHostFault
	}
	return ""
}

func ClassifyUpkeepBuildFailure(err error) domain.ImageUpkeepRefusalClass {
	if errors.Is(err, ErrProofFailed) || errors.Is(err, ErrInstallFailed) {
		return domain.ImageUpkeepRefusalRepair
	}
	return domain.ImageUpkeepRefusalHostFault
}
