package cordon

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
)

var ErrInputMismatch = errors.New("cordon: input bytes do not match the admitted file")

func validateInputs(files []runnerio.InputFile, blobs runnerio.InputBlobSource) error {
	if len(files) != 0 && blobs == nil {
		return errors.New("cordon: a launch with input files needs the source of their bytes")
	}
	return ValidateInputs(files)
}

func ValidateInputs(files []runnerio.InputFile) error {
	list := make([]domain.TaskAttachment, len(files))
	for i, f := range files {
		list[i] = domain.TaskAttachment{
			Digest: f.Digest, Name: f.Name, SizeBytes: f.SizeBytes,
			MediaType:        domain.TaskAttachmentMediaOctetStream,
			ClaimedMediaType: string(domain.TaskAttachmentMediaOctetStream),
		}
	}
	if err := domain.ValidateTaskAttachments(list); err != nil {
		return fmt.Errorf("cordon: input files: %w", err)
	}
	return nil
}

func StageInputs(ctx context.Context, dir string, files []runnerio.InputFile, blobs runnerio.InputBlobSource) error {
	if err := validateInputs(files, blobs); err != nil {
		return err
	}
	return stageInputs(ctx, dir, files, blobs)
}

func stageInputs(ctx context.Context, dir string, files []runnerio.InputFile, blobs runnerio.InputBlobSource) error {
	if len(files) == 0 {
		return nil
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return fmt.Errorf("cordon: open the input directory: %w", err)
	}
	defer func() { _ = root.Close() }()
	for _, f := range files {
		if err := stageInput(ctx, root, f, blobs); err != nil {
			return fmt.Errorf("cordon: stage input file %q: %w", f.Name, err)
		}
	}
	return nil
}

func stageInput(ctx context.Context, root *os.Root, f runnerio.InputFile, blobs runnerio.InputBlobSource) error {
	name := filepath.FromSlash(string(f.Name))
	if parent := filepath.Dir(name); parent != "." {
		if err := root.MkdirAll(parent, 0o700); err != nil {
			return err
		}
	}
	out, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o400)
	if err != nil {
		return err
	}
	err = copyInput(ctx, out, f, blobs)
	if closeErr := out.Close(); err == nil {
		err = closeErr
	}
	return err
}

func copyInput(ctx context.Context, w io.Writer, f runnerio.InputFile, blobs runnerio.InputBlobSource) (err error) {
	body, err := blobs.OpenContext(ctx, f.Digest)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, body.Close()) }()
	hash := sha256.New()
	if _, err := io.CopyN(io.MultiWriter(w, hash), body, f.SizeBytes); errors.Is(err, io.EOF) {
		return fmt.Errorf("%w: it is shorter than its admitted size", ErrInputMismatch)
	} else if err != nil {
		return err
	}
	var extra [1]byte
	if n, err := body.Read(extra[:]); n != 0 {
		return fmt.Errorf("%w: it is longer than its admitted size", ErrInputMismatch)
	} else if err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	if contentaddr.Format(hash.Sum(nil)) != string(f.Digest) {
		return fmt.Errorf("%w: it does not hash to its digest", ErrInputMismatch)
	}
	return nil
}

type probeInputBody []byte

func (b probeInputBody) OpenContext(context.Context, domain.Digest) (io.ReadCloser, error) {
	return io.NopCloser(bytes.NewReader(b)), nil
}

const probeInputName domain.TaskAttachmentName = "task/conformance.txt"

func stageProbeInput(ctx context.Context, dir, nonce string) (file, digest string, err error) {
	body := probeInputBody("freeside conformance input " + nonce + "\n")
	digest = contentaddr.Sum(body)
	staged := runnerio.InputFile{Name: probeInputName, Digest: domain.Digest(digest), SizeBytes: int64(len(body))}
	if err := stageInputs(ctx, dir, []runnerio.InputFile{staged}, body); err != nil {
		return "", "", err
	}
	return filepath.Join(dir, filepath.FromSlash(string(probeInputName))), digest, nil
}
