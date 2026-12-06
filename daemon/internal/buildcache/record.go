package buildcache

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/pathfold"
	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
)

const maxRecordBytes = 16 << 10

var ErrInvalidRecord = errors.New("invalid build cache record")

type Binding struct {
	RepositoryID    int64
	CommitSHA       string
	ImageID         domain.Digest
	ToolchainDigest domain.Digest
}

func BindingFor(image domain.ProjectImage, commit string) (Binding, error) {
	if image.Environment == nil {
		return Binding{}, fmt.Errorf("image %s records no environment: %w", image.ID, ErrInvalidRecord)
	}
	binding := Binding{
		RepositoryID: image.RepositoryID, CommitSHA: commit,
		ImageID: image.ID, ToolchainDigest: image.Environment.PreparationDigest,
	}
	return binding, binding.validate()
}

func (b Binding) validate() error {
	switch {
	case b.RepositoryID <= 0:
		return fmt.Errorf("repository id %d: %w", b.RepositoryID, ErrInvalidRecord)
	case !pathfold.ValidSHA1Hex(b.CommitSHA):
		return fmt.Errorf("commit %q: %w", b.CommitSHA, ErrInvalidRecord)
	case !contentaddr.Valid(string(b.ImageID)):
		return fmt.Errorf("image id %q: %w", b.ImageID, ErrInvalidRecord)
	case !contentaddr.Valid(string(b.ToolchainDigest)):
		return fmt.Errorf("toolchain digest %q: %w", b.ToolchainDigest, ErrInvalidRecord)
	}
	return nil
}

type Record struct {
	Digest domain.Digest
	Binding
	ArchiveSHA256 domain.Digest
	ArchiveBytes  int64
	BuiltAt       time.Time
}

type recordBody struct {
	RepositoryID    int64         `json:"repository_id"`
	CommitSHA       string        `json:"commit_sha"`
	ImageID         domain.Digest `json:"image_id"`
	ToolchainDigest domain.Digest `json:"toolchain_digest"`
	ArchiveSHA256   domain.Digest `json:"archive_sha256"`
	ArchiveBytes    int64         `json:"archive_bytes"`
	BuiltAt         time.Time     `json:"built_at"`
}

func (r Record) encode() ([]byte, domain.Digest, error) {
	if err := r.validate(); err != nil {
		return nil, "", err
	}
	body, err := json.MarshalIndent(recordBody{
		RepositoryID: r.RepositoryID, CommitSHA: r.CommitSHA,
		ImageID: r.ImageID, ToolchainDigest: r.ToolchainDigest,
		ArchiveSHA256: r.ArchiveSHA256, ArchiveBytes: r.ArchiveBytes,
		BuiltAt: r.BuiltAt.UTC(),
	}, "", "  ")
	if err != nil {
		return nil, "", fmt.Errorf("encode build cache record: %w", err)
	}
	body = append(body, '\n')
	return body, domain.Digest(contentaddr.Sum(body)), nil
}

func (r Record) validate() error {
	if err := r.Binding.validate(); err != nil {
		return err
	}
	switch {
	case !contentaddr.Valid(string(r.ArchiveSHA256)):
		return fmt.Errorf("archive digest %q: %w", r.ArchiveSHA256, ErrInvalidRecord)
	case r.ArchiveBytes <= 0:
		return fmt.Errorf("archive length %d: %w", r.ArchiveBytes, ErrInvalidRecord)
	case r.BuiltAt.IsZero():
		return fmt.Errorf("no build time: %w", ErrInvalidRecord)
	}
	return nil
}

func decodeRecord(body []byte, digest domain.Digest) (Record, error) {
	if got := domain.Digest(contentaddr.Sum(body)); got != digest {
		return Record{}, fmt.Errorf("record bytes are %s, want %s: %w", got, digest, ErrInvalidRecord)
	}
	var parsed recordBody
	if err := strictjson.Decode(body, &parsed, strictjson.RejectInvalidUTF8, maxRecordBytes); err != nil {
		return Record{}, fmt.Errorf("%w: %w", ErrInvalidRecord, err)
	}
	record := Record{
		Digest: digest,
		Binding: Binding{
			RepositoryID: parsed.RepositoryID, CommitSHA: parsed.CommitSHA,
			ImageID: parsed.ImageID, ToolchainDigest: parsed.ToolchainDigest,
		},
		ArchiveSHA256: parsed.ArchiveSHA256, ArchiveBytes: parsed.ArchiveBytes,
		BuiltAt: parsed.BuiltAt,
	}
	again, _, err := record.encode()
	if err != nil {
		return Record{}, err
	}
	if !bytes.Equal(again, body) {
		return Record{}, fmt.Errorf("record is not canonical: %w", ErrInvalidRecord)
	}
	return record, nil
}
