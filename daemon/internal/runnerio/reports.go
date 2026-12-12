package runnerio

import (
	"errors"
	"fmt"
	"time"
)

var ErrOutputScanRefused = errors.New("output scan refused content")

type OutputScanRefusal struct {
	Rule string
	File string
}

func (r *OutputScanRefusal) Error() string {
	return fmt.Sprintf("%v: credential rule %s matched exported %s", ErrOutputScanRefused, r.Rule, r.File)
}

func (r *OutputScanRefusal) Unwrap() error { return ErrOutputScanRefused }

const MaxFailureTranscriptBytes = 4 << 20

type FailureEvidence struct {
	Body        []byte
	Digest      string
	Unavailable bool
}

type MemoryPressure struct {
	Size               ContainerSize
	ReadBytesPerMinute uint64
	Held               time.Duration
}

type StallReport struct {
	Stalled        bool
	MemoryPressure *MemoryPressure
	Silence        *WriterSilence
}

type WriterSilence struct {
	CPU  time.Duration
	Over time.Duration
}

const WriterTranscriptPath = "/var/lib/freeside-launch/agent-transcript.jsonl"

var (
	ErrNoLiveWriter          = errors.New("no running writer is registered for this run")
	ErrWriterFailed          = errors.New("writer process failed")
	ErrInvalidJournalRecord  = errors.New("invalid handoff journal record")
	ErrJournalRecordNotFound = errors.New("handoff journal record not found")
)
