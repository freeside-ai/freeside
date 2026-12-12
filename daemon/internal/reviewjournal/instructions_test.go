package reviewjournal

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
)

type testReviewInstructionBodyErrorReader struct {
	body []byte
	err  error
}

func (r *testReviewInstructionBodyErrorReader) Read(p []byte) (int, error) {
	n := copy(p, r.body)
	r.body = r.body[n:]
	if len(r.body) == 0 {
		return n, r.err
	}
	return n, nil
}

func TestCodexReviewSourceRejectsPersistedV1InstructionReconstruction(t *testing.T) {
	t.Parallel()
	_, binding, err := exec.ComposeCodexReviewInstructions(exec.ReviewHostInstructionInput{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	binding.CompositionVersion = "codex_explicit_bundle_v1"
	_, err = reconstructReviewInstructions(t.Context(), testReviewInstructionArtifacts{}, binding)
	if !errors.Is(err, domain.ErrInvalidReviewCompletionEvidence) {
		t.Fatalf("persisted v1 reconstruction error = %v", err)
	}
}

func TestCodexReviewInstructionMaterializationFailsClosed(t *testing.T) {
	t.Parallel()
	oversized := bytes.Repeat([]byte("x"), int(domain.MaxVendorInstructionBytes)+1)
	var artifacts CodexReviewInstructionArtifacts = testReviewInstructionArtifacts{digestBody(oversized): oversized}
	if _, err := readReviewInstructionArtifact(t.Context(), artifacts, digestBody(oversized)); ClassifyCodexInstructionMaterializationFailure(err) != domain.ReviewFailureContradiction ||
		!errors.Is(err, runnerio.ErrConformance) {
		t.Fatalf("oversized artifact classification = %v", err)
	}
	artifacts = testReviewInstructionArtifactsFunc(
		func(domain.Digest) (io.ReadCloser, error) {
			return testReviewInstructionReadCloser{
				Reader: &testReviewInstructionBodyErrorReader{body: slices.Clone(oversized), err: syscall.EIO},
			}, nil
		},
	)
	if _, err := readReviewInstructionArtifact(t.Context(), artifacts, digestBody(oversized)); ClassifyCodexInstructionMaterializationFailure(err) != domain.ReviewFailureContradiction ||
		!errors.Is(err, runnerio.ErrConformance) {
		t.Fatalf("oversized artifact plus I/O classification = %v", err)
	}

	tamperedDigest := digestBody([]byte("trusted"))
	artifacts = testReviewInstructionArtifactsFunc(
		func(domain.Digest) (io.ReadCloser, error) {
			return testReviewInstructionReadCloser{
				Reader: bytes.NewReader([]byte("tampered")), closeErr: syscall.EIO,
			}, nil
		},
	)
	if _, err := readReviewInstructionArtifact(t.Context(), artifacts, tamperedDigest); ClassifyCodexInstructionMaterializationFailure(err) != domain.ReviewFailureContradiction ||
		!errors.Is(err, runnerio.ErrConformance) {
		t.Fatalf("tampered artifact plus close I/O classification = %v", err)
	}

	_, binding, err := exec.ComposeCodexReviewInstructions(exec.ReviewHostInstructionInput{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	binding.ResultDigest = domain.Digest("sha256:" + strings.Repeat("f", 64))
	artifacts = testReviewInstructionArtifacts{
		binding.ResultDigest: []byte("different persisted result"),
	}
	if _, err := reconstructReviewInstructions(t.Context(), artifacts, binding); ClassifyCodexInstructionMaterializationFailure(err) != domain.ReviewFailureContradiction {
		t.Fatalf("composition divergence classification = %v", err)
	}

	for _, err := range []error{
		errTestReviewInstructionArtifactNotFound,
		errors.New("unknown artifact failure"),
		fmt.Errorf("missing: %w", os.ErrNotExist),
	} {
		if got := ClassifyCodexInstructionMaterializationFailure(err); got != domain.ReviewFailureContradiction {
			t.Fatalf("unrecognized materialization error %v = %q", err, got)
		}
	}
}

func TestCodexReviewInstructionOpenClassification(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{"path I/O", &os.PathError{Op: "open", Path: "artifact", Err: syscall.EIO}, true},
		{"raw I/O", syscall.EMFILE, true},
		{"missing path", &os.PathError{Op: "open", Path: "artifact", Err: syscall.ENOENT}, false},
		{"missing sentinel", os.ErrNotExist, false},
		{"unknown", errors.New("artifact unavailable"), false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := codexReviewInstructionOpenIsOperational(tc.err); got != tc.want {
				t.Fatalf("operational = %v, want %v", got, tc.want)
			}
		})
	}
}
