package domain

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math/big"
	"strings"
)

const (
	specificationRunIDPrefix        = "run-specification-"
	specificationStageIDPrefix      = "specify-"
	specificationInvocationIDPrefix = "inv-specify-"
	specificationRunSeed            = "freeside.specification-run/v1"
)

func SpecificationRunIDForImplementation(implementationRunID RunID) RunID {
	sum := sha256.Sum256([]byte(specificationRunSeed + "\x00" + string(implementationRunID)))
	return RunID(specificationRunIDPrefix + hex.EncodeToString(sum[:]))
}

func SpecificationRunIDMatchesImplementation(specificationRunID, implementationRunID RunID) bool {
	return specificationRunID == SpecificationRunIDForImplementation(implementationRunID)
}

func SpecificationStageID(runID RunID) StageID {
	return StageID(specificationStageIDPrefix + string(runID))
}

func SpecificationInvocationIDPrefix(runID RunID) string {
	return specificationInvocationIDPrefix + string(runID) + "-"
}

func SpecificationInvocationID(runID RunID, iteration int) InvocationID {
	return InvocationID(fmt.Sprintf("%s%d", SpecificationInvocationIDPrefix(runID), iteration))
}

func SpecificationRunIDFromInvocationID(id InvocationID) (RunID, bool) {
	raw := string(id)
	prefix := specificationInvocationIDPrefix
	if !strings.HasPrefix(raw, prefix) {
		return "", false
	}
	lastDash := strings.LastIndexByte(raw, '-')
	if lastDash <= len(prefix) || lastDash == len(raw)-1 {
		return "", false
	}
	suffix := raw[lastDash+1:]
	iteration, ok := new(big.Int).SetString(suffix, 10)
	if !ok || iteration.Sign() < 1 || iteration.String() != suffix || !iteration.IsInt64() {
		return "", false
	}
	runID := RunID(raw[len(prefix):lastDash])
	return runID, SpecificationInvocationID(runID, int(iteration.Int64())) == id
}

const specificationDiscussionInvocationIDPrefix = "specification-discussion-"

func SpecificationDiscussionInvocationID(commandID string) InvocationID {
	return InvocationID(specificationDiscussionInvocationIDPrefix + commandID)
}

func SpecificationDiscussionCommandID(id string) (string, bool) {
	commandID, ok := strings.CutPrefix(id, specificationDiscussionInvocationIDPrefix)
	return commandID, ok && commandID != ""
}

func specificationDiscussionInvocationIDMatches(id InvocationID, commandID string) bool {
	got, ok := SpecificationDiscussionCommandID(string(id))
	return ok && got == commandID
}

const (
	specificationFeedbackArtifactIDPrefix   = "spec-feedback-"
	specificationDiscussionArtifactIDPrefix = "spec-discussion-"
	specificationApprovalItemIDPrefix       = "spec-approval-"
)

func SpecificationFeedbackArtifactID(commandID string) ArtifactID {
	return ArtifactID(specificationFeedbackArtifactIDPrefix + commandID)
}

func HasSpecificationFeedbackArtifactPrefix(id ArtifactID) bool {
	return strings.HasPrefix(string(id), specificationFeedbackArtifactIDPrefix)
}

func SpecificationFeedbackCommandID(id ArtifactID) (string, bool) {
	commandID, ok := strings.CutPrefix(string(id), specificationFeedbackArtifactIDPrefix)
	return commandID, ok && commandID != ""
}

func SpecificationDiscussionArtifactID(commandID string) ArtifactID {
	return ArtifactID(specificationDiscussionArtifactIDPrefix + commandID)
}

func HasSpecificationDiscussionArtifactPrefix(id ArtifactID) bool {
	return strings.HasPrefix(string(id), specificationDiscussionArtifactIDPrefix)
}

func SpecificationApprovalItemID(implementationRunID RunID, iteration int) ItemID {
	return ItemID(fmt.Sprintf("%s%d", SpecificationApprovalItemIDPrefix(implementationRunID), iteration))
}

func SpecificationApprovalItemIDPrefix(implementationRunID RunID) string {
	return specificationApprovalItemIDPrefix + string(implementationRunID) + "-"
}

func CutSpecificationApprovalPrefix(s string) (string, bool) {
	rest, ok := strings.CutPrefix(s, specificationApprovalItemIDPrefix)
	return rest, ok && rest != ""
}
