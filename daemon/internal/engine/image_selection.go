package engine

import (
	"errors"
	"fmt"
	"slices"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/projectimage"
)

var ErrProjectImageUnserved = errors.New("no admitted project image serves the run's base")

var ErrRunBaseLeftBranch = errors.New("the run's base is no longer on its branch")

type ProjectImageSelection struct {
	Proved      []domain.ImageRef
	Pointed     domain.ProjectImage
	Images      []domain.ProjectImage
	BaseSHA     string
	BaseInputs  func(domain.ProjectImageInputLayout) (domain.ProjectImageBaseInputs, error)
	Preparation domain.Digest
}

func SelectProjectImage(in ProjectImageSelection) (image domain.ProjectImage, found bool, err error) {
	inputs := map[domain.ProjectImageInputLayout]domain.ProjectImageBaseInputs{}
	baseInputs := func(layout domain.ProjectImageInputLayout) (domain.ProjectImageBaseInputs, error) {
		if observed, ok := inputs[layout]; ok {
			return observed, nil
		}
		observed, err := in.BaseInputs(layout)
		if err != nil {
			return domain.ProjectImageBaseInputs{}, fmt.Errorf("observe project-image inputs at base %s: %w", in.BaseSHA, err)
		}
		if observed.CommitSHA != in.BaseSHA {
			return domain.ProjectImageBaseInputs{}, fmt.Errorf(
				"project-image inputs were observed at %s, not the base %s",
				observed.CommitSHA, in.BaseSHA)
		}
		inputs[layout] = observed
		return observed, nil
	}
	pointedServes := func() (bool, error) {
		pointed := in.Pointed
		if pointed.Validate() != nil || !approvedPreparation(pointed) ||
			pointed.Environment == nil || pointed.Environment.PreparationDigest != in.Preparation {
			return false, nil
		}
		if pointed.CommitSHA == in.BaseSHA {
			return true, nil
		}
		observed, err := baseInputs(pointed.InputLayout())
		if err != nil {
			return false, err
		}
		return pointed.AdmissibleAt(observed, in.Preparation) == nil, nil
	}
	rebuiltServes := func(candidate domain.ProjectImage) (bool, error) {
		if rebuiltImageKeepsAdmitted(candidate, in.Pointed) != nil {
			return false, nil
		}
		observed, err := baseInputs(candidate.InputLayout())
		if err != nil {
			return false, err
		}
		return rebuiltImageServes(candidate, in.Pointed, observed, in.Preparation) == nil, nil
	}

	pointedProved := slices.Contains(in.Proved, in.Pointed.ImageRef)
	if pointedProved {
		if serves, err := pointedServes(); err != nil || serves {
			return in.Pointed, serves, err
		}
	}
	for _, candidate := range in.Images {
		if candidate.ImageRef == in.Pointed.ImageRef || !slices.Contains(in.Proved, candidate.ImageRef) {
			continue
		}
		serves, err := rebuiltServes(candidate)
		if err != nil {
			return domain.ProjectImage{}, false, err
		}
		if serves {
			return candidate, true, nil
		}
	}
	if !pointedProved {
		if serves, err := pointedServes(); err != nil || serves {
			return in.Pointed, serves, err
		}
	}
	for _, candidate := range in.Images {
		serves, err := rebuiltServes(candidate)
		if err != nil {
			return domain.ProjectImage{}, false, err
		}
		if serves {
			return candidate, true, nil
		}
	}
	return domain.ProjectImage{}, false, nil
}

func approvedPreparation(image domain.ProjectImage) bool {
	return slices.Equal(image.PreparationCommand, []string{projectimage.PreparationPath})
}
