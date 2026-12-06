package ward

import (
	"errors"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

type EnrollmentBootstrap struct {
	Enrollment     domain.ClientEnrollment
	Binding        domain.LeaseGenerationBinding
	EnableIdentity bool
}

var ErrEnrollmentExists = errors.New(
	"client enrollment already exists; replacing its store is re-enroll")
