package domain

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	MaxTaskAttachmentImageBytes   int64 = 10 << 20
	MaxTaskAttachmentFileBytes    int64 = 32 << 20
	MaxTaskAttachmentsTotalBytes  int64 = 100 << 20
	MaxTaskAttachments                  = 1000
	MaxTaskAttachmentSegmentBytes       = 255
	MaxTaskAttachmentNameBytes          = 1024
	MaxTaskAttachmentClaimBytes         = 255
)

var (
	ErrInvalidTaskAttachmentName      = errors.New("invalid task attachment name")
	ErrInvalidTaskAttachmentMediaType = errors.New("invalid task attachment media type")
	ErrInvalidTaskAttachmentClaim     = errors.New("claimed media type is not a lowercase type/subtype token")
	ErrInvalidTaskAttachmentDigest    = errors.New("task attachment digest is not sha256:<64 lowercase hex>")
	ErrTaskAttachmentTooLarge         = errors.New("task attachment exceeds its size limit")
	ErrTaskAttachmentNameConflict     = errors.New("task attachment names conflict")
	ErrTooManyTaskAttachments         = errors.New("task carries too many attachments")
	ErrTaskAttachmentsTooLarge        = errors.New("task attachments exceed the per-task size budget")
)

type TaskAttachmentName string

func (n TaskAttachmentName) Validate() error {
	s := string(n)
	if s == "" {
		return fmt.Errorf("name: %w", ErrEmptyField)
	}
	if len(s) > MaxTaskAttachmentNameBytes {
		return fmt.Errorf("name is over %d bytes: %w", MaxTaskAttachmentNameBytes, ErrInvalidTaskAttachmentName)
	}
	if !utf8.ValidString(s) {
		return fmt.Errorf("name is not valid UTF-8: %w", ErrInvalidTaskAttachmentName)
	}
	for _, r := range s {
		if unicode.IsControl(r) {
			return fmt.Errorf("name has a control character: %w", ErrInvalidTaskAttachmentName)
		}
	}
	if strings.HasPrefix(s, "/") {
		return fmt.Errorf("name is absolute: %w", ErrInvalidTaskAttachmentName)
	}
	for segment := range strings.SplitSeq(s, "/") {
		switch {
		case segment == "", segment == ".", segment == "..":
			return fmt.Errorf("name has an empty, \".\", or \"..\" segment: %w", ErrInvalidTaskAttachmentName)
		case len(segment) > MaxTaskAttachmentSegmentBytes:
			return fmt.Errorf("name has a segment over %d bytes: %w", MaxTaskAttachmentSegmentBytes, ErrInvalidTaskAttachmentName)
		}
	}
	return nil
}

type TaskAttachmentMediaType string

const (
	TaskAttachmentMediaPNG         TaskAttachmentMediaType = "image/png"
	TaskAttachmentMediaJPEG        TaskAttachmentMediaType = "image/jpeg"
	TaskAttachmentMediaGIF         TaskAttachmentMediaType = "image/gif"
	TaskAttachmentMediaWebP        TaskAttachmentMediaType = "image/webp"
	TaskAttachmentMediaOctetStream TaskAttachmentMediaType = "application/octet-stream"
)

var AllTaskAttachmentMediaTypes = []TaskAttachmentMediaType{
	TaskAttachmentMediaPNG, TaskAttachmentMediaJPEG, TaskAttachmentMediaGIF,
	TaskAttachmentMediaWebP, TaskAttachmentMediaOctetStream,
}

func (m TaskAttachmentMediaType) valid() bool {
	switch m {
	case TaskAttachmentMediaPNG, TaskAttachmentMediaJPEG, TaskAttachmentMediaGIF,
		TaskAttachmentMediaWebP, TaskAttachmentMediaOctetStream:
		return true
	default:
		return false
	}
}

func (m TaskAttachmentMediaType) IsImage() bool {
	switch m {
	case TaskAttachmentMediaPNG, TaskAttachmentMediaJPEG, TaskAttachmentMediaGIF, TaskAttachmentMediaWebP:
		return true
	case TaskAttachmentMediaOctetStream:
		return false
	}
	return false
}

const SniffTaskAttachmentHeadBytes = 512

func SniffTaskAttachmentMediaType(head []byte) TaskAttachmentMediaType {
	if len(head) > SniffTaskAttachmentHeadBytes {
		head = head[:SniffTaskAttachmentHeadBytes]
	}
	switch got := TaskAttachmentMediaType(http.DetectContentType(head)); got {
	case TaskAttachmentMediaPNG, TaskAttachmentMediaJPEG, TaskAttachmentMediaGIF, TaskAttachmentMediaWebP:
		return got
	default:
		return TaskAttachmentMediaOctetStream
	}
}

func ValidateTaskAttachmentClaim(claim string) error {
	if len(claim) > MaxTaskAttachmentClaimBytes {
		return fmt.Errorf("claimed media type is over %d bytes: %w", MaxTaskAttachmentClaimBytes, ErrInvalidTaskAttachmentClaim)
	}
	kind, sub, ok := strings.Cut(claim, "/")
	if !ok || !isLowerMediaToken(kind) || !isLowerMediaToken(sub) {
		return fmt.Errorf("claimed media type: %w", ErrInvalidTaskAttachmentClaim)
	}
	return nil
}

func isLowerMediaToken(s string) bool {
	if s == "" {
		return false
	}
	for i := range len(s) {
		c := s[i]
		if c <= ' ' || c >= 0x7f || ('A' <= c && c <= 'Z') || strings.IndexByte(`()<>@,;:\"/[]?=`, c) >= 0 {
			return false
		}
	}
	return true
}

type TaskAttachment struct {
	Digest           Digest                  `json:"digest"`
	Name             TaskAttachmentName      `json:"name"`
	MediaType        TaskAttachmentMediaType `json:"media_type"`
	ClaimedMediaType string                  `json:"claimed_media_type"`
	SizeBytes        int64                   `json:"size_bytes"`
}

func (a TaskAttachment) Validate() error {
	if !isSHA256Digest(string(a.Digest)) {
		return fmt.Errorf("digest: %w", ErrInvalidTaskAttachmentDigest)
	}
	if err := a.Name.Validate(); err != nil {
		return err
	}
	if !a.MediaType.valid() {
		return fmt.Errorf("media type: %w", ErrInvalidTaskAttachmentMediaType)
	}
	if err := ValidateTaskAttachmentClaim(a.ClaimedMediaType); err != nil {
		return err
	}
	return validateTaskAttachmentSize(a.MediaType, a.SizeBytes)
}

func validateTaskAttachmentSize(m TaskAttachmentMediaType, size int64) error {
	limit := MaxTaskAttachmentFileBytes
	if m.IsImage() {
		limit = MaxTaskAttachmentImageBytes
	}
	if size < 0 || size > limit {
		return fmt.Errorf("%d bytes, limit %d: %w", size, limit, ErrTaskAttachmentTooLarge)
	}
	return nil
}

func ValidateTaskAttachments(list []TaskAttachment) error {
	return validateAttachmentList(len(list), func(i int) (TaskAttachmentName, int64, error) {
		return list[i].Name, list[i].SizeBytes, list[i].Validate()
	})
}

func validateAttachmentList(n int, entry func(int) (TaskAttachmentName, int64, error)) error {
	if n > MaxTaskAttachments {
		return fmt.Errorf("%d attachments, limit %d: %w", n, MaxTaskAttachments, ErrTooManyTaskAttachments)
	}
	names := make(map[TaskAttachmentName]struct{}, n)
	ordered := make([]TaskAttachmentName, n)
	var total int64
	for i := range n {
		name, size, err := entry(i)
		if err != nil {
			return fmt.Errorf("attachment %d: %w", i, err)
		}
		if _, dup := names[name]; dup {
			return fmt.Errorf("attachment %d: name repeats an earlier one: %w", i, ErrTaskAttachmentNameConflict)
		}
		names[name] = struct{}{}
		ordered[i] = name
		total += size
	}
	if total > MaxTaskAttachmentsTotalBytes {
		return fmt.Errorf("attachments total %d bytes, limit %d: %w", total, MaxTaskAttachmentsTotalBytes, ErrTaskAttachmentsTooLarge)
	}
	for i, name := range ordered {
		for end := range len(name) {
			if name[end] != '/' {
				continue
			}
			if _, clash := names[name[:end]]; clash {
				return fmt.Errorf("attachment %d: another attachment's name is one of its directories: %w", i, ErrTaskAttachmentNameConflict)
			}
		}
	}
	return nil
}
