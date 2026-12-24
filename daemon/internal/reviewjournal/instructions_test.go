package reviewjournal

import (
	"bytes"
	"context"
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

func testReviewInstructionClosure(t *testing.T) (testReviewInstructionArtifacts, exec.ReviewInstructionBinding, []byte) {
	t.Helper()
	host, repository := []byte("operator rules\n"), []byte("repository rules\n")
	bundle, binding, err := exec.ComposeCodexReviewInstructions(
		exec.ReviewHostInstructionInput{Present: true, Body: host},
		[]exec.ReviewInstructionSourceInput{{Path: "AGENTS.md", Body: repository}},
	)
	if err != nil {
		t.Fatal(err)
	}
	return testReviewInstructionArtifacts{
		*binding.HostDigest:                 host,
		binding.RepositorySources[0].Digest: repository,
		binding.ResultDigest:                bundle,
	}, binding, bundle
}

func TestReconstructReviewInstructionsRebuildsTheClosure(t *testing.T) {
	t.Parallel()
	artifacts, binding, bundle := testReviewInstructionClosure(t)
	got, class, err := ReconstructReviewInstructions(t.Context(), artifacts, binding)
	if err != nil || class != "" || !bytes.Equal(got, bundle) || digestBody(got) != binding.ResultDigest {
		t.Fatalf("reconstructed instructions = %q, %q, %v", got, class, err)
	}

	repository := artifacts[binding.RepositorySources[0].Digest]
	delete(artifacts, binding.RepositorySources[0].Digest)
	if got, class, err := ReconstructReviewInstructions(t.Context(), artifacts, binding); err == nil ||
		got != nil || class != domain.ReviewFailureContradiction {
		t.Fatalf("missing repository source artifact = %q, %q, %v", got, class, err)
	}
	artifacts[binding.RepositorySources[0].Digest] = repository
	artifacts[binding.ResultDigest] = []byte("tampered result")
	if got, class, err := ReconstructReviewInstructions(t.Context(), artifacts, binding); err == nil ||
		got != nil || class != domain.ReviewFailureContradiction {
		t.Fatalf("tampered result artifact = %q, %q, %v", got, class, err)
	}
}

func TestReconstructReviewInstructionsKeepsReadFailuresTransient(t *testing.T) {
	t.Parallel()
	openIO := &os.PathError{Op: "open", Path: "artifact", Err: syscall.EIO}
	for _, tc := range []struct {
		name string
		want error
		fail func([]byte) (io.ReadCloser, error)
	}{
		{"open I/O", openIO, func([]byte) (io.ReadCloser, error) { return nil, openIO }},
		{"read I/O", syscall.EIO, func([]byte) (io.ReadCloser, error) {
			return testReviewInstructionReadCloser{Reader: &testReviewInstructionBodyErrorReader{err: syscall.EIO}}, nil
		}},
		{"close I/O", syscall.EIO, func(body []byte) (io.ReadCloser, error) {
			return testReviewInstructionReadCloser{Reader: bytes.NewReader(body), closeErr: syscall.EIO}, nil
		}},
		{"cancellation", context.Canceled, func([]byte) (io.ReadCloser, error) { return nil, context.Canceled }},
		{"deadline", context.DeadlineExceeded, func([]byte) (io.ReadCloser, error) { return nil, context.DeadlineExceeded }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			artifacts, binding, _ := testReviewInstructionClosure(t)
			failing := testReviewInstructionArtifactsFunc(func(digest domain.Digest) (io.ReadCloser, error) {
				return tc.fail(artifacts[digest])
			})
			got, class, err := ReconstructReviewInstructions(t.Context(), failing, binding)
			if got != nil || class != domain.ReviewFailureTransient || !errors.Is(err, tc.want) {
				t.Fatalf("read failure = %q, %q, %v", got, class, err)
			}
		})
	}
}

func TestSameReviewInstructionBindingComparesEveryBoundField(t *testing.T) {
	t.Parallel()
	_, binding, _ := testReviewInstructionClosure(t)
	host := domain.Digest("sha256:" + strings.Repeat("e", 64))
	binding.HostDigest = &host
	same := binding
	sameHost := host
	same.HostDigest = &sameHost
	same.RepositorySources = slices.Clone(binding.RepositorySources)
	if !SameReviewInstructionBinding(binding, same) {
		t.Fatal("equal bindings compared unequal")
	}
	other := domain.Digest("sha256:" + strings.Repeat("f", 64))
	for name, change := range map[string]func(*exec.ReviewInstructionBinding){
		"host digest":         func(b *exec.ReviewInstructionBinding) { b.HostDigest = &other },
		"no host digest":      func(b *exec.ReviewInstructionBinding) { b.HostDigest = nil },
		"composition version": func(b *exec.ReviewInstructionBinding) { b.CompositionVersion += "-other" },
		"result digest":       func(b *exec.ReviewInstructionBinding) { b.ResultDigest = other },
		"repository sources": func(b *exec.ReviewInstructionBinding) {
			b.RepositorySources = b.RepositorySources[:len(b.RepositorySources)-1]
		},
	} {
		changed := same
		change(&changed)
		if SameReviewInstructionBinding(binding, changed) {
			t.Errorf("bindings with a different %s compared equal", name)
		}
	}
}
