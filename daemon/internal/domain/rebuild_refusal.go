package domain

type RebuildRefusal string

const (
	RebuildRefusalUndeclaredAuthority    RebuildRefusal = "undeclared_authority"
	RebuildRefusalUnpinnedSource         RebuildRefusal = "unpinned_source"
	RebuildRefusalRecipeChanged          RebuildRefusal = "recipe_changed"
	RebuildRefusalLockfileInconsistent   RebuildRefusal = "lockfile_inconsistent"
	RebuildRefusalUnsupportedInput       RebuildRefusal = "unsupported_npm_input"
	RebuildRefusalGoDependencyChanged    RebuildRefusal = "go_dependency_changed"
	RebuildRefusalSwiftDependencyChanged RebuildRefusal = "swift_dependency_changed"
	RebuildRefusalNoRegistrySet          RebuildRefusal = "no_registry_set"
	RebuildRefusalNotConfigured          RebuildRefusal = "rebuild_not_configured"
	RebuildRefusalProofFailed            RebuildRefusal = "build_or_proof_failed"
)

var AllRebuildRefusals = []RebuildRefusal{
	RebuildRefusalUndeclaredAuthority, RebuildRefusalUnpinnedSource,
	RebuildRefusalRecipeChanged, RebuildRefusalLockfileInconsistent,
	RebuildRefusalUnsupportedInput, RebuildRefusalNoRegistrySet,
	RebuildRefusalNotConfigured, RebuildRefusalProofFailed,
	RebuildRefusalGoDependencyChanged, RebuildRefusalSwiftDependencyChanged,
}

func (r RebuildRefusal) valid() bool {
	switch r {
	case RebuildRefusalUndeclaredAuthority, RebuildRefusalUnpinnedSource,
		RebuildRefusalRecipeChanged, RebuildRefusalLockfileInconsistent,
		RebuildRefusalUnsupportedInput, RebuildRefusalNoRegistrySet,
		RebuildRefusalNotConfigured, RebuildRefusalProofFailed,
		RebuildRefusalGoDependencyChanged, RebuildRefusalSwiftDependencyChanged:
		return true
	default:
		return false
	}
}
