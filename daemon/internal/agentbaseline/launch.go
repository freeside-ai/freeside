package agentbaseline

import (
	"fmt"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

const (
	SpecificationOutputContract  = "freeside.specification.outcome/v1"
	ImplementationOutputContract = "freeside.implementation.outcome/v1"
	ReviewOutputContract         = "freeside.review.result/v1"
)

func Launch(stage domain.StageName) (domain.LaunchSpec, error) {
	launch := domain.LaunchSpec{
		EncodingVersion: domain.LaunchEncodingVersion, Stage: stage,
		Severance: true, SessionMode: domain.SessionOneShot,
	}
	switch stage {
	case domain.StageNameSpecification:
		launch.Writer, launch.OutputContract = true, SpecificationOutputContract
		launch.AuxiliaryInference = domain.AuxiliaryObserved
	case domain.StageNameImplementation:
		launch.Writer, launch.OutputContract = true, ImplementationOutputContract
		launch.AuxiliaryInference = domain.AuxiliaryObserved
	case domain.StageNameReview:
		launch.OutputContract = ReviewOutputContract
		launch.AuxiliaryInference = domain.AuxiliaryForbidden
	case domain.StageNameVerification:
		return domain.LaunchSpec{}, fmt.Errorf("stage %q has no ward launch: %w", stage, domain.ErrInvalidStageName)
	}
	if launch.OutputContract == "" {
		return domain.LaunchSpec{}, fmt.Errorf("stage %q: %w", stage, domain.ErrInvalidStageName)
	}
	digest, err := launch.ComputeDigest()
	if err != nil {
		return domain.LaunchSpec{}, err
	}
	launch.Digest = digest
	return launch, nil
}

func RoleLaunch(role domain.RoleName) (domain.LaunchSpec, error) {
	stage, ok := role.Stage()
	if !ok {
		return domain.LaunchSpec{}, fmt.Errorf("role %q runs in no ward stage: %w", role, domain.ErrInvalidStageName)
	}
	return Launch(stage)
}
