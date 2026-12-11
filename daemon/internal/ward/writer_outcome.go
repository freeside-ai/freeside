package ward

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

var ErrWriterFailed = errors.New("writer process failed")

const maxWriterOutcomeProofBytes = 256

func (b *Backend) observeWriterOutcome(
	ctx context.Context,
	hs HandoffSpec,
	names handoffNames,
	st *runState,
) (int, error) {
	spec := buildWriterOutcomeObserverSpec(b.cfg, hs, names, st.ownershipLabel)
	var status int
	proofChecked := false
	err := b.runtimeOps.runHelperRole(ctx, helperRole{
		spec: spec, label: "writer-outcome observer", claim: &st.writerObserver, owner: st.ownershipLabel,
		check: CheckWriterTermination, class: hs.Class, timeout: b.cfg.SeedTimeout,
		verify: func(rep InspectReport) error {
			return verifySeedRoleAllowlist(
				rep, spec, names.Workspace, b.cfg.WorkspaceTarget, CheckWriterTermination,
			)
		},
		readProof: func(ctx context.Context) ([]byte, error) {
			read, err := b.readWriterOutcomeProof(
				ctx, hs, names.WriterObserver, st.ownershipLabel.Value, st,
			)
			if err == nil {
				status = read
			}
			return nil, err
		},
		checkProof: func([]byte) error {
			if status != 0 {
				if b.cfg.Journal != nil {
					st.preserveForRecovery, st.leaveJournalOpen = true, true
					if err := b.cfg.Journal.MarkWriterFailed(ctx, hs.RunID, status); err != nil {
						return errors.Join(ErrWriterFailed, err)
					}
					st.preserveForRecovery, st.leaveJournalOpen = false, false
				}
				st.writerFailureStatus = &status
			}
			proofChecked = true
			return nil
		},
	})
	if err != nil {
		if proofChecked {
			return 0, writerObservationError(status, err)
		}
		return 0, err
	}
	return status, nil
}

func writerObservationError(status int, err error) error {
	if status != 0 {
		return errors.Join(ErrWriterFailed, err)
	}
	return err
}

func (b *Backend) readWriterOutcomeProof(
	ctx context.Context,
	hs HandoffSpec,
	id, nonce string,
	st *runState,
) (int, error) {
	dir, err := os.MkdirTemp(b.cfg.ScratchParent, "freeside-handoff-"+hs.RunID+"-writer-")
	if err != nil {
		return 0, failw(CheckWriterTermination, err, "create writer-outcome proof directory: %v", err)
	}
	st.writerArchiveDir = dir
	defer func() {
		_ = os.RemoveAll(dir)
		st.writerArchiveDir = ""
	}()
	tarPath := filepath.Join(dir, "observer.tar")
	if err := b.materializeRootFS(ctx, id, tarPath, CheckWriterTermination); err != nil {
		return 0, err
	}
	f, err := os.Open(tarPath) //nolint:gosec // gate-owned fresh temp path
	if err != nil {
		return 0, failw(CheckWriterTermination, err, "open writer-outcome proof: %v", err)
	}
	defer f.Close() //nolint:errcheck // read-only temp handle
	data, found, err := extractArchiveRegularFile(
		f, writerOutcomeProofPath, maxWriterOutcomeProofBytes,
	)
	if err != nil {
		return 0, failw(CheckWriterTermination, err, "read writer-outcome proof: %v", err)
	}
	if !found {
		return 0, failf(CheckWriterTermination, "writer produced no outcome marker")
	}
	status, err := verifyWriterOutcomeProof(data, nonce)
	if err != nil {
		return 0, err
	}
	if status != 0 {
		if err := b.captureFailureEvidence(ctx, hs, st, f, status); err != nil {
			return 0, errors.Join(ErrWriterFailed, err)
		}
	}
	return status, nil
}

func verifyWriterOutcomeProof(data []byte, nonce string) (int, error) {
	if len(data) == 0 || data[len(data)-1] != '\n' ||
		strings.Count(string(data), "\n") != 1 {
		return 0, failf(CheckWriterTermination, "writer outcome marker is malformed")
	}
	line := strings.TrimSuffix(string(data), "\n")
	gotNonce, statusText, ok := strings.Cut(line, " ")
	if !ok || gotNonce != nonce || statusText == "" ||
		strings.ContainsAny(statusText, " \t\r") {
		return 0, failf(CheckWriterTermination, "writer outcome marker is malformed or stale")
	}
	status, err := strconv.Atoi(statusText)
	if err != nil || status < 0 || status > 255 ||
		strconv.Itoa(status) != statusText {
		return 0, failf(CheckWriterTermination, "writer outcome status is invalid")
	}
	return status, nil
}

type writerFailure struct {
	status int
}

func (e *writerFailure) Error() string {
	return fmt.Sprintf("%v (status %d)", ErrWriterFailed, e.status)
}

func (e *writerFailure) Unwrap() error { return ErrWriterFailed }

func writerFailureError(status int) error {
	return &writerFailure{status: status}
}
