package importer

import "github.com/freeside-ai/freeside/daemon/internal/export"

type ChangeKind string

const (
	ChangeAdded    ChangeKind = "added"
	ChangeModified ChangeKind = "modified"
	ChangeDeleted  ChangeKind = "deleted"
)

var AllChangeKinds = []ChangeKind{ChangeAdded, ChangeModified, ChangeDeleted}

func (k ChangeKind) valid() bool {
	switch k {
	case ChangeAdded, ChangeModified, ChangeDeleted:
		return true
	default:
		return false
	}
}

type Change struct {
	Path    string        `json:"path,omitempty"`
	PathHex string        `json:"path_hex,omitempty"`
	Kind    ChangeKind    `json:"kind"`
	Mode    string        `json:"mode,omitempty"`
	Digest  export.Digest `json:"digest,omitempty"`
}

type plannedChange struct {
	path             string
	kind             ChangeKind
	mode             string
	oid              string
	digest           export.Digest
	size             int64
	verifiedPath     string
	pathHex          string
	fromBase         bool
	nestedRepository bool
	symlink          bool
}

func (c plannedChange) public() Change {
	if c.pathHex != "" {
		return Change{PathHex: c.pathHex, Kind: c.kind, Mode: c.mode, Digest: c.digest}
	}
	return Change{Path: c.path, Kind: c.kind, Mode: c.mode, Digest: c.digest}
}

func (c plannedChange) finding(kind FindingKind, detail string) Finding {
	if c.pathHex != "" {
		return Finding{PathHex: c.pathHex, Kind: kind, Detail: detail}
	}
	return Finding{Path: c.path, Kind: kind, Detail: detail}
}
