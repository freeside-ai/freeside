package projectimage

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	maxStepLogBytes    = 256 << 20
	timingFileName     = "steps.json"
	maxTimingFileBytes = 1 << 20
	buildDirStamp      = "20060102T150405.000000000Z"
)

var stepSlugRun = regexp.MustCompile(`[^a-z0-9]+`)

type buildProgress struct {
	log       io.Writer
	heartbeat time.Duration
	dir       string
	previous  map[string]stepTiming

	mu      sync.Mutex
	steps   []stepTiming
	current *buildStep
}

type stepTiming struct {
	Name       string `json:"name"`
	DurationMS int64  `json:"duration_ms"`
	Outcome    string `json:"outcome"`
}

type timingRecord struct {
	Steps []stepTiming `json:"steps"`
}

func startProgress(log io.Writer, logDir string, heartbeat time.Duration, imageName string) (*buildProgress, error) {
	progress := &buildProgress{log: log, heartbeat: heartbeat}
	if logDir == "" {
		return progress, nil
	}
	imageDir := filepath.Join(logDir, imageName)
	if err := os.MkdirAll(imageDir, 0o700); err != nil {
		return nil, fmt.Errorf("create project-image log directory: %w", err)
	}
	token, err := randomToken()
	if err != nil {
		return nil, fmt.Errorf("name project-image log directory: %w", err)
	}
	name := time.Now().UTC().Format(buildDirStamp) + "-" + token[:8]
	progress.dir = filepath.Join(imageDir, name)
	if err := os.Mkdir(progress.dir, 0o700); err != nil {
		return nil, fmt.Errorf("create project-image build log directory: %w", err)
	}
	previous, err := readPreviousTiming(imageDir, name)
	if err != nil {
		progress.logf("earlier build timing unreadable, so no estimates: %v", err)
	}
	progress.previous = previous
	progress.logf("logs for this build: %s", progress.dir)
	return progress, nil
}

func readPreviousTiming(imageDir, current string) (map[string]stepTiming, error) {
	entries, err := os.ReadDir(imageDir)
	if err != nil {
		return nil, err
	}
	for _, entry := range slices.Backward(entries) {
		if !entry.IsDir() || entry.Name() >= current {
			continue
		}
		path := filepath.Join(imageDir, entry.Name(), timingFileName)
		file, err := os.Open(path) //nolint:gosec // G304: a fixed name under the builder's own log directory
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		body, readErr := io.ReadAll(io.LimitReader(file, maxTimingFileBytes+1))
		closeErr := file.Close()
		if err := errors.Join(readErr, closeErr); err != nil {
			return nil, fmt.Errorf("read %s: %w", path, err)
		}
		if len(body) > maxTimingFileBytes {
			return nil, fmt.Errorf("%s exceeds %d bytes", path, maxTimingFileBytes)
		}
		var record timingRecord
		if err := json.Unmarshal(body, &record); err != nil {
			return nil, fmt.Errorf("decode %s: %w", path, err)
		}
		previous := map[string]stepTiming{}
		for _, step := range record.Steps {
			previous[step.Name] = step
		}
		return previous, nil
	}
	return nil, nil
}

func (p *buildProgress) begin(name, detail string) *buildStep {
	return p.start(name, detail, false)
}

func (p *buildProgress) beginCommand(name, detail string) *buildStep {
	return p.start(name, detail, true)
}

func (p *buildProgress) start(name, detail string, command bool) *buildStep {
	step := &buildStep{progress: p, name: name, started: time.Now()}
	line := name + " started"
	if detail != "" {
		line += ": " + detail
	}
	if command {
		step.output = &stepWriter{}
		if p.dir != "" {
			step.output.file = openStepLog(p.dir, len(p.steps)+1, name)
			if step.output.file.path != "" {
				line += "; output in " + step.output.file.path
			} else {
				line += "; output not kept: " + step.output.file.err.Error()
			}
		}
	}
	p.mu.Lock()
	p.current = step
	p.mu.Unlock()
	p.logf("%s", line)
	if p.heartbeat > 0 && p.log != nil {
		step.stop = make(chan struct{})
		step.done = make(chan struct{})
		go step.beat(p.heartbeat)
	}
	return step
}

func (p *buildProgress) finish() {
	p.mu.Lock()
	current := p.current
	p.mu.Unlock()
	if current != nil {
		current.end(errors.New("build ended"))
	}
	if p.dir == "" {
		return
	}
	p.mu.Lock()
	body, err := json.MarshalIndent(timingRecord{Steps: p.steps}, "", "  ")
	p.mu.Unlock()
	if err == nil {
		err = writeNewFile(filepath.Join(p.dir, timingFileName), append(body, '\n'))
	}
	if err != nil {
		p.logf("build timing not recorded: %v", err)
	}
}

func (p *buildProgress) logf(format string, args ...any) {
	if p.log == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	_, _ = fmt.Fprintf(p.log, "project-image: "+format+"\n", args...)
}

func (p *buildProgress) estimate(name string) string {
	if p.previous == nil {
		return "no earlier build on record"
	}
	step, ok := p.previous[name]
	if !ok {
		return "the last recorded build has no such step"
	}
	took := (time.Duration(step.DurationMS) * time.Millisecond).Round(time.Second)
	if step.Outcome != outcomePassed {
		return fmt.Sprintf("it took %s in the last recorded build (%s)", took, step.Outcome)
	}
	return fmt.Sprintf("it took %s in the last recorded build", took)
}

const (
	outcomePassed = "passed"
	outcomeFailed = "failed"
)

type buildStep struct {
	progress *buildProgress
	name     string
	started  time.Time
	output   *stepWriter
	stop     chan struct{}
	done     chan struct{}
	ended    bool
}

func (s *buildStep) beat(interval time.Duration) {
	defer close(s.done)
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-s.stop:
			return
		case <-ticker.C:
			elapsed := time.Since(s.started).Round(time.Second)
			s.progress.logf("still %s: %s elapsed; %s", s.name, elapsed, s.progress.estimate(s.name))
		}
	}
}

func (s *buildStep) end(err error) {
	if s.ended {
		return
	}
	s.ended = true
	if s.stop != nil {
		close(s.stop)
		<-s.done
	}
	if s.output != nil {
		s.output.close()
	}
	outcome := outcomePassed
	if err != nil {
		outcome = outcomeFailed
	}
	p := s.progress
	p.mu.Lock()
	defer p.mu.Unlock()
	p.steps = append(p.steps, stepTiming{
		Name: s.name, DurationMS: time.Since(s.started).Milliseconds(), Outcome: outcome,
	})
	if p.current == s {
		p.current = nil
	}
}

func (s *buildStep) writer() io.Writer {
	if s.output == nil {
		return nil
	}
	return s.output
}

func (s *buildStep) logNote() string {
	if s.output == nil || s.output.file == nil {
		return ""
	}
	file := s.output.file
	switch {
	case file.path == "":
		return "full output not kept: " + file.err.Error()
	case file.err != nil:
		return fmt.Sprintf("full output incomplete: %s: %v", file.path, file.err)
	case file.capped:
		return fmt.Sprintf("full output, cut at %d bytes: %s", file.limit, file.path)
	}
	return "full output: " + file.path
}

func (s *buildStep) noteSuffix() string {
	if note := s.logNote(); note != "" {
		return " (" + note + ")"
	}
	return ""
}

func (s *buildStep) proofOutput(output []byte) string {
	described := boundedOutput(output)
	if summary := s.output.failingTests(); summary != "" {
		described = "failing Go tests:\n" + summary + "\noutput tail:\n" + described
	}
	if note := s.logNote(); note != "" {
		described += "\n" + note
	}
	return described
}

type stepWriter struct {
	mu    sync.Mutex
	tests failingTests
	file  *stepLog
}

func (w *stepWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	_, _ = w.tests.Write(p)
	if w.file != nil {
		w.file.write(p)
	}
	return len(p), nil
}

func (w *stepWriter) failingTests() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.tests.summary()
}

func (w *stepWriter) close() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.file != nil {
		w.file.close()
	}
}

type stepLog struct {
	file    *os.File
	path    string
	limit   int64
	written int64
	capped  bool
	err     error
}

func openStepLog(dir string, index int, name string) *stepLog {
	path := filepath.Join(dir, fmt.Sprintf("%02d-%s.log", index, stepSlug(name)))
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) //nolint:gosec // G304: the builder's own log directory plus a slug of a fixed step name
	if err != nil {
		return &stepLog{err: err}
	}
	return &stepLog{file: file, path: path, limit: maxStepLogBytes}
}

func (l *stepLog) write(p []byte) {
	if l.file == nil || l.err != nil || l.capped {
		return
	}
	room := l.limit - l.written
	chunk := p
	if int64(len(chunk)) > room {
		chunk = chunk[:room]
		l.capped = true
	}
	n, err := l.file.Write(chunk)
	l.written += int64(n)
	if err != nil {
		l.err = err
		return
	}
	if l.capped {
		if _, err := fmt.Fprintf(l.file,
			"\n[freeside: log stopped at %d bytes; the step's output went on]\n", l.limit); err != nil {
			l.err = err
		}
	}
}

func (l *stepLog) close() {
	if l.file == nil {
		return
	}
	if err := l.file.Close(); err != nil && l.err == nil {
		l.err = err
	}
	l.file = nil
}

func stepSlug(name string) string {
	return strings.Trim(stepSlugRun.ReplaceAllString(strings.ToLower(name), "-"), "-")
}

func writeNewFile(path string, body []byte) error {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) //nolint:gosec // G304: a fixed name under the builder's own log directory
	if err != nil {
		return err
	}
	_, writeErr := file.Write(body)
	return errors.Join(writeErr, file.Close())
}
