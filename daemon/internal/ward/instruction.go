package ward

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func composeClaudeInstructions(
	hs HandoffSpec,
	st *runState,
) ([]byte, HandoffJournalInstructions, error) {
	return composeClaudeBundle(st.seedSnapshotDir, hs.Agent.VendorInstructions)
}

func (b *Backend) seedVendorInstructions(
	ctx context.Context, hs HandoffSpec, names handoffNames, st *runState,
) error {
	body := hs.Agent.VendorInstructions.Body
	present := hs.Agent.VendorInstructions.Present
	if hs.Agent.LaunchState == LaunchStateClaudeClean {
		composed, binding, err := composeClaudeInstructions(hs, st)
		if err != nil {
			return err
		}
		body, present = composed, true
		st.instructionBundleBody = bytes.Clone(composed)
		st.preparedInstructions = &binding
	}
	snapshot, err := os.MkdirTemp(b.cfg.ScratchParent, "freeside-handoff-"+hs.RunID+"-instructions-")
	if err != nil {
		return failw(CheckControlPlaneIsolation, err,
			"create vendor-instruction snapshot directory: %v", err)
	}
	st.instructionSnapshotDir = snapshot
	if present {
		if err := os.WriteFile(
			filepath.Join(snapshot, instructionFileName),
			body,
			0o600,
		); err != nil {
			return failw(CheckControlPlaneIsolation, err,
				"write vendor-instruction snapshot: %v", err)
		}
	}
	readyDir, err := os.MkdirTemp(b.cfg.ScratchParent, "freeside-handoff-"+hs.RunID+"-instruction-ready-")
	if err != nil {
		return failw(CheckControlPlaneIsolation, err,
			"create vendor-instruction sentinel directory: %v", err)
	}
	defer os.RemoveAll(readyDir) //nolint:errcheck // best-effort gate-owned scratch cleanup
	if err := os.WriteFile(
		filepath.Join(readyDir, seedReadyFile), []byte("ready\n"), 0o600,
	); err != nil {
		return failw(CheckControlPlaneIsolation, err,
			"write vendor-instruction sentinel: %v", err)
	}

	spec := buildInstructionSeederSpec(b.cfg, hs, names, st.ownershipLabel)
	return b.runtimeOps.runHelperRole(ctx, helperRole{
		spec: spec, label: "vendor-instruction seeder", claim: &st.instructionSeeder, owner: st.ownershipLabel,
		check: CheckControlPlaneIsolation, class: hs.Class, timeout: b.cfg.SeedTimeout,
		verify: func(rep InspectReport) error {
			return verifySeedRoleAllowlist(
				rep, spec, names.Instructions, instructionVolumeTarget, CheckControlPlaneIsolation,
			)
		},
		afterStart: func(ctx context.Context) error {
			if err := b.copyInstructionInput(
				ctx, names.InstructionSeeder, snapshot, instructionStageDir,
			); err != nil {
				return err
			}
			return b.copyInstructionInput(
				ctx, names.InstructionSeeder, readyDir, instructionReadyDir,
			)
		},
	})
}

func (b *Backend) copyInstructionInput(
	ctx context.Context, id, hostDir, targetDir string,
) error {
	ctx, cancel := context.WithTimeout(ctx, b.cfg.SeedTimeout)
	defer cancel()
	if err := b.rt.CopyIntoContainer(ctx, id, hostDir, targetDir); err != nil {
		return failw(CheckControlPlaneIsolation, err,
			"copy vendor-instruction input at %s: %v", targetDir, err)
	}
	return nil
}

func (b *Backend) observeVendorInstructions(
	ctx context.Context, hs HandoffSpec, names handoffNames, st *runState,
) error {
	spec := buildInstructionObserverSpec(b.cfg, hs, names, st.ownershipLabel)
	return b.runtimeOps.runHelperRole(ctx, helperRole{
		spec: spec, label: "vendor-instruction observer", claim: &st.instructionObserver, owner: st.ownershipLabel,
		check: CheckControlPlaneIsolation, class: hs.Class, timeout: b.cfg.SeedTimeout,
		verify: func(rep InspectReport) error {
			return verifySeedRoleAllowlist(
				rep, spec, names.Instructions, instructionVolumeTarget, CheckControlPlaneIsolation,
			)
		},
		readProof: func(ctx context.Context) ([]byte, error) {
			return b.readInstructionProof(ctx, hs.RunID, names.InstructionObserver, st)
		},
		checkProof: func(proof []byte) error {
			if err := verifyInstructionProof(
				proof, st.ownershipLabel.Value, expectedInstructions(hs, st),
			); err != nil {
				return err
			}
			if st.preparedInstructions == nil || !st.journalOpen {
				return nil
			}
			if err := b.cfg.Journal.MarkInstructionsPrepared(
				ctx, hs.RunID, *st.preparedInstructions,
			); err != nil {
				return failw(
					CheckControlPlaneIsolation, err,
					"journal prepared instructions: %v",
					err,
				)
			}
			return nil
		},
	})
}

func expectedInstructions(hs HandoffSpec, st *runState) VendorInstructions {
	if st.preparedInstructions == nil {
		return hs.Agent.VendorInstructions
	}
	digest, _ := contentaddr.FromHex(st.preparedInstructions.BundleDigest)
	return VendorInstructions{
		Vendor:   hs.Agent.VendorInstructions.Vendor,
		Delivery: hs.Agent.VendorInstructions.Delivery,
		Present:  true,
		Digest:   domain.Digest(digest),
		Body:     bytes.Clone(st.instructionBundleBody),
	}
}

const maxInstructionProofBytes = 4 << 10

func (b *Backend) readInstructionProof(
	ctx context.Context, runID, id string, st *runState,
) ([]byte, error) {
	dir, err := os.MkdirTemp(b.cfg.ScratchParent, "freeside-handoff-"+runID+"-instruction-proof-")
	if err != nil {
		return nil, failw(CheckControlPlaneIsolation, err,
			"create vendor-instruction proof directory: %v", err)
	}
	st.instructionArchiveDir = dir
	defer func() {
		_ = os.RemoveAll(dir)
		st.instructionArchiveDir = ""
	}()
	tarPath := filepath.Join(dir, "observer.tar")
	if err := b.materializeRootFS(
		ctx, id, tarPath, CheckControlPlaneIsolation,
	); err != nil {
		return nil, err
	}
	file, err := os.Open(tarPath) //nolint:gosec // gate-owned path under a fresh temp directory
	if err != nil {
		return nil, failw(CheckControlPlaneIsolation, err,
			"open vendor-instruction proof archive: %v", err)
	}
	defer file.Close() //nolint:errcheck // read-only temp file removed above
	data, found, err := extractArchiveRegularFile(
		file, instructionProofPath, maxInstructionProofBytes,
	)
	if err != nil {
		return nil, failw(CheckControlPlaneIsolation, err,
			"read vendor-instruction proof: %v", err)
	}
	if !found {
		return nil, failf(CheckControlPlaneIsolation,
			"vendor-instruction observer produced no proof")
	}
	return data, nil
}

func verifyInstructionProof(
	data []byte, nonce string, expected VendorInstructions,
) error {
	fields := make(map[string]string, 4)
	for _, line := range strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n") {
		if line == "" {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok || key == "" {
			return failf(CheckControlPlaneIsolation,
				"vendor-instruction proof carries a line that is not key=value")
		}
		if _, duplicate := fields[key]; duplicate {
			return failf(CheckControlPlaneIsolation,
				"vendor-instruction proof repeats %q", key)
		}
		fields[key] = value
	}
	if len(fields) != 4 || fields["nonce"] != nonce || fields["contents"] != "clean" {
		return failf(CheckControlPlaneIsolation,
			"vendor-instruction proof metadata does not match the admitted topology")
	}
	proofDigest, digestOK := contentaddr.FromHex(fields["digest"])
	switch {
	case expected.Present:
		if fields["present"] != "yes" ||
			!digestOK || proofDigest != string(expected.Digest) {
			return failf(CheckControlPlaneIsolation,
				"vendor-instruction proof does not match the admitted digest")
		}
	case fields["present"] != "no" || fields["digest"] != "none":
		return failf(CheckControlPlaneIsolation,
			"vendor-instruction proof does not show the admitted absence")
	}
	return nil
}
