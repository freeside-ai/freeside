package domain

import (
	"fmt"
	"strings"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
)

type ManualSubmission struct {
	Identity            string
	ProjectID           ProjectID
	SourceArtifactID    ArtifactID
	SourceDigest        Digest
	RequestDigest       Digest
	ImplementationRunID RunID
	TaskLines           []TaskLineChoice
}

func (s ManualSubmission) SameRequest(other ManualSubmission) bool {
	return s.Identity == other.Identity && s.ProjectID == other.ProjectID &&
		s.SourceArtifactID == other.SourceArtifactID && s.SourceDigest == other.SourceDigest &&
		s.RequestDigest == other.RequestDigest && s.ImplementationRunID == other.ImplementationRunID
}

func (s ManualSubmission) Validate() error {
	if (!strings.HasPrefix(s.Identity, "client:") && !strings.HasPrefix(s.Identity, "cli:") &&
		!strings.HasPrefix(s.Identity, "daemon:")) ||
		strings.HasSuffix(s.Identity, ":") || s.ProjectID == "" || s.SourceArtifactID == "" || s.ImplementationRunID == "" {
		return fmt.Errorf("manual submission: %w", ErrEmptyID)
	}
	if !contentaddr.Valid(string(s.SourceDigest)) || !contentaddr.Valid(string(s.RequestDigest)) {
		return fmt.Errorf("manual submission: %w", ErrInvalidDigest)
	}
	if err := ValidateRecordedTaskLines(s.TaskLines); err != nil {
		return fmt.Errorf("manual submission: %w", err)
	}
	return nil
}
