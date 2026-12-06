package publish

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/publicationrecord"
	"github.com/freeside-ai/freeside/daemon/internal/publicationtext"
)

const identityEncodingVersion = "freeside-publication/v1"

const (
	markerPrefix            = publicationtext.MarkerPrefix
	markerSuffix            = publicationtext.MarkerSuffix
	maxPullRequestBodyBytes = publicationtext.MaxPullRequestBodyBytes
	identityDigestBytes     = publicationtext.IdentityDigestBytes
	identityMarkerBytes     = publicationtext.IdentityMarkerBytes
	maxCandidateBodyBytes   = publicationtext.MaxCandidateBodyBytes
)

type IdentityInput struct {
	Repo            string
	BaseRef         string
	SourceHeadSHA   string
	ArtifactDigests []domain.Digest
	RecipeDigest    *domain.Digest
}

type canonicalIdentity struct {
	Version         string   `json:"version"`
	Repo            string   `json:"repo"`
	BaseRef         string   `json:"base_ref"`
	SourceHeadSHA   string   `json:"source_head_sha"`
	ArtifactDigests []string `json:"artifact_digests"`
	RecipeDigest    *string  `json:"verification_recipe_digest"`
}

type Identity struct {
	digest domain.Digest
}

func DeriveIdentity(in IdentityInput) (Identity, error) {
	if in.Repo == "" {
		return Identity{}, errors.New("identity: empty repository")
	}
	if in.BaseRef == "" {
		return Identity{}, errors.New("identity: empty base ref")
	}
	if in.SourceHeadSHA == "" {
		return Identity{}, errors.New("identity: empty source head sha")
	}
	if len(in.ArtifactDigests) == 0 {
		return Identity{}, errors.New("identity: no artifact digests")
	}
	digests := make([]string, len(in.ArtifactDigests))
	for i, d := range in.ArtifactDigests {
		if d == "" {
			return Identity{}, errors.New("identity: empty artifact digest")
		}
		digests[i] = string(d)
	}
	slices.Sort(digests)
	for i := 1; i < len(digests); i++ {
		if digests[i] == digests[i-1] {
			return Identity{}, fmt.Errorf("identity: duplicate artifact digest %s", digests[i])
		}
	}
	var recipe *string
	if in.RecipeDigest != nil {
		if *in.RecipeDigest == "" {
			return Identity{}, errors.New("identity: empty recipe digest")
		}
		r := string(*in.RecipeDigest)
		recipe = &r
	}
	enc, err := json.Marshal(canonicalIdentity{
		Version:         identityEncodingVersion,
		Repo:            in.Repo,
		BaseRef:         in.BaseRef,
		SourceHeadSHA:   in.SourceHeadSHA,
		ArtifactDigests: digests,
		RecipeDigest:    recipe,
	})
	if err != nil {
		return Identity{}, fmt.Errorf("identity: encode canonical form: %w", err)
	}
	sum := sha256.Sum256(enc)
	return Identity{digest: domain.Digest(contentaddr.Format(sum[:]))}, nil
}

func (id Identity) Digest() domain.Digest { return id.digest }

func (id Identity) BranchName() string {
	return publicationrecord.BranchName(id.digest)
}

func (id Identity) Marker() string {
	return markerPrefix + string(id.digest) + markerSuffix
}

func ParseMarker(body string) (domain.Digest, bool) {
	var found domain.Digest
	for line := range strings.Lines(body) {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, markerPrefix) || !strings.HasSuffix(line, markerSuffix) {
			continue
		}
		raw := line[len(markerPrefix) : len(line)-len(markerSuffix)]
		if !validIdentityDigest(raw) {
			return "", false
		}
		if found != "" && found != domain.Digest(raw) {
			return "", false
		}
		found = domain.Digest(raw)
	}
	return found, found != ""
}

func ValidateCandidateBody(body string) error { return publicationtext.ValidateCandidateBody(body) }

func validIdentityDigest(raw string) bool {
	return contentaddr.Valid(raw)
}
