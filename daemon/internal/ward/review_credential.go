package ward

import (
	"bytes"
	"fmt"
	"io"
	"time"
)

type ReviewCredential struct {
	body []byte
}

func NewReviewCredential(body []byte) ReviewCredential {
	return ReviewCredential{body: bytes.Clone(body)}
}

const redactedReviewBody = "[review credential]"

func (ReviewCredential) String() string   { return redactedReviewBody }
func (ReviewCredential) GoString() string { return redactedReviewBody }

func (ReviewCredential) Format(f fmt.State, _ rune) {
	io.WriteString(f, redactedReviewBody) //nolint:errcheck,gosec // fmt.State writes cannot be usefully handled
}

func (ReviewCredential) MarshalText() ([]byte, error) {
	return []byte(redactedReviewBody), nil
}

func readReviewAuth(inputRoot, snapshot string, credential *ReviewCredential) (string, []byte, error) {
	if credential != nil {
		return "", bytes.Clone(credential.body), nil
	}
	return readCodexReviewInput(inputRoot, snapshot, maxCodexAuthSnapshotBytes)
}

func checkReviewCredentialSource(snapshot string, credential *ReviewCredential) error {
	if (snapshot == "") == (credential == nil) {
		return fmt.Errorf("%w: exactly one of a host snapshot and a credential is required", ErrInvalidCodexReviewSpec)
	}
	return nil
}

func admittedReviewAuth(
	provider reviewProvider, inputRoot string, mode CodexAuthMode, snapshot string, credential *ReviewCredential,
) (string, []byte, *time.Time, error) {
	authPath, hostBody, err := readReviewAuth(inputRoot, snapshot, credential)
	if err != nil {
		return "", nil, nil, err
	}
	body, expires, err := provider.inspectAgentAuthSnapshot(mode, hostBody)
	if err != nil {
		return "", nil, nil, err
	}
	return authPath, body, expires, nil
}
