package runnerio

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"unicode/utf8"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

const (
	MaxPromptFileBytes = 1 << 20
	PromptFileTarget   = "/var/lib/freeside/prompt"
	PromptFilePath     = PromptFileTarget + "/prompt.txt"
)

type PromptFile struct {
	Digest domain.Digest
	Body   []byte
}

func NewPromptFile(body []byte) *PromptFile {
	sum := sha256.Sum256(body)
	return &PromptFile{Digest: domain.Digest(contentaddr.Format(sum[:])), Body: bytes.Clone(body)}
}

func (p *PromptFile) Clone() *PromptFile {
	if p == nil {
		return nil
	}
	return &PromptFile{Digest: p.Digest, Body: bytes.Clone(p.Body)}
}

func (p *PromptFile) Validate() error {
	if p == nil || len(p.Body) == 0 || len(p.Body) > MaxPromptFileBytes || !utf8.Valid(p.Body) {
		return fmt.Errorf("%w: prompt file must contain bounded UTF-8 input", ErrInvalidHandoffSpec)
	}
	sum := sha256.Sum256(p.Body)
	if string(p.Digest) != contentaddr.Format(sum[:]) {
		return fmt.Errorf("%w: prompt file digest differs from its bytes", ErrInvalidHandoffSpec)
	}
	return nil
}
