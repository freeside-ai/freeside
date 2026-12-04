package importer

import (
	"bytes"
	"context"
	"encoding/hex"
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/freeside-ai/freeside/daemon/internal/export"
)

func deriveChanges(ctx context.Context, g *gitRunner, base map[string]treeEntry, m export.Manifest, blobs map[export.Digest]blobInfo) ([]plannedChange, []Finding, error) {
	var changes []plannedChange
	var findings []Finding
	consumed := make(map[string]bool, len(m.Entries))
	var opaque []string

	addFinding := func(f Finding) { findings = append(findings, f) }
	addChange := func(c plannedChange) { changes = append(changes, c) }

	for _, e := range m.Entries {
		switch e.Kind {
		case export.EntryRegular:
			c, fs, err := deriveRegular(ctx, g, base, e, blobs)
			if err != nil {
				return nil, nil, err
			}
			consumed[e.Path] = true
			if c != nil {
				addChange(*c)
			}
			for _, f := range fs {
				addFinding(f)
			}
		case export.EntrySymlink:
			c, fs, err := deriveSymlink(ctx, g, base, e)
			if err != nil {
				return nil, nil, err
			}
			consumed[e.Path] = true
			if c != nil {
				addChange(*c)
			}
			for _, f := range fs {
				addFinding(f)
			}
		case export.EntrySubmodule:
			consumed[e.Path] = true
			opaque = append(opaque, e.Path)
			if be, ok := base[e.Path]; ok && be.mode == "160000" {
				break
			}
			addChange(plannedChange{path: e.Path, kind: changeKindAgainst(base, e.Path), nestedRepository: true})
			addFinding(Finding{Path: e.Path, Kind: FindingNonRegularChange, Detail: "submodule"})
		case export.EntrySpecial:
			consumed[e.Path] = true
			addChange(plannedChange{path: e.Path, kind: changeKindAgainst(base, e.Path)})
			addFinding(Finding{Path: e.Path, Kind: FindingNonRegularChange, Detail: "special file"})
		case export.EntryUnusualMode:
			consumed[e.Path] = true
			addChange(plannedChange{path: e.Path, kind: changeKindAgainst(base, e.Path)})
			addFinding(Finding{Path: e.Path, Kind: FindingNonRegularChange, Detail: "unusual mode " + *e.Mode})
		case export.EntryGitDir:
		case export.EntryInvalidPath:
			raw, err := hex.DecodeString(e.PathHex)
			if err != nil {
				return nil, nil, fmt.Errorf("invalid_path entry %q: %w", e.PathHex, err)
			}
			consumed[string(raw)] = true
			opaque = append(opaque, string(raw))
			addFinding(Finding{PathHex: e.PathHex, Kind: FindingInvalidPathEntry})
		}
	}

	opaqueSet := make(map[string]struct{}, len(opaque)+1)
	for _, p := range opaque {
		opaqueSet[p] = struct{}{}
	}
	consumed[export.EvidenceWorkspaceDir] = true
	opaqueSet[export.EvidenceWorkspaceDir] = struct{}{}
	for path, be := range base {
		if consumed[path] || underAnyOpaque(opaqueSet, path) {
			continue
		}
		c := plannedChange{path: path, kind: ChangeDeleted}
		if !utf8.ValidString(path) {
			c.pathHex = hex.EncodeToString([]byte(path))
			addFinding(Finding{PathHex: c.pathHex, Kind: FindingInvalidPathEntry, Detail: "deletes a non-representable base path"})
		} else if be.mode != "100644" && be.mode != "100755" {
			addFinding(Finding{Path: path, Kind: FindingNonRegularChange, Detail: "deletes non-regular base entry (mode " + be.mode + ")"})
		}
		changes = append(changes, c)
	}

	sortChanges(changes)
	sortFindings(findings)
	return changes, findings, nil
}

func deriveRegular(ctx context.Context, g *gitRunner, base map[string]treeEntry, e export.Entry, blobs map[export.Digest]blobInfo) (*plannedChange, []Finding, error) {
	gitMode := "100644"
	if *e.Mode == "0755" {
		gitMode = "100755"
	}
	be, inBase := base[e.Path]
	baseRegular := inBase && (be.mode == "100644" || be.mode == "100755")

	if e.BlobOmitted {
		if baseRegular {
			baseSize, err := g.blobSize(ctx, be.oid)
			if err != nil {
				return nil, nil, err
			}
			if baseSize == *e.Size {
				digest, _, err := g.blobDigest(ctx, be.oid)
				if err != nil {
					return nil, nil, err
				}
				if digest == *e.Digest {
					if be.mode == gitMode {
						return nil, nil, nil
					}
					c := plannedChange{path: e.Path, kind: ChangeModified, mode: gitMode, oid: be.oid, digest: *e.Digest, size: baseSize, fromBase: true}
					return &c, nil, nil
				}
			}
		}
		c := plannedChange{path: e.Path, kind: changeKindAgainst(base, e.Path), mode: gitMode, digest: *e.Digest, size: *e.Size}
		fs := []Finding{{Path: e.Path, Kind: FindingBlobOmitted, Detail: "content changed but its blob was withheld by export caps"}}
		if inBase && !baseRegular {
			fs = append(fs, Finding{Path: e.Path, Kind: FindingNonRegularChange, Detail: "replaces non-regular base entry (mode " + be.mode + ")"})
		}
		return &c, fs, nil
	}

	info := blobs[*e.Digest]
	if baseRegular && be.oid == info.gitOID {
		matches, err := g.blobMatchesDigest(ctx, be.oid, *e.Digest, *e.Size)
		if err != nil {
			return nil, nil, err
		}
		if !matches {
			return nil, nil, fmt.Errorf("base and candidate blobs share git SHA-1 %s but differ by sha256 (%s): %w", be.oid, *e.Digest, ErrDigestMismatch)
		}
		if be.mode == gitMode {
			return nil, nil, nil
		}
		c := plannedChange{path: e.Path, kind: ChangeModified, mode: gitMode, oid: info.gitOID, digest: *e.Digest, size: info.size, fromBase: true}
		return &c, nil, nil
	}
	c := plannedChange{path: e.Path, kind: changeKindAgainst(base, e.Path), mode: gitMode, oid: info.gitOID, digest: *e.Digest, size: info.size, verifiedPath: info.verifiedPath}
	if inBase && !baseRegular {
		f := Finding{Path: e.Path, Kind: FindingNonRegularChange, Detail: "replaces non-regular base entry (mode " + be.mode + ")"}
		return &c, []Finding{f}, nil
	}
	return &c, nil, nil
}

func deriveSymlink(ctx context.Context, g *gitRunner, base map[string]treeEntry, e export.Entry) (*plannedChange, []Finding, error) {
	targetLossy := strings.ContainsRune(*e.Target, utf8.RuneError)
	if be, ok := base[e.Path]; ok && be.mode == "120000" && !targetLossy {
		baseSize, err := g.blobSize(ctx, be.oid)
		if err != nil {
			return nil, nil, err
		}
		if baseSize == int64(len(*e.Target)) {
			target, err := g.blobContent(ctx, be.oid)
			if err != nil {
				return nil, nil, err
			}
			if bytes.Equal(target, []byte(*e.Target)) {
				return nil, nil, nil
			}
		}
	}
	c := plannedChange{path: e.Path, kind: changeKindAgainst(base, e.Path), symlink: true}
	f := Finding{Path: e.Path, Kind: FindingNonRegularChange, Detail: "symlink"}
	return &c, []Finding{f}, nil
}

func changeKindAgainst(base map[string]treeEntry, path string) ChangeKind {
	if _, ok := base[path]; ok {
		return ChangeModified
	}
	return ChangeAdded
}

func underAnyOpaque(opaque map[string]struct{}, path string) bool {
	if len(opaque) == 0 {
		return false
	}
	for i := 0; i < len(path); i++ {
		if path[i] == '/' {
			if _, ok := opaque[path[:i]]; ok {
				return true
			}
		}
	}
	return false
}

func sortChanges(changes []plannedChange) {
	sort.Slice(changes, func(i, j int) bool { return changes[i].path < changes[j].path })
}

func sortFindings(findings []Finding) {
	sort.Slice(findings, func(i, j int) bool {
		a, b := findings[i], findings[j]
		if a.Path != b.Path {
			return a.Path < b.Path
		}
		if a.PathHex != b.PathHex {
			return a.PathHex < b.PathHex
		}
		if a.Kind != b.Kind {
			return a.Kind < b.Kind
		}
		if a.Rule != b.Rule {
			return a.Rule < b.Rule
		}
		return a.Line < b.Line
	})
}
