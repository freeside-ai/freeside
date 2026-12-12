package reviewjournal

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"slices"
	"syscall"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
)

type CodexReviewInstructionArtifacts interface {
	Open(domain.Digest) (io.ReadCloser, error)
}

func reconstructReviewInstructions(
	ctx context.Context,
	artifacts CodexReviewInstructionArtifacts,
	binding exec.ReviewInstructionBinding,
) ([]byte, error) {
	if err := binding.Validate(); err != nil {
		return nil, err
	}
	host := exec.ReviewHostInstructionInput{Present: binding.HostDigest != nil}
	if binding.HostDigest != nil {
		body, err := readReviewInstructionArtifact(ctx, artifacts, *binding.HostDigest)
		if err != nil {
			return nil, fmt.Errorf("load review host instructions: %w", err)
		}
		host.Body = body
	}
	sources := make([]exec.ReviewInstructionSourceInput, len(binding.RepositorySources))
	for i, source := range binding.RepositorySources {
		body, err := readReviewInstructionArtifact(ctx, artifacts, source.Digest)
		if err != nil {
			return nil, fmt.Errorf(
				"load review repository instructions %q: %w", source.Path, err)
		}
		sources[i] = exec.ReviewInstructionSourceInput{Path: source.Path, Body: body}
	}
	reconstructed, gotBinding, err := exec.ComposeCodexReviewInstructions(host, sources)
	if err != nil || !sameReviewInstructionBinding(gotBinding, binding) {
		return nil, errors.Join(
			err, errors.New("reconstructed review instructions diverge from request authority"))
	}
	persisted, err := readReviewInstructionArtifact(ctx, artifacts, binding.ResultDigest)
	if err != nil {
		return nil, fmt.Errorf("load persisted review instruction result: %w", err)
	}
	if !slices.Equal(persisted, reconstructed) {
		return nil, errors.New("persisted review instruction result is invalid")
	}
	return reconstructed, nil
}

func readReviewInstructionArtifact(
	ctx context.Context, artifacts CodexReviewInstructionArtifacts, digest domain.Digest,
) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	reader, err := artifacts.Open(digest)
	if err != nil {
		if codexReviewInstructionOpenIsOperational(err) {
			return nil, errors.Join(ErrCodexReviewOperational, err)
		}
		return nil, err
	}
	body, readErr := io.ReadAll(io.LimitReader(reader, domain.MaxVendorInstructionBytes+1))
	closeErr := reader.Close()
	if int64(len(body)) > domain.MaxVendorInstructionBytes {
		return nil, fmt.Errorf("review instruction artifact exceeds the byte limit: %w", runnerio.ErrConformance)
	}
	if readErr != nil {
		return nil, errors.Join(ErrCodexReviewOperational, readErr, closeErr)
	}
	sum := sha256.Sum256(body)
	if domain.Digest(contentaddr.Format(sum[:])) != digest {
		return nil, fmt.Errorf("review instruction artifact does not match its digest: %w", runnerio.ErrConformance)
	}
	if closeErr != nil {
		return nil, errors.Join(ErrCodexReviewOperational, closeErr)
	}
	return body, nil
}

func codexReviewInstructionOpenIsOperational(err error) bool {
	if errors.Is(err, fs.ErrNotExist) {
		return false
	}
	var pathErr *fs.PathError
	if errors.As(err, &pathErr) {
		return true
	}
	var errno syscall.Errno
	return errors.As(err, &errno)
}

func ClassifyCodexInstructionMaterializationFailure(err error) domain.ReviewFailureClass {
	if errors.Is(err, ErrCodexReviewOperational) || errors.Is(err, context.Canceled) ||
		errors.Is(err, context.DeadlineExceeded) {
		return domain.ReviewFailureTransient
	}
	return domain.ReviewFailureContradiction
}

func sameReviewInstructionBinding(a, b exec.ReviewInstructionBinding) bool {
	hostEqual := a.HostDigest == nil && b.HostDigest == nil ||
		a.HostDigest != nil && b.HostDigest != nil && *a.HostDigest == *b.HostDigest
	return hostEqual && a.CompositionVersion == b.CompositionVersion &&
		a.ResultDigest == b.ResultDigest && slices.Equal(a.RepositorySources, b.RepositorySources)
}
