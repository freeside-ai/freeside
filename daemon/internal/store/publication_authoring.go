package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

const putPublicationAuthoringSQL = `
INSERT INTO publication_authorings
    (content_digest, run_id, created_at, body_digest, body)
VALUES (?, ?, ?, ?, ?)
ON CONFLICT (content_digest) DO NOTHING`

const selectPublicationAuthoringColumns = `content_digest, run_id, created_at, body_digest, body`

func (tx *ReadTx) gatePublicationAuthoring(
	ctx context.Context, artifact domain.PublicationAuthoring,
) error {
	for _, ref := range artifact.EvidenceRefs {
		evidence, err := tx.GetArtifact(ctx, ref.ArtifactID)
		if err != nil {
			return fmt.Errorf("publication authoring evidence %q: %w", ref.ArtifactID, err)
		}
		if evidence.Digest != ref.Digest {
			return fmt.Errorf("publication authoring evidence %q digest %q, stored %q: %w",
				ref.ArtifactID, ref.Digest, evidence.Digest, domain.ErrPublicationAuthoringInconsistent)
		}
		if !evidence.PublishEligible {
			return fmt.Errorf("publication authoring evidence %q is not publish-eligible: %w",
				ref.ArtifactID, domain.ErrPublicationAuthoringInconsistent)
		}
		if evidence.Provenance.SensitivityClass.MoreRestrictiveThan(artifact.SensitivityClass) {
			return fmt.Errorf("publication authoring evidence %q class %q more restrictive than target %q: %w",
				ref.ArtifactID, evidence.Provenance.SensitivityClass, artifact.SensitivityClass,
				domain.ErrPublicationAuthoringInconsistent)
		}
	}
	return nil
}

func (tx *WriteTx) PutPublicationAuthoring(
	ctx context.Context, artifact domain.PublicationAuthoring,
) error {
	if err := artifact.Validate(); err != nil {
		return fmt.Errorf("put publication authoring %q: %w", artifact.Digest, err)
	}
	if err := tx.gatePublicationAuthoring(ctx, artifact); err != nil {
		return fmt.Errorf("put publication authoring %q gate: %w", artifact.Digest, err)
	}
	encoded, err := artifact.Encode()
	if err != nil {
		return fmt.Errorf("put publication authoring %q: %w", artifact.Digest, err)
	}
	body := string(encoded)
	if err := tx.putImmutable(ctx, putPublicationAuthoringSQL,
		[]any{artifact.Digest, artifact.RunID, formatTime(artifact.CreatedAt), reviewBodyDigest(body), body},
		`SELECT body_digest || body FROM publication_authorings WHERE content_digest = ?`,
		[]any{artifact.Digest}, reviewBodyAuthority(body)); err != nil {
		return fmt.Errorf("put publication authoring %q run %q: %w", artifact.Digest, artifact.RunID, err)
	}
	return nil
}

type publicationAuthoringRow struct {
	contentDigest string
	runID         string
	createdAt     string
	bodyDigest    string
	body          []byte
}

func scanPublicationAuthoringRow(sc scanner) (publicationAuthoringRow, error) {
	var row publicationAuthoringRow
	err := sc.Scan(&row.contentDigest, &row.runID, &row.createdAt, &row.bodyDigest, &row.body)
	return row, err
}

func (tx *ReadTx) reconstructPublicationAuthoring(
	ctx context.Context, row publicationAuthoringRow,
) (domain.PublicationAuthoring, error) {
	if row.bodyDigest != reviewBodyDigest(string(row.body)) {
		return domain.PublicationAuthoring{}, errRowInconsistent
	}
	artifact, err := domain.DecodePublicationAuthoring(row.body)
	if err != nil {
		return domain.PublicationAuthoring{}, err
	}
	if string(artifact.Digest) != row.contentDigest ||
		string(artifact.RunID) != row.runID ||
		formatTime(artifact.CreatedAt) != row.createdAt {
		return domain.PublicationAuthoring{}, errRowInconsistent
	}
	if err := tx.gatePublicationAuthoring(ctx, artifact); err != nil {
		return domain.PublicationAuthoring{}, err
	}
	return artifact, nil
}

func (tx *ReadTx) GetPublicationAuthoring(
	ctx context.Context, digest domain.Digest,
) (domain.PublicationAuthoring, error) {
	row, err := scanPublicationAuthoringRow(tx.tx.QueryRowContext(ctx,
		`SELECT `+selectPublicationAuthoringColumns+
			` FROM publication_authorings WHERE content_digest = ?`, digest))
	if err != nil {
		return domain.PublicationAuthoring{}, fmt.Errorf("get publication authoring %q: %w", digest, notFoundOr(err))
	}
	artifact, err := tx.reconstructPublicationAuthoring(ctx, row)
	if err != nil {
		return domain.PublicationAuthoring{}, fmt.Errorf("get publication authoring %q: %w", digest, err)
	}
	return artifact, nil
}

func (tx *ReadTx) ListPublicationAuthoringsForRun(
	ctx context.Context, runID domain.RunID,
) ([]domain.PublicationAuthoring, error) {
	rows, err := tx.tx.QueryContext(ctx,
		`SELECT `+selectPublicationAuthoringColumns+
			` FROM publication_authorings WHERE run_id = ?`, runID)
	if err != nil {
		return nil, fmt.Errorf("list publication authorings %q: %w", runID, err)
	}
	var raw []publicationAuthoringRow
	for rows.Next() {
		row, err := scanPublicationAuthoringRow(rows)
		if err != nil {
			_ = rows.Close()
			return nil, fmt.Errorf("list publication authorings %q row %d: %w", runID, len(raw)+1, err)
		}
		raw = append(raw, row)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, fmt.Errorf("list publication authorings %q: %w", runID, err)
	}
	out := make([]domain.PublicationAuthoring, 0, len(raw))
	for i, row := range raw {
		artifact, err := tx.reconstructPublicationAuthoring(ctx, row)
		if err != nil {
			return nil, fmt.Errorf("list publication authorings %q row %d: %w", runID, i+1, err)
		}
		out = append(out, artifact)
	}
	slices.SortFunc(out, func(a, b domain.PublicationAuthoring) int {
		if c := a.CreatedAt.Compare(b.CreatedAt); c != 0 {
			return c
		}
		return strings.Compare(string(a.Digest), string(b.Digest))
	})
	return out, nil
}
