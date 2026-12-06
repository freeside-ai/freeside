package signet

import (
	"bytes"
	"context"
	"fmt"
	"io"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

type EvidenceBlobWriter interface {
	Put(domain.Digest, io.Reader) (bool, error)
}

func PutProposalEvidence(
	ctx context.Context,
	tx *store.WriteTx,
	blobs EvidenceBlobWriter,
	instance domain.ProposalInstance,
) (domain.Artifact, error) {
	if blobs == nil {
		return domain.Artifact{}, ErrAttachmentsUnavailable
	}
	artifact, body, err := instance.EvidenceArtifactBody()
	if err != nil {
		return domain.Artifact{}, err
	}
	if _, err := blobs.Put(artifact.Digest, bytes.NewReader(body)); err != nil {
		return domain.Artifact{}, fmt.Errorf("proposal evidence %q body: %w", instance.ID, err)
	}
	if err := tx.PutArtifact(ctx, artifact); err != nil {
		return domain.Artifact{}, err
	}
	return artifact, nil
}

func (s *Service) evidenceBlobs() EvidenceBlobWriter {
	if s.blobs == nil {
		return nil
	}
	return s.blobs
}

func RestoreProposalEvidence(ctx context.Context, st *store.Store, blobs *BlobStore) (int, error) {
	if blobs == nil {
		return 0, ErrAttachmentsUnavailable
	}
	var evidence []domain.ProposalInstance
	if err := st.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		evidence, err = tx.ListProposalEvidence(ctx)
		return err
	}); err != nil {
		return 0, fmt.Errorf("restore proposal evidence: %w", err)
	}
	written := 0
	for _, instance := range evidence {
		if err := ctx.Err(); err != nil {
			return written, err
		}
		artifact, body, err := instance.EvidenceArtifactBody()
		if err != nil {
			return written, fmt.Errorf("restore proposal evidence %q: %w", instance.ID, err)
		}
		present, err := blobs.Has(artifact.Digest)
		if err != nil {
			return written, fmt.Errorf("restore proposal evidence %q: %w", instance.ID, err)
		}
		if present {
			continue
		}
		created, err := blobs.Put(artifact.Digest, bytes.NewReader(body))
		if err != nil {
			return written, fmt.Errorf("restore proposal evidence %q: %w", instance.ID, err)
		}
		if created {
			written++
		}
	}
	return written, nil
}
