package verify

type FindingKind string

const FindingRecipeDivergence FindingKind = "recipe_divergence"

const FindingVerificationControlPath FindingKind = "verification_control_path"

var AllFindingKinds = []FindingKind{
	FindingRecipeDivergence,
	FindingVerificationControlPath,
}

func (k FindingKind) valid() bool {
	switch k {
	case FindingRecipeDivergence, FindingVerificationControlPath:
		return true
	default:
		return false
	}
}

type Finding struct {
	Path    string      `json:"path,omitempty"`
	PathHex string      `json:"path_hex,omitempty"`
	Kind    FindingKind `json:"kind"`
	Detail  string      `json:"detail,omitempty"`
}
