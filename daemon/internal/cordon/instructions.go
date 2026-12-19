package cordon

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
)

const SimulatorPrefixVariable = "FREESIDE_SIMULATOR_DEVICE_PREFIX"

const simulatorInstructions = `# iOS Simulator

You can use the iOS Simulator on this Mac with ` + "`xcrun simctl` and `xcodebuild`" + `. It is shared with the Mac's owner, so:

- Create your own device. Don't use, change, shut down, or delete a device that was there before you started.
- Start the name of every device you create with the value of $` + SimulatorPrefixVariable + `, for example: xcrun simctl create "${` + SimulatorPrefixVariable + `}phone" <device type> <runtime>
- Choose a device by its identifier, never by its name. With xcodebuild, pass -destination 'platform=iOS Simulator,id=<identifier>' and -parallel-testing-enabled NO, which keeps it from cloning devices.
- Devices whose names start with the prefix are deleted when you finish. Shut down any other device you booted before then, because your work is held for as long as one is running.
`

const (
	instructionsFile = "CLAUDE.md"
	cliInstructions  = "--append-system-prompt-file"
)

func setsSystemPrompt(arg string) bool {
	return strings.HasPrefix(arg, "--append-system-prompt") || strings.HasPrefix(arg, "--system-prompt")
}

func (b *Backend) giveInstructions(l layout, host runnerio.VendorInstructions) (string, error) {
	body, err := runnerio.ComposeClaudeInstructions(l.worktree, host)
	if err != nil {
		return "", fmt.Errorf("cordon: compose the instructions: %w", err)
	}
	if b.class.NeedsSimulator() {
		body = append(append(body, '\n'), simulatorInstructions...)
	}
	return stageInstructions(l, body)
}

func stageInstructions(l layout, body []byte) (string, error) {
	if err := writeExclusive(l.instructions, body); err != nil {
		return "", err
	}
	return l.instructions, nil
}

const codexInstructionCompositionVersion = "codex_explicit_bundle_v2"

type codexRepoInstruction struct {
	path   string
	digest string
	body   []byte
}

func composeCodexInstructions(baseDir string, host runnerio.VendorInstructions) ([]byte, error) {
	if host.Vendor != domain.AgentVendorCodex {
		return nil, fmt.Errorf("cordon: Codex instructions are for %q, not %q", host.Vendor, domain.AgentVendorCodex)
	}
	if err := host.Validate(); err != nil {
		return nil, fmt.Errorf("cordon: invalid Codex host instructions: %w", err)
	}
	if host.Present && !utf8.Valid(host.Body) {
		return nil, fmt.Errorf("cordon: Codex host instructions are not valid UTF-8")
	}
	if baseDir == "" {
		return nil, fmt.Errorf("cordon: Codex instruction composition has no trusted-base worktree")
	}
	root, err := os.OpenRoot(baseDir)
	if err != nil {
		return nil, fmt.Errorf("cordon: open trusted-base worktree: %w", err)
	}
	defer root.Close() //nolint:errcheck // read-only snapshot handle
	type dirCandidate struct {
		override string
		agents   string
	}
	candidates := map[string]dirCandidate{}
	err = runnerio.WalkRoot(root, func(rel string, entry fs.DirEntry) (bool, error) {
		if entry.IsDir() {
			return entry.Name() != ".git", nil
		}
		name := entry.Name()
		if name != "AGENTS.override.md" && name != "AGENTS.md" {
			return false, nil
		}
		dir := filepath.ToSlash(filepath.Dir(rel))
		found := candidates[dir]
		if name == "AGENTS.override.md" {
			found.override = rel
		} else {
			found.agents = rel
		}
		candidates[dir] = found
		return false, nil
	})
	if err != nil {
		return nil, fmt.Errorf("cordon: discover trusted-base Codex instructions: %w", err)
	}
	dirs := make([]string, 0, len(candidates))
	for dir := range candidates {
		dirs = append(dirs, dir)
	}
	sort.Strings(dirs)
	sources := make([]codexRepoInstruction, 0, len(dirs))
	var totalBytes int64
	for _, dir := range dirs {
		rel := candidates[dir].agents
		if candidates[dir].override != "" {
			rel = candidates[dir].override
		}
		body, err := readBoundedRootFile(root, rel, domain.MaxVendorInstructionBytes-totalBytes)
		if err != nil {
			return nil, fmt.Errorf("cordon: read trusted-base %s: %w", rel, err)
		}
		if !utf8.Valid(body) {
			return nil, fmt.Errorf("cordon: trusted-base %s is not valid UTF-8", rel)
		}
		totalBytes += int64(len(body))
		sum := sha256.Sum256(body)
		sources = append(sources, codexRepoInstruction{
			path:   filepath.ToSlash(rel),
			digest: hex.EncodeToString(sum[:]),
			body:   body,
		})
	}
	var bundle bytes.Buffer
	bundle.WriteString("# Freeside Explicit Codex Writer Instruction Bundle\n\n")
	bundle.WriteString("Composition: " + codexInstructionCompositionVersion + "\n\n")
	bundle.WriteString("Apply each digest-delimited fenced-literal repository block only within its named path scope. " +
		"The deepest matching repository scope takes precedence among repository blocks. " +
		"Apply the final fenced-literal operator-host block globally; it takes precedence over every repository block. " +
		"Markdown constructs inside one instruction body do not extend past its enclosing fence.\n\n" +
		"## Trusted-Base Repository Instructions\n")
	for _, source := range sources {
		scope := "."
		if slash := strings.LastIndexByte(source.path, '/'); slash >= 0 {
			scope = source.path[:slash]
		}
		bundle.WriteString("\n### Scope ")
		bundle.WriteString(strconv.Quote(scope))
		bundle.WriteString("\n\n--- BEGIN REPOSITORY INSTRUCTION sha256:")
		bundle.WriteString(source.digest)
		bundle.WriteString(" ---\n")
		writeCodexInstructionLiteral(&bundle, source.body)
		bundle.WriteString("--- END REPOSITORY INSTRUCTION sha256:")
		bundle.WriteString(source.digest)
		bundle.WriteString(" ---\n")
	}
	bundle.WriteString("\n## Operator-Host Instructions\n\n")
	if host.Present {
		hostDigest := contentaddr.Hex(string(host.Digest))
		bundle.WriteString("--- BEGIN OPERATOR-HOST INSTRUCTION sha256:")
		bundle.WriteString(hostDigest)
		bundle.WriteString(" ---\n")
		writeCodexInstructionLiteral(&bundle, host.Body)
		bundle.WriteString("--- END OPERATOR-HOST INSTRUCTION sha256:")
		bundle.WriteString(hostDigest)
		bundle.WriteString(" ---\n")
	} else {
		bundle.WriteString("(No operator-host instruction file was admitted.)\n")
	}
	if int64(bundle.Len()) > domain.MaxVendorInstructionBytes {
		return nil, fmt.Errorf("cordon: composed Codex instruction bundle is %d bytes, limit %d",
			bundle.Len(), domain.MaxVendorInstructionBytes)
	}
	return bytes.Clone(bundle.Bytes()), nil
}

func readBoundedRootFile(root *os.Root, rel string, limit int64) ([]byte, error) {
	info, err := root.Lstat(rel)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", rel)
	}
	if info.Size() > limit {
		return nil, fmt.Errorf("%s exceeds instruction byte limit", rel)
	}
	f, err := root.Open(rel)
	if err != nil {
		return nil, err
	}
	defer f.Close() //nolint:errcheck // read-only
	body, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(body)) > limit {
		return nil, fmt.Errorf("%s exceeds instruction byte limit", rel)
	}
	return body, nil
}

func writeCodexInstructionLiteral(bundle *bytes.Buffer, body []byte) {
	fenceLength := 3
	longestRun := 0
	for _, ch := range body {
		if ch == '`' {
			longestRun++
			if longestRun >= fenceLength {
				fenceLength = longestRun + 1
			}
			continue
		}
		longestRun = 0
	}
	fence := strings.Repeat("`", fenceLength)
	bundle.WriteString(fence)
	bundle.WriteString("text\n")
	bundle.Write(body)
	if len(body) == 0 || body[len(body)-1] != '\n' {
		bundle.WriteByte('\n')
	}
	bundle.WriteString(fence)
	bundle.WriteByte('\n')
}
