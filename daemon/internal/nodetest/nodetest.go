package nodetest

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/procbound"
)

func Path(t testing.TB) string {
	t.Helper()
	path, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not on PATH")
	}
	if err := runs(t.Context(), path); err != nil {
		t.Fatal(err)
	}
	return path
}

func runs(ctx context.Context, path string) error {
	var output bytes.Buffer
	command := exec.CommandContext(ctx, path, "--version")
	command.Stdout = &output
	command.Stderr = &output
	if err := procbound.Run(command, 0); err != nil {
		return fmt.Errorf("node on PATH can't run: %s --version: %w: %s", path, err, bytes.TrimSpace(output.Bytes()))
	}
	return nil
}
