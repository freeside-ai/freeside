package engine

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/importer"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func SplitNonEmpty(value string) []string {
	out := []string{}
	for _, part := range strings.Split(value, ",") {
		if trimmed := strings.TrimSpace(part); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

func ExplicitAllowedPaths(patterns []string) bool {
	if len(patterns) == 0 {
		return false
	}
	if err := importer.ValidatePathPatterns(patterns); err != nil {
		return false
	}
	for _, pattern := range patterns {
		first, _, _ := strings.Cut(pattern, "/")
		if first == "" || first == "." || first == ".." ||
			strings.ContainsAny(first, `*?[\`) {
			return false
		}
	}
	return true
}

func SubmittedPathBoundary(policy domain.ResolvedPolicy) error {
	for _, key := range policy.Keys {
		if key.Key != "paths" {
			continue
		}
		if !ExplicitAllowedPaths(SplitNonEmpty(key.Value)) {
			return fmt.Errorf(
				"resolved policy paths %q are not an explicit declared-path allowlist: %w",
				key.Value, domain.ErrPathBoundaryMismatch,
			)
		}
		return nil
	}
	return fmt.Errorf(
		"resolved policy declares no paths key: %w", domain.ErrPathBoundaryMismatch,
	)
}

func SubmittedEgressPolicy(policy domain.ResolvedPolicy) error {
	if _, err := domain.EgressProfileFromPolicy(policy); err != nil {
		return err
	}
	_, _, err := domain.RegistrySetFromPolicy(policy)
	return err
}

func DeclaredPathScope(keys []domain.PolicyKey) []string {
	return domain.CanonicalDeclaredPaths(domain.ResolvedPolicy{Keys: keys})
}

func SubmissionRunID(
	projectID domain.ProjectID, specDigest, policyDigest, publicationDigest, workUnitDigest domain.Digest,
) domain.RunID {
	bindings := string(projectID) + "\x00" + string(specDigest) + "\x00" +
		string(policyDigest) + "\x00" + string(publicationDigest)
	if workUnitDigest != "" {
		bindings += "\x00" + string(workUnitDigest)
	}
	sum := sha256.Sum256([]byte(bindings))
	return domain.RunID("run-" + hex.EncodeToString(sum[:]))
}

func ManualSubmissionRunID(identity string, projectID domain.ProjectID, source, policy, publication, workUnit domain.Digest) domain.RunID {
	legacy := SubmissionRunID(projectID, source, policy, publication, workUnit)
	sum := sha256.Sum256([]byte("freeside.manual-submission/v1\x00" + identity + "\x00" + string(legacy)))
	return domain.RunID("run-" + hex.EncodeToString(sum[:]))
}

func SubmissionArtifact(
	role domain.ArtifactKind, digest domain.Digest, mediaType domain.EvidenceMediaType, sizeBytes int64,
) (domain.Artifact, error) {
	hexDigits := string(digest[len("sha256:"):])
	return domain.NewArtifact(domain.ArtifactInput{
		ID:     domain.ArtifactID("artifact-" + string(role) + "-" + hexDigits),
		Type:   role,
		Digest: digest,
		Provenance: domain.Provenance{
			ProducerClass:        domain.ProducerDaemon,
			ProducerInvocationID: domain.InvocationID("submit-" + string(role) + "-" + hexDigits),
			HeadBinding:          domain.HeadIndependent,
			SensitivityClass:     domain.SensitivityNormal,
		},
		Metadata: domain.EvidenceMetadata{
			MediaType: mediaType, SizeBytes: sizeBytes, CreatedAt: time.Now().UTC(),
			Source: domain.EvidenceSourceRun, Availability: domain.EvidenceAvailable,
		},
	}, nil)
}

func RegisterSubmissionArtifact(ctx context.Context, tx *store.WriteTx, a domain.Artifact) error {
	existing, err := tx.GetArtifact(ctx, a.ID)
	if errors.Is(err, store.ErrNotFound) {
		return tx.PutArtifact(ctx, a)
	}
	if err != nil {
		return err
	}
	if existing.Digest != a.Digest {
		return fmt.Errorf("artifact %s digest %s, existing row %s: %w",
			a.ID, a.Digest, existing.Digest, store.ErrImmutableConflict)
	}
	return nil
}
