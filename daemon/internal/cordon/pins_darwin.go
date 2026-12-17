package cordon

import (
	"context"
	"errors"
	"fmt"
	"os"
	osexec "os/exec"
	"syscall"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/procbound"
)

const signatureCheckTimeout = time.Minute

func vendorSignature(team, identifier string) func(string) error {
	requirement := `anchor apple generic and certificate 1[field.1.2.840.113635.100.6.2.6] exists and ` +
		`certificate leaf[field.1.2.840.113635.100.6.1.13] exists and certificate leaf[subject.OU] = "` + team +
		`" and identifier "` + identifier + `"`
	return func(path string) error {
		ctx, cancel := context.WithTimeout(context.Background(), signatureCheckTimeout)
		defer cancel()
		cmd := osexec.CommandContext(ctx, "/usr/bin/codesign", //nolint:gosec // G204: fixed tool, a requirement from a constant team id
			"--verify", "--strict", "-R="+requirement, path)
		err := procbound.Run(cmd, 0)
		var exited *osexec.ExitError
		if err != nil && (ctx.Err() != nil || !errors.As(err, &exited)) {
			return fmt.Errorf("%w: %w", errSignatureUnchecked, err)
		}
		if err != nil {
			return fmt.Errorf("codesign refuses %s for team %s: %w", identifier, team, err)
		}
		return nil
	}
}

func sameChangeTime(a, b os.FileInfo) bool {
	x, okA := a.Sys().(*syscall.Stat_t)
	y, okB := b.Sys().(*syscall.Stat_t)
	return okA && okB && x.Ctimespec == y.Ctimespec
}
