package domain

import (
	"fmt"
	"strings"
)

const (
	operatorFeedbackInvocationIDPrefix = "inv-operator-feedback-"
	executionFailureItemIDPrefix       = "execution-failure-"
	specificationRevisionFailurePrefix = executionFailureItemIDPrefix + "spec-revision-"
)

func OperatorFeedbackInvocationID(commandID string) InvocationID {
	return InvocationID(operatorFeedbackInvocationIDPrefix + commandID)
}

func HasOperatorFeedbackInvocationPrefix(id InvocationID) bool {
	return strings.HasPrefix(string(id), operatorFeedbackInvocationIDPrefix)
}

func OperatorFeedbackCommandID(id InvocationID) (string, bool) {
	commandID, ok := strings.CutPrefix(string(id), operatorFeedbackInvocationIDPrefix)
	return commandID, ok && commandID != ""
}

func ExecutionFailureItemID(invocationID InvocationID) ItemID {
	return ItemID(executionFailureItemIDPrefix + string(invocationID))
}

func HasExecutionFailureItemPrefix(id ItemID) bool {
	return strings.HasPrefix(string(id), executionFailureItemIDPrefix)
}

func IsOperatorFeedbackExecutionFailureItemID(id ItemID) bool {
	return strings.HasPrefix(string(id), executionFailureItemIDPrefix+operatorFeedbackInvocationIDPrefix)
}

func SpecificationRevisionFailureItemID(implementationRunID RunID, iteration int) ItemID {
	return ItemID(fmt.Sprintf("%s%s-%d", specificationRevisionFailurePrefix, implementationRunID, iteration))
}

func SpecificationIterationsExhaustedItemID(implementationRunID RunID) ItemID {
	return ItemID(specificationRevisionFailurePrefix + string(implementationRunID))
}
