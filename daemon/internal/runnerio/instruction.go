package runnerio

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

const (
	InstructionCompositionVersion = "claude_explicit_bundle_v3"
	InstructionSourceAbsent       = "absent"
	InstructionFileName           = "CLAUDE.md"
)

var errInstructionBudget = errors.New(
	"repository instructions exceed the bundle byte limit",
)

var errInstructionImportUnresolved = errors.New(
	"repository instruction import names no readable snapshot file",
)

type repositoryInstruction struct {
	path, digest string
	body         []byte
}

type HandoffJournalInstructions struct {
	CompositionVersion       string `json:"composition_version"`
	HostDigest               string `json:"host_digest"`
	RepositoryManifestDigest string `json:"repository_manifest_digest"`
	BundleDigest             string `json:"bundle_digest"`
}

func (i HandoffJournalInstructions) Validate() error {
	if i.CompositionVersion != InstructionCompositionVersion {
		return errors.New("handoff journal instruction composition version is invalid")
	}
	if i.HostDigest != InstructionSourceAbsent &&
		!SHA256HexPattern.MatchString(i.HostDigest) {
		return errors.New("handoff journal host-instruction digest is invalid")
	}
	if !SHA256HexPattern.MatchString(i.RepositoryManifestDigest) ||
		!SHA256HexPattern.MatchString(i.BundleDigest) {
		return errors.New("handoff journal instruction bundle digest is invalid")
	}
	return nil
}

func ValidateClaudeHostInstructions(host VendorInstructions) error {
	if host.Vendor != domain.AgentVendorClaude {
		return fmt.Errorf("%w: vendor instructions are for %q, not %q",
			ErrInvalidHandoffSpec, host.Vendor, domain.AgentVendorClaude)
	}
	return host.Validate()
}

func ComposeClaudeInstructions(baseDir string, host VendorInstructions) ([]byte, error) {
	if err := ValidateClaudeHostInstructions(host); err != nil {
		return nil, err
	}
	body, _, err := ComposeClaudeBundle(baseDir, host)
	return body, err
}

func ComposeClaudeBundle(
	baseDir string,
	host VendorInstructions,
) ([]byte, HandoffJournalInstructions, error) {
	if baseDir == "" {
		return nil, HandoffJournalInstructions{}, Failf(
			CheckControlPlaneIsolation,
			"Claude instruction composition has no trusted-base snapshot",
		)
	}
	snapshotRoot, err := os.OpenRoot(baseDir)
	if err != nil {
		return nil, HandoffJournalInstructions{}, Failw(
			CheckControlPlaneIsolation, err, "open trusted-base snapshot: %v", err,
		)
	}
	defer snapshotRoot.Close() //nolint:errcheck // read-only snapshot handle
	var sources []repositoryInstruction
	var repositoryBytes int64
	err = WalkRoot(snapshotRoot, func(rel string, entry fs.DirEntry) (bool, error) {
		if entry.IsDir() {
			if entry.Name() == ".git" {
				return false, nil
			}
			return true, nil
		}
		if entry.Name() != InstructionFileName {
			return false, nil
		}
		body, err := expandRepositoryInstruction(
			snapshotRoot,
			rel,
			domain.MaxVendorInstructionBytes-repositoryBytes,
			map[string]bool{},
		)
		if err != nil {
			return false, err
		}
		repositoryBytes += int64(len(body))
		sum := sha256.Sum256(body)
		sources = append(sources, repositoryInstruction{
			path:   rel,
			digest: hex.EncodeToString(sum[:]),
			body:   body,
		})
		return false, nil
	})
	if err != nil {
		return nil, HandoffJournalInstructions{}, Failw(
			CheckControlPlaneIsolation, err,
			"read trusted-base repository instructions: %v",
			err,
		)
	}
	sort.Slice(sources, func(i, j int) bool { return sources[i].path < sources[j].path })

	manifestHash := sha256.New()
	var bundle bytes.Buffer
	bundle.WriteString("# Freeside Explicit Claude Instruction Bundle\n\n")
	bundle.WriteString(
		"Composition: " + InstructionCompositionVersion + "\n\n" +
			"Apply each digest-delimited fenced-literal repository block only " +
			"within its named path scope. The deepest matching repository scope " +
			"takes precedence among repository blocks. Apply the final " +
			"fenced-literal operator-host block globally; it takes precedence " +
			"over every repository block. Markdown constructs inside one " +
			"instruction body do not extend past its enclosing fence.\n\n" +
			"## Trusted-Base Repository Instructions\n",
	)
	for _, source := range sources {
		manifestHash.Write([]byte(source.path))
		manifestHash.Write([]byte{0})
		manifestHash.Write([]byte(source.digest))
		manifestHash.Write([]byte{0})
		scope := filepath.ToSlash(filepath.Dir(source.path))
		bundle.WriteString("\n### Scope ")
		bundle.WriteString(strconv.Quote(scope))
		bundle.WriteString("\n\n--- BEGIN REPOSITORY INSTRUCTION sha256:")
		bundle.WriteString(source.digest)
		bundle.WriteString(" ---\n")
		writeClaudeInstructionLiteral(&bundle, source.body)
		bundle.WriteString("--- END REPOSITORY INSTRUCTION sha256:")
		bundle.WriteString(source.digest)
		bundle.WriteString(" ---\n")
	}
	hostDigest := InstructionSourceAbsent
	bundle.WriteString("\n## Operator-Host Instructions\n\n")
	if host.Present {
		hostDigest = contentaddr.Hex(string(host.Digest))
		bundle.WriteString("--- BEGIN OPERATOR-HOST INSTRUCTION sha256:")
		bundle.WriteString(hostDigest)
		bundle.WriteString(" ---\n")
		writeClaudeInstructionLiteral(&bundle, host.Body)
		bundle.WriteString("--- END OPERATOR-HOST INSTRUCTION sha256:")
		bundle.WriteString(hostDigest)
		bundle.WriteString(" ---\n")
	} else {
		bundle.WriteString("(No operator-host instruction file was admitted.)\n")
	}
	if int64(bundle.Len()) > domain.MaxVendorInstructionBytes {
		return nil, HandoffJournalInstructions{}, Failf(
			CheckControlPlaneIsolation,
			"composed Claude instruction bundle is %d bytes, limit %d",
			bundle.Len(),
			domain.MaxVendorInstructionBytes,
		)
	}
	body := bytes.Clone(bundle.Bytes())
	bundleSum := sha256.Sum256(body)
	return body, HandoffJournalInstructions{
		CompositionVersion:       InstructionCompositionVersion,
		HostDigest:               hostDigest,
		RepositoryManifestDigest: hex.EncodeToString(manifestHash.Sum(nil)),
		BundleDigest:             hex.EncodeToString(bundleSum[:]),
	}, nil
}

func writeClaudeInstructionLiteral(bundle *bytes.Buffer, body []byte) {
	fenceLength := 3
	longestRun := 0
	for _, char := range body {
		if char == '`' {
			longestRun++
			continue
		}
		if longestRun >= fenceLength {
			fenceLength = longestRun + 1
		}
		longestRun = 0
	}
	if longestRun >= fenceLength {
		fenceLength = longestRun + 1
	}
	fence := strings.Repeat("`", fenceLength)
	bundle.WriteString(fence)
	bundle.WriteByte('\n')
	bundle.Write(body)
	if len(body) == 0 || body[len(body)-1] != '\n' {
		bundle.WriteByte('\n')
	}
	bundle.WriteString(fence)
	bundle.WriteByte('\n')
}

func expandRepositoryInstruction(
	root *os.Root, rel string, remaining int64, stack map[string]bool,
) ([]byte, error) {
	if remaining < 0 {
		return nil, errInstructionBudget
	}
	clean := filepath.Clean(filepath.FromSlash(rel))
	if filepath.IsAbs(clean) || clean == ".." ||
		strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return nil, fmt.Errorf("repository instruction import escapes the trusted snapshot")
	}
	for _, part := range strings.Split(filepath.ToSlash(clean), "/") {
		if part == ".git" {
			return nil, fmt.Errorf("repository instruction import enters git metadata")
		}
	}
	canonical := filepath.ToSlash(clean)
	if stack[canonical] {
		return nil, fmt.Errorf("repository instruction import cycle at %q", canonical)
	}
	stack[canonical] = true
	defer delete(stack, canonical)

	var rootedPath string
	parts := strings.Split(clean, string(filepath.Separator))
	for index, part := range parts {
		rootedPath = filepath.Join(rootedPath, part)
		info, err := root.Lstat(rootedPath)
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
			return nil, fmt.Errorf("%w: %q", errInstructionImportUnresolved, canonical)
		}
		if err != nil {
			return nil, err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return nil, fmt.Errorf("repository instruction path contains a symbolic link")
		}
		last := index == len(parts)-1
		if (!last && !info.IsDir()) || (last && !info.Mode().IsRegular()) {
			return nil, fmt.Errorf("%w: %q is not a regular file",
				errInstructionImportUnresolved, canonical)
		}
	}
	file, err := root.OpenFile(rootedPath, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	body, readErr := io.ReadAll(io.LimitReader(file, remaining+1))
	closeErr := file.Close()
	if readErr != nil {
		return nil, readErr
	}
	if closeErr != nil {
		return nil, closeErr
	}
	if int64(len(body)) > remaining {
		return nil, errInstructionBudget
	}

	var expanded bytes.Buffer
	for len(body) > 0 {
		line := body
		if newline := bytes.IndexByte(body, '\n'); newline >= 0 {
			line, body = body[:newline+1], body[newline+1:]
		} else {
			body = nil
		}
		importName, imported := standaloneInstructionImport(line)
		if !imported {
			expanded.Write(line)
			continue
		}
		importRel := filepath.Join(filepath.Dir(clean), filepath.FromSlash(importName))
		importBody, err := expandRepositoryInstruction(
			root,
			filepath.ToSlash(importRel),
			remaining-int64(expanded.Len()),
			stack,
		)
		if errors.Is(err, errInstructionImportUnresolved) {
			expanded.Write(line)
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("expand %q from %q: %w", importName, canonical, err)
		}
		expanded.Write(importBody)
		if len(importBody) == 0 || importBody[len(importBody)-1] != '\n' {
			expanded.WriteByte('\n')
		}
		if int64(expanded.Len()) > remaining {
			return nil, errInstructionBudget
		}
	}
	return bytes.Clone(expanded.Bytes()), nil
}

func standaloneInstructionImport(line []byte) (string, bool) {
	trimmed := strings.TrimSpace(string(line))
	if len(trimmed) < 2 || trimmed[0] != '@' {
		return "", false
	}
	return strings.TrimSpace(trimmed[1:]), true
}
