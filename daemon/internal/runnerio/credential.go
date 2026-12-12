package runnerio

import (
	"errors"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

var (
	ErrCredentialStoreAbsent = errors.New("credential store is absent")
	ErrLeaseWindowEnded      = errors.New("auth store mutation lease window already ended")
	ErrEnrollmentExists      = errors.New(
		"client enrollment already exists; replacing its store is re-enroll")
)

type EnrollmentBootstrap struct {
	Enrollment     domain.ClientEnrollment
	Binding        domain.LeaseGenerationBinding
	EnableIdentity bool
}

type SetupTokenRead struct {
	Token       SetupToken
	TreeDigest  domain.Digest
	TokenDigest domain.Digest
}

type SetupTokenIntegrity struct {
	TreeDigest  domain.Digest
	TokenDigest domain.Digest
	Truncated   bool
}
