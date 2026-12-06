package export

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
)

const ManifestVersion = "freeside.export.manifest/v1"

type Digest string

func (d Digest) valid() bool {
	return contentaddr.Valid(string(d))
}

type EntryKind string

const (
	EntryRegular     EntryKind = "regular"
	EntrySymlink     EntryKind = "symlink"
	EntrySubmodule   EntryKind = "submodule"
	EntrySpecial     EntryKind = "special"
	EntryUnusualMode EntryKind = "unusual_mode"
	EntryGitDir      EntryKind = "git_dir"
	EntryInvalidPath EntryKind = "invalid_path"
)

var AllEntryKinds = []EntryKind{
	EntryRegular,
	EntrySymlink,
	EntrySubmodule,
	EntrySpecial,
	EntryUnusualMode,
	EntryGitDir,
	EntryInvalidPath,
}

func (k EntryKind) valid() bool {
	switch k {
	case EntryRegular, EntrySymlink, EntrySubmodule, EntrySpecial,
		EntryUnusualMode, EntryGitDir, EntryInvalidPath:
		return true
	default:
		return false
	}
}

type Entry struct {
	Path        string    `json:"path,omitempty"`
	PathHex     string    `json:"path_hex,omitempty"`
	Kind        EntryKind `json:"kind"`
	Mode        *string   `json:"mode"`
	Size        *int64    `json:"size"`
	Digest      *Digest   `json:"digest"`
	Target      *string   `json:"target"`
	BlobOmitted bool      `json:"blob_omitted,omitempty"`
}

type Manifest struct {
	Version string  `json:"version"`
	Entries []Entry `json:"entries"`
}

func (e Entry) sortKey() []byte {
	if e.Kind == EntryInvalidPath {
		raw, err := hex.DecodeString(e.PathHex)
		if err != nil {
			return []byte(e.PathHex)
		}
		return raw
	}
	return []byte(e.Path)
}

func validCanonicalPath(p string) bool {
	return ValidCanonicalPath(p)
}

func ValidCanonicalPath(p string) bool {
	return p != "." && fs.ValidPath(p) && utf8.ValidString(p) &&
		!strings.ContainsRune(p, 0)
}

func (e Entry) Validate() error {
	if !e.Kind.valid() {
		return fmt.Errorf("entry kind %q: %w", e.Kind, ErrInvalidEntryKind)
	}
	if e.Kind != EntryInvalidPath {
		if !validCanonicalPath(e.Path) {
			return fmt.Errorf("entry path %q: %w", e.Path, ErrInvalidPath)
		}
		if e.PathHex != "" {
			return fmt.Errorf("entry %q: path_hex on a representable path: %w", e.Path, ErrKindFieldMismatch)
		}
	}
	switch e.Kind {
	case EntryRegular:
		return e.validateRegular()
	case EntrySymlink:
		if e.Target == nil {
			return fmt.Errorf("symlink %q lacks a target: %w", e.Path, ErrKindFieldMismatch)
		}
		return e.forbidExcept(fieldTarget)
	case EntrySubmodule:
		return e.forbidExcept(fieldNone)
	case EntrySpecial:
		return e.forbidExcept(fieldNone)
	case EntryUnusualMode:
		if e.Mode == nil || !validUnusualMode(*e.Mode) {
			return fmt.Errorf("unusual_mode entry %q: %w", e.Path, ErrInvalidMode)
		}
		return e.forbidExcept(fieldMode)
	case EntryGitDir:
		if e.Path != ".git" {
			return fmt.Errorf("git_dir entry %q must be the workspace's own .git: %w", e.Path, ErrInvalidPath)
		}
		return e.forbidExcept(fieldNone)
	case EntryInvalidPath:
		return e.validateInvalidPath()
	}
	return fmt.Errorf("entry kind %q: %w", e.Kind, ErrInvalidEntryKind)
}

type allowedField int

const (
	fieldNone allowedField = iota
	fieldMode
	fieldTarget
)

func (e Entry) forbidExcept(allowed allowedField) error {
	name := e.Path
	if name == "" {
		name = e.PathHex
	}
	if e.Mode != nil && allowed != fieldMode {
		return fmt.Errorf("entry %q: mode on a %s entry: %w", name, e.Kind, ErrKindFieldMismatch)
	}
	if e.Target != nil && allowed != fieldTarget {
		return fmt.Errorf("entry %q: target on a %s entry: %w", name, e.Kind, ErrKindFieldMismatch)
	}
	if e.Size != nil {
		return fmt.Errorf("entry %q: size on a %s entry: %w", name, e.Kind, ErrKindFieldMismatch)
	}
	if e.Digest != nil {
		return fmt.Errorf("entry %q: digest on a %s entry: %w", name, e.Kind, ErrKindFieldMismatch)
	}
	if e.BlobOmitted {
		return fmt.Errorf("entry %q: blob_omitted on a %s entry: %w", name, e.Kind, ErrKindFieldMismatch)
	}
	return nil
}

func (e Entry) validateRegular() error {
	if e.Mode == nil || (*e.Mode != "0644" && *e.Mode != "0755") {
		return fmt.Errorf("regular entry %q: mode must be 0644 or 0755: %w", e.Path, ErrInvalidMode)
	}
	if e.Size == nil {
		return fmt.Errorf("regular entry %q lacks a size: %w", e.Path, ErrKindFieldMismatch)
	}
	if *e.Size < 0 {
		return fmt.Errorf("regular entry %q: %w", e.Path, ErrNegativeSize)
	}
	if e.Digest == nil || !e.Digest.valid() {
		return fmt.Errorf("regular entry %q: %w", e.Path, ErrInvalidDigest)
	}
	if e.Target != nil {
		return fmt.Errorf("regular entry %q carries a target: %w", e.Path, ErrKindFieldMismatch)
	}
	return nil
}

func (e Entry) validateInvalidPath() error {
	if e.Path != "" {
		return fmt.Errorf("invalid_path entry carries a path %q: %w", e.Path, ErrKindFieldMismatch)
	}
	if e.PathHex == "" || len(e.PathHex)%2 != 0 || e.PathHex != strings.ToLower(e.PathHex) {
		return fmt.Errorf("invalid_path entry %q: %w", e.PathHex, ErrInvalidPathHex)
	}
	raw, err := hex.DecodeString(e.PathHex)
	if err != nil {
		return fmt.Errorf("invalid_path entry %q: %w", e.PathHex, ErrInvalidPathHex)
	}
	if validCanonicalPath(string(raw)) {
		return fmt.Errorf("invalid_path entry %q decodes to a representable path: %w", e.PathHex, ErrInvalidPathHex)
	}
	return e.forbidExcept(fieldNone)
}

func validUnusualMode(s string) bool {
	if len(s) != 5 || s[0] != '0' {
		return false
	}
	m, err := strconv.ParseUint(s, 8, 32)
	if err != nil {
		return false
	}
	return m&0o7000 != 0
}

func (m Manifest) Validate() error {
	if m.Version != ManifestVersion {
		return fmt.Errorf("manifest version %q: %w", m.Version, ErrUnknownManifestVersion)
	}
	for i, e := range m.Entries {
		if err := e.Validate(); err != nil {
			return err
		}
		if i > 0 && bytes.Compare(m.Entries[i-1].sortKey(), e.sortKey()) >= 0 {
			return fmt.Errorf("entry %d: %w", i, ErrEntriesNotCanonical)
		}
	}
	return nil
}

func (m Manifest) Encode() ([]byte, error) {
	if err := m.Validate(); err != nil {
		return nil, err
	}
	body, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("encode manifest: %w", err)
	}
	return append(body, '\n'), nil
}
