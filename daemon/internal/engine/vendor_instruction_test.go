package engine

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func claudeInstructions(path string) VendorInstructionConfig {
	return VendorInstructionConfig{
		Vendor:   domain.AgentVendorClaude,
		Delivery: domain.VendorInstructionDeliveryAppendFile,
		HostPath: path,
	}
}

func TestSnapshotVendorInstructionsRecordsExactBytesOrExplicitAbsence(t *testing.T) {
	t.Parallel()
	missing := filepath.Join(t.TempDir(), "missing-CLAUDE.md")
	absent, body, err := snapshotVendorInstructions(
		t.Context(), claudeInstructions(missing),
	)
	if err != nil {
		t.Fatal(err)
	}
	if absent.Vendor != domain.AgentVendorClaude || absent.Digest != nil || body != nil {
		t.Fatalf("absent snapshot = %+v, body %q", absent, body)
	}

	path := filepath.Join(t.TempDir(), "CLAUDE.md")
	want := []byte("# Exact host instructions\n")
	if err := os.WriteFile(path, want, 0o600); err != nil {
		t.Fatal(err)
	}
	present, body, err := snapshotVendorInstructions(
		t.Context(), claudeInstructions(path),
	)
	if err != nil {
		t.Fatal(err)
	}
	if present.Digest == nil || !bytes.Equal(body, want) {
		t.Fatalf("present snapshot = %+v, body %q", present, body)
	}
	body[0] = '!'
	replayed, _, err := snapshotVendorInstructions(
		t.Context(), claudeInstructions(path),
	)
	if err != nil {
		t.Fatal(err)
	}
	if replayed.Digest == nil || *replayed.Digest != *present.Digest {
		t.Fatal("caller mutation changed the source or its content identity")
	}
}

func TestSnapshotVendorInstructionsUsesPositionedReadsFromUnlinkedDescriptor(t *testing.T) {
	t.Parallel()
	want := []byte("# Immutable host instructions\n")
	path := filepath.Join(t.TempDir(), "CLAUDE.md")
	if err := os.WriteFile(path, want, 0o400); err != nil {
		t.Fatal(err)
	}
	file, err := os.Open(path) //nolint:gosec // test-owned descriptor fixture
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close() //nolint:errcheck // test descriptor cleanup
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if _, err := file.Seek(0, 2); err != nil {
		t.Fatal(err)
	}
	descriptorPath := fmt.Sprintf("/dev/fd/%d", file.Fd())
	for range 2 {
		_, got, err := snapshotVendorInstructions(
			t.Context(), claudeInstructions(descriptorPath),
		)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, want) {
			t.Fatalf("instruction bytes = %q, want %q", got, want)
		}
	}
}

func TestSnapshotVendorInstructionsCarriesCodexAppendFileBinding(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "missing-AGENTS.md")
	snapshot, body, err := snapshotVendorInstructions(t.Context(), VendorInstructionConfig{
		Vendor:   domain.AgentVendorCodex,
		Delivery: domain.VendorInstructionDeliveryAppendFile,
		HostPath: path,
	})
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.Vendor != domain.AgentVendorCodex ||
		snapshot.Delivery != domain.VendorInstructionDeliveryAppendFile ||
		snapshot.Digest != nil || body != nil {
		t.Fatalf("Codex absent snapshot = %+v, body %q", snapshot, body)
	}
}

func TestSnapshotVendorInstructionsRejectsForbiddenHostInputAlias(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	auth := filepath.Join(dir, "auth.json")
	instructions := filepath.Join(dir, "AGENTS.md")
	if err := os.WriteFile(auth, []byte("credential material"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(auth, instructions); err != nil {
		t.Fatal(err)
	}
	_, _, err := snapshotVendorInstructions(t.Context(), VendorInstructionConfig{
		Vendor: domain.AgentVendorCodex, Delivery: domain.VendorInstructionDeliveryAppendFile,
		HostPath: instructions, ForbiddenHostPaths: []string{auth},
	})
	if err == nil {
		t.Fatal("instruction snapshot accepted the auth snapshot inode")
	}
}

func TestPinnedForbiddenHostInputsRejectPathReplacement(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	auth := filepath.Join(dir, "auth.json")
	replacement := filepath.Join(dir, "auth.replacement.json")
	if err := os.WriteFile(auth, []byte("original credential material"), 0o600); err != nil {
		t.Fatal(err)
	}
	inputs, err := pinForbiddenHostInputs([]string{auth})
	if err != nil {
		t.Fatal(err)
	}
	defer closePinnedForbiddenHostInputs(inputs)
	if err := os.WriteFile(replacement, []byte("rotated credential material"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(replacement, auth); err != nil {
		t.Fatal(err)
	}
	if err := revalidatePinnedForbiddenHostInputs(inputs); err == nil {
		t.Fatal("forbidden input replacement was accepted")
	}
}

func TestSnapshotVendorInstructionsDereferencesOnce(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	firstPath := filepath.Join(dir, "first.md")
	secondPath := filepath.Join(dir, "second.md")
	link := filepath.Join(dir, "CLAUDE.md")
	first := []byte("first target\n")
	second := []byte("second target\n")
	if err := os.WriteFile(firstPath, first, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(secondPath, second, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(firstPath, link); err != nil {
		t.Fatal(err)
	}

	snapshot, body, err := snapshotVendorInstructions(
		t.Context(), claudeInstructions(link),
	)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secondPath, link); err != nil {
		t.Fatal(err)
	}
	if snapshot.Digest == nil || !bytes.Equal(body, first) {
		t.Fatal("retargeting the configured symlink changed the admitted snapshot")
	}
}

func TestSnapshotVendorInstructionsRejectsInvalidSourceStates(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	dangling := filepath.Join(dir, "dangling")
	if err := os.Symlink(filepath.Join(dir, "absent"), dangling); err != nil {
		t.Fatal(err)
	}
	oversized := filepath.Join(dir, "oversized")
	if err := os.WriteFile(
		oversized, bytes.Repeat([]byte{'x'}, int(domain.MaxVendorInstructionBytes+1)), 0o600,
	); err != nil {
		t.Fatal(err)
	}
	unreadable := filepath.Join(dir, "unreadable")
	if err := os.WriteFile(unreadable, []byte("private\n"), 0o000); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name string
		path string
	}{
		{"dangling symlink", dangling},
		{"directory", dir},
		{"oversized", oversized},
	}
	if os.Geteuid() != 0 {
		cases = append(cases, struct {
			name string
			path string
		}{"unreadable", unreadable})
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, _, err := snapshotVendorInstructions(
				t.Context(), claudeInstructions(tc.path),
			); err == nil {
				t.Fatal("snapshot accepted an invalid source")
			}
		})
	}
}

func TestSnapshotVendorInstructionsHonorsCancellation(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, _, err := snapshotVendorInstructions(
		ctx, claudeInstructions(filepath.Join(t.TempDir(), "missing")),
	)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("snapshot = %v, want %v", err, context.Canceled)
	}
}

func TestSnapshotVendorInstructionsRefusesAFIFOWithoutBlocking(t *testing.T) {
	t.Parallel()
	fifo := filepath.Join(t.TempDir(), "CLAUDE.md")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, _, err := snapshotVendorInstructions(t.Context(), claudeInstructions(fifo))
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("snapshot accepted a FIFO")
		}
	case <-time.After(10 * time.Second):
		if writer, err := syscall.Open(fifo, syscall.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
			_ = syscall.Close(writer)
		}
		t.Fatalf("snapshot blocked opening a FIFO with no writer, then returned %v", <-done)
	}
}
