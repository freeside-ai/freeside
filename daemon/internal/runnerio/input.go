package runnerio

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

const InputFilesTarget = "/var/lib/freeside/inputs"

var ErrInputBlobMismatch = errors.New("ward input bytes do not match the admitted manifest")

type InputFile struct {
	Name      domain.TaskAttachmentName
	Digest    domain.Digest
	SizeBytes int64
}

type InputBlobSource interface {
	OpenContext(ctx context.Context, digest domain.Digest) (io.ReadCloser, error)
}

func ValidateInputFiles(files []InputFile) error {
	list := make([]domain.TaskAttachment, len(files))
	for i, f := range files {
		list[i] = domain.TaskAttachment{
			Digest: f.Digest, Name: f.Name, SizeBytes: f.SizeBytes,
			MediaType:        domain.TaskAttachmentMediaOctetStream,
			ClaimedMediaType: string(domain.TaskAttachmentMediaOctetStream),
		}
	}
	if err := domain.ValidateTaskAttachments(list); err != nil {
		return fmt.Errorf("%w: input files: %w", ErrInvalidHandoffSpec, err)
	}
	return nil
}
