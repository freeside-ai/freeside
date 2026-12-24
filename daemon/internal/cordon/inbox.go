package cordon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

var (
	ErrRunEnded    = errors.New("cordon: the run has ended")
	ErrInputClosed = errors.New("cordon: the run's input is closed")
	ErrNotStreamed = errors.New("cordon: the run's input is not streamed")
	ErrNotStarted  = errors.New("cordon: the run has not started its writer")
	ErrNotTaken    = errors.New("cordon: the run did not take the message in time")
)

const MaxMessageBytes = domain.MaxOperatorMessageBytes

const messageTakeTimeout = 10 * time.Second

const (
	messageVersion     = "freeside.cordon.message/v1"
	inputClosedVersion = "freeside.cordon.input-closed/v1"
)

type inboxMessage struct {
	Version   string `json:"version"`
	RunID     string `json:"run_id"`
	Ordinal   int64  `json:"ordinal"`
	CommandID string `json:"command_id"`
	Text      string `json:"text"`
}

type inputClosedMarker struct {
	Version string `json:"version"`
	RunID   string `json:"run_id"`
}

type messageFiles struct{ waiting, taken, refused string }

const (
	waitingSuffix = ".json"
	takenSuffix   = ".taken"
	refusedSuffix = ".refused"
)

func messageName(ordinal int64) string { return fmt.Sprintf("%020d", ordinal) }

func filesFor(l layout, ordinal int64) messageFiles {
	base := filepath.Join(l.messages, messageName(ordinal))
	return messageFiles{waiting: base + waitingSuffix, taken: base + takenSuffix, refused: base + refusedSuffix}
}

func readMessage(path, runID string, ordinal int64) (inboxMessage, error) {
	var m inboxMessage
	if err := readRecord(path, &m); err != nil {
		return inboxMessage{}, err
	}
	if _, ok := acceptsRecordVersion(messageFormatName, m.Version); !ok || m.RunID != runID || m.Ordinal != ordinal {
		return inboxMessage{}, fmt.Errorf("cordon: %s is not message %d of %s", filepath.Base(path), ordinal, runID)
	}
	return m, nil
}

func (b *Backend) SendMessage(ctx context.Context, runID string, ordinal int64, commandID, text string) error {
	if ordinal < 1 || commandID == "" {
		return fmt.Errorf("cordon: message %d needs a positive ordinal and its command id", ordinal)
	}
	if text == "" || len(text) > MaxMessageBytes || !utf8.ValidString(text) {
		return fmt.Errorf("cordon: message %d must be UTF-8 text of 1 to %d bytes", ordinal, MaxMessageBytes)
	}
	l, err := b.existingRun(ctx, runID)
	if err != nil {
		return err
	}
	f := filesFor(l, ordinal)
	state, err := offeredState(runID, ordinal, commandID, f)
	switch {
	case err != nil:
		return err
	case state == takenSuffix:
		return nil
	case state == refusedSuffix:
		return refusedReason(l, runID)
	case state == waitingSuffix:
		return awaitTake(ctx, l, runID, f)
	}
	if err := openReason(l, runID); err != nil {
		return err
	}
	err = writeRecord(f.waiting, inboxMessage{Version: messageVersion, RunID: runID, Ordinal: ordinal, CommandID: commandID, Text: text})
	if err != nil {
		return err
	}
	return awaitTake(ctx, l, runID, f)
}

func offeredState(runID string, ordinal int64, commandID string, f messageFiles) (string, error) {
	for _, file := range []struct{ path, suffix string }{
		{f.waiting, waitingSuffix}, {f.taken, takenSuffix}, {f.refused, refusedSuffix},
	} {
		m, err := readMessage(file.path, runID, ordinal)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return "", err
		}
		if m.CommandID != commandID {
			return "", fmt.Errorf("cordon: message %d of %s belongs to another command", ordinal, runID)
		}
		return file.suffix, nil
	}
	return "", nil
}

func openReason(l layout, runID string) error {
	if err := endedReason(l, runID); err != nil {
		return err
	}
	if _, err := os.Lstat(l.messages); errors.Is(err, os.ErrNotExist) {
		if _, err := os.Lstat(l.request); errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("%w: %s", ErrNotStarted, runID)
		}
		return fmt.Errorf("%w: %s", ErrNotStreamed, runID)
	} else if err != nil {
		return fmt.Errorf("cordon: inspect the inbox: %w", err)
	}
	return closedReason(l, runID)
}

func endedReason(l layout, runID string) error {
	if _, err := os.Lstat(l.ended); err == nil {
		return fmt.Errorf("%w: %s", ErrRunEnded, runID)
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("cordon: inspect the end record: %w", err)
	}
	canceled, err := cancellationRequested(l, runID)
	if err != nil {
		return err
	}
	if canceled {
		return fmt.Errorf("%w: %s", ErrRunEnded, runID)
	}
	return nil
}

func closedReason(l layout, runID string) error {
	var m inputClosedMarker
	err := readRecord(l.inputClosed, &m)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if _, ok := acceptsRecordVersion(inputClosedFormatName, m.Version); !ok || m.RunID != runID {
		return fmt.Errorf("cordon: the input-closed marker is not %s's", runID)
	}
	return fmt.Errorf("%w: %s", ErrInputClosed, runID)
}

func refusedReason(l layout, runID string) error {
	if err := endedReason(l, runID); err != nil {
		return err
	}
	if err := closedReason(l, runID); err != nil {
		return err
	}
	return fmt.Errorf("%w: %s", ErrNotTaken, runID)
}

func awaitTake(ctx context.Context, l layout, runID string, f messageFiles) error {
	deadline := time.NewTimer(messageTakeTimeout)
	defer deadline.Stop()
	tick := time.NewTicker(supervisorPollInterval)
	defer tick.Stop()
	for {
		if _, err := os.Lstat(f.taken); err == nil {
			return nil
		} else if !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("cordon: inspect the message: %w", err)
		}
		reason := endedReason(l, runID)
		if reason == nil {
			reason = closedReason(l, runID)
		}
		if reason != nil {
			return withdraw(f, reason)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-deadline.C:
			return withdraw(f, fmt.Errorf("%w: %s", ErrNotTaken, runID))
		case <-tick.C:
		}
	}
}

func withdraw(f messageFiles, reason error) error {
	err := os.Rename(f.waiting, f.refused)
	if err == nil {
		return reason
	}
	if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("cordon: withdraw the message: %w", err)
	}
	if _, err := os.Lstat(f.taken); err != nil {
		return fmt.Errorf("cordon: the message is neither waiting nor taken: %w", err)
	}
	return nil
}

func takeWaiting(l layout, runID string) ([]string, error) {
	entries, err := os.ReadDir(l.messages)
	if err != nil {
		return nil, fmt.Errorf("cordon: read the inbox: %w", err)
	}
	var texts []string
	for _, e := range entries {
		name, ok := strings.CutSuffix(e.Name(), waitingSuffix)
		if !ok {
			continue
		}
		ordinal, err := strconv.ParseInt(name, 10, 64)
		if err != nil || ordinal < 1 || messageName(ordinal) != name {
			return texts, fmt.Errorf("cordon: the inbox holds %s, which names no ordinal", e.Name())
		}
		f := filesFor(l, ordinal)
		if err := os.Rename(f.waiting, f.taken); errors.Is(err, fs.ErrNotExist) {
			continue
		} else if err != nil {
			return texts, fmt.Errorf("cordon: take message %d: %w", ordinal, err)
		}
		m, err := readMessage(f.taken, runID, ordinal)
		if err != nil {
			return texts, err
		}
		texts = append(texts, m.Text)
	}
	return texts, nil
}

func closeInput(l layout, runID string) error {
	return writeRecord(l.inputClosed, inputClosedMarker{Version: inputClosedVersion, RunID: runID})
}

func userFrame(text string) []byte {
	type message struct {
		Role    string `json:"role"`
		Content string `json:"content"`
	}
	body, err := json.Marshal(struct {
		Type    string  `json:"type"`
		Message message `json:"message"`
	}{"user", message{"user", text}})
	if err != nil {
		panic(fmt.Sprintf("marshal a user frame: %v", err))
	}
	return append(body, '\n')
}

const inputPollInterval = 250 * time.Millisecond

type inputFeed struct {
	l           layout
	runID       string
	prompt      []byte
	reader      *io.PipeReader
	w           *io.PipeWriter
	turnEnds    *turnEnds
	usageAnswer *usageAnswer
	ended       chan struct{}
	exited      chan struct{}
	done        chan error
}

func newInputFeed(l layout, runID string, prompt []byte, askUsage bool) *inputFeed {
	r, w := io.Pipe()
	f := &inputFeed{
		l: l, runID: runID, prompt: prompt, reader: r, w: w,
		ended: make(chan struct{}, 1), exited: make(chan struct{}), done: make(chan error, 1),
	}
	if askUsage {
		f.usageAnswer = newUsageAnswer()
	}
	f.turnEnds = newTurnEnds(func() {
		select {
		case f.ended <- struct{}{}:
		default:
		}
	})
	return f
}

func (f *inputFeed) start() { go func() { f.done <- f.run() }() }

func (f *inputFeed) stop() error {
	close(f.exited)
	_ = f.w.Close()
	return <-f.done
}

func (f *inputFeed) stdout(transcript io.Writer) io.Writer {
	if f.usageAnswer == nil {
		return io.MultiWriter(f.turnEnds, transcript)
	}
	return io.MultiWriter(f.turnEnds, f.usageAnswer, transcript)
}

func (f *inputFeed) run() error {
	turnOver, err := f.feed()
	err = errors.Join(err, closeInput(f.l, f.runID))
	if turnOver && err == nil && f.usageAnswer != nil {
		f.askForUsage()
	}
	_ = f.w.Close()
	return err
}

func (f *inputFeed) feed() (turnOver bool, err error) {
	if !f.write(userFrame(string(f.prompt))) {
		return false, nil
	}
	tick := time.NewTicker(inputPollInterval)
	defer tick.Stop()
	for {
		select {
		case <-f.exited:
			return false, nil
		case <-f.ended:
			n, open, err := f.deliver()
			if err != nil || !open || n == 0 {
				return err == nil && open, err
			}
		case <-tick.C:
			if _, open, err := f.deliver(); err != nil || !open {
				return false, err
			}
		}
	}
}

func (f *inputFeed) askForUsage() {
	expired := make(chan struct{})
	deadline := time.AfterFunc(usageAnswerTimeout, func() {
		close(expired)
		_ = f.w.Close()
	})
	defer deadline.Stop()
	f.usageAnswer.arm()
	if !f.write(usageRequestFrame) {
		return
	}
	select {
	case <-f.exited:
	case <-f.usageAnswer.answered:
	case <-expired:
	}
}

func (f *inputFeed) deliver() (int, bool, error) {
	texts, err := takeWaiting(f.l, f.runID)
	for _, text := range texts {
		if !f.write(userFrame(text)) {
			return len(texts), false, err
		}
	}
	return len(texts), true, err
}

func (f *inputFeed) write(frame []byte) bool {
	_, err := f.w.Write(frame)
	return err == nil
}
