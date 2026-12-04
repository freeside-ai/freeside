package ward

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

// ReviewCredential is a review credential read for one launch from the
// enrollment generation of an identity the source was not composed with,
// which has no host snapshot (#1981). The body stays in memory for the
// launch: it never reaches the request, the journal, the binding, a log, or
// an error, and only its digest is recorded, as a host snapshot's is.
type ReviewCredential struct {
	body []byte
}

// NewReviewCredential holds a copy of body, so the caller can wipe its own.
func NewReviewCredential(body []byte) ReviewCredential {
	return ReviewCredential{body: bytes.Clone(body)}
}

const redactedReviewBody = "[review credential]"

func (ReviewCredential) String() string   { return redactedReviewBody }
func (ReviewCredential) GoString() string { return redactedReviewBody }

// Format covers every fmt verb, so %d or %x cannot dump the bytes.
func (ReviewCredential) Format(f fmt.State, _ rune) {
	io.WriteString(f, redactedReviewBody) //nolint:errcheck,gosec // fmt.State writes cannot be usefully handled
}

func (ReviewCredential) MarshalText() ([]byte, error) {
	return []byte(redactedReviewBody), nil
}

// readReviewAuth reads the credential a review launch delivers: the body
// read for it from an enrollment generation, or else the host snapshot under
// the input root, re-read at each call so a snapshot that changed between two
// checks is caught. The path is empty for a credential, which has no file.
func readReviewAuth(inputRoot, snapshot string, credential *ReviewCredential) (string, []byte, error) {
	if credential != nil {
		return "", bytes.Clone(credential.body), nil
	}
	return readCodexReviewInput(inputRoot, snapshot, maxCodexAuthSnapshotBytes)
}

type ReviewHome struct {
	EnrollmentID domain.ClientEnrollmentID
	Generation   int
	Volume       string
}

func (h ReviewHome) validate() error {
	if h.EnrollmentID == "" || !cliSafe(string(h.EnrollmentID)) || h.Generation < 1 {
		return fmt.Errorf("%w: the review home names no enrollment generation", ErrInvalidCodexReviewSpec)
	}
	if err := validateHomeVolumeName(h.Volume); err != nil {
		return fmt.Errorf("%w: review home: %w", ErrInvalidCodexReviewSpec, err)
	}
	return nil
}

func checkReviewCredentialSource(
	provider reviewProvider, mode CodexAuthMode, snapshot string, credential *ReviewCredential, home *ReviewHome,
) error {
	switch provider.credentialDelivery() {
	case deliverSnapshot:
		if home != nil {
			return fmt.Errorf("%w: a review home needs a CLI-held provider", ErrInvalidCodexReviewSpec)
		}
		if (snapshot == "") == (credential == nil) {
			return fmt.Errorf("%w: exactly one of a host snapshot and a credential is required", ErrInvalidCodexReviewSpec)
		}
		return nil
	case deliverCLIHeldHome:
		if snapshot != "" || credential != nil || home == nil || mode != CodexAuthCLIHeld {
			return fmt.Errorf("%w: a CLI-held review takes a home and no delivered credential", ErrInvalidCodexReviewSpec)
		}
		return home.validate()
	}
	return fmt.Errorf("%w: the provider names no credential delivery", ErrInvalidCodexReviewSpec)
}

func admittedReviewAuth(
	provider reviewProvider, inputRoot string, mode CodexAuthMode, snapshot string, credential *ReviewCredential,
) (string, []byte, *time.Time, error) {
	switch provider.credentialDelivery() {
	case deliverSnapshot:
		authPath, hostBody, err := readReviewAuth(inputRoot, snapshot, credential)
		if err != nil {
			return "", nil, nil, err
		}
		body, expires, err := provider.inspectAgentAuthSnapshot(mode, hostBody)
		if err != nil {
			return "", nil, nil, err
		}
		return authPath, body, expires, nil
	case deliverCLIHeldHome:
		return "", nil, nil, nil
	}
	return "", nil, nil, errors.New("the provider names no credential delivery")
}

func cloneReviewHome(home *ReviewHome) *ReviewHome {
	if home == nil {
		return nil
	}
	clone := *home
	return &clone
}
