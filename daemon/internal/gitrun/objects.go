package gitrun

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strconv"

	"github.com/freeside-ai/freeside/daemon/internal/procbound"
)

type ObjectType string

const (
	ObjectBlob   ObjectType = "blob"
	ObjectTree   ObjectType = "tree"
	ObjectCommit ObjectType = "commit"
	ObjectTag    ObjectType = "tag"
)

var AllObjectTypes = []ObjectType{ObjectBlob, ObjectTree, ObjectCommit, ObjectTag}

func (t ObjectType) valid() bool {
	switch t {
	case ObjectBlob, ObjectTree, ObjectCommit, ObjectTag:
		return true
	default:
		return false
	}
}

type ObjectInfo struct {
	ID   string
	Type ObjectType
	Size int64
}

var ErrObjectMissing = errors.New("git object is missing")

var (
	errBatchResponse = errors.New("malformed cat-file batch response")
	errCallCancelled = errors.New("call cancelled")
)

const (
	batchCheckMode   = "--batch-check"
	batchMode        = "--batch"
	batchStderrBytes = 4096
)

type ObjectReader struct {
	runner  *Runner
	session context.Context
	idLen   int
	check   *batchProcess
	content *batchProcess
	body    *objectBody
	err     error
}

func (r *Runner) Objects(session context.Context) *ObjectReader {
	var idLen int
	switch r.format {
	case "sha1":
		idLen = 40
	case "sha256":
		idLen = 64
	}
	return &ObjectReader{runner: r, session: session, idLen: idLen}
}

func (o *ObjectReader) Info(ctx context.Context, id string) (ObjectInfo, error) {
	p, err := o.begin(ctx, id, &o.check, batchCheckMode)
	if err != nil {
		return ObjectInfo{}, err
	}
	release := watch(ctx, p)
	info, err := o.exchange(p, id)
	if cancelled := !release() || o.session.Err() != nil; cancelled && err == nil {
		err = errCallCancelled
	}
	if err != nil {
		return ObjectInfo{}, o.fail(ctx, p, err)
	}
	return info, nil
}

func (o *ObjectReader) Open(ctx context.Context, id string) (ObjectInfo, io.Reader, error) {
	p, err := o.begin(ctx, id, &o.content, batchMode)
	if err != nil {
		return ObjectInfo{}, nil, err
	}
	release := watch(ctx, p)
	info, err := o.exchange(p, id)
	if err != nil {
		release()
		return ObjectInfo{}, nil, o.fail(ctx, p, err)
	}
	o.body = &objectBody{reader: o, process: p, ctx: ctx, release: release, id: id, remaining: info.Size}
	return info, o.body, nil
}

func (o *ObjectReader) Close() error {
	o.stop()
	if o.err == nil {
		o.err = &GitError{Args: []string{"cat-file"}, Class: o.runner.class, Err: errors.New("object reader closed")}
	}
	return nil
}

func (o *ObjectReader) begin(ctx context.Context, id string, slot **batchProcess, mode string) (*batchProcess, error) {
	if o.err != nil {
		return nil, o.err
	}
	if err := o.finishBody(); err != nil {
		return nil, err
	}
	if o.idLen == 0 {
		return nil, o.fail(ctx, nil, fmt.Errorf("runner is not pinned to a sha1 or sha256 checkout (format %q)", o.runner.format))
	}
	if !o.validID(id) {
		return nil, o.fail(ctx, nil, fmt.Errorf("object ID %q is not a full %d-character lowercase hex name", id, o.idLen))
	}
	if err := ctx.Err(); err != nil {
		return nil, o.fail(ctx, nil, err)
	}
	if *slot == nil {
		p, err := o.start(mode)
		if err != nil {
			return nil, o.fail(ctx, nil, err)
		}
		*slot = p
	}
	return *slot, nil
}

func (o *ObjectReader) validID(id string) bool {
	if len(id) != o.idLen {
		return false
	}
	for i := range len(id) {
		if c := id[i]; (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

func (o *ObjectReader) exchange(p *batchProcess, id string) (ObjectInfo, error) {
	if _, err := io.WriteString(p.stdin, id+"\n"); err != nil {
		return ObjectInfo{}, fmt.Errorf("write request: %w", err)
	}
	line, err := p.stdout.ReadSlice('\n')
	if err != nil {
		if errors.Is(err, io.EOF) {
			err = io.ErrUnexpectedEOF
		}
		return ObjectInfo{}, fmt.Errorf("read header for %s: %w", id, err)
	}
	header := line[:len(line)-1]
	if string(header) == id+" missing" {
		return ObjectInfo{}, fmt.Errorf("%s: %w", id, ErrObjectMissing)
	}
	fields := bytes.Split(header, []byte{' '})
	if len(fields) != 3 || string(fields[0]) != id {
		return ObjectInfo{}, fmt.Errorf("header %q for %s: %w", header, id, errBatchResponse)
	}
	info := ObjectInfo{ID: id, Type: ObjectType(fields[1])}
	size, ok := parseSize(fields[2])
	if !info.Type.valid() || !ok {
		return ObjectInfo{}, fmt.Errorf("header %q for %s: %w", header, id, errBatchResponse)
	}
	info.Size = size
	return info, nil
}

func parseSize(field []byte) (int64, bool) {
	if len(field) == 0 {
		return 0, false
	}
	for _, c := range field {
		if c < '0' || c > '9' {
			return 0, false
		}
	}
	size, err := strconv.ParseInt(string(field), 10, 64)
	return size, err == nil
}

func (o *ObjectReader) finishBody() error {
	b := o.body
	if b == nil {
		return nil
	}
	if b.remaining != 0 {
		return o.fail(b.ctx, b.process, fmt.Errorf("content of %s left with %d bytes unread", b.id, b.remaining))
	}
	delimiter, err := b.process.stdout.ReadByte()
	cancelled := !b.release() || o.session.Err() != nil
	o.body = nil
	switch {
	case err != nil:
		if errors.Is(err, io.EOF) {
			err = io.ErrUnexpectedEOF
		}
		return o.fail(b.ctx, b.process, fmt.Errorf("read delimiter after %s: %w", b.id, err))
	case delimiter != '\n':
		return o.fail(b.ctx, b.process, fmt.Errorf("delimiter %q after %s: %w", delimiter, b.id, errBatchResponse))
	case cancelled:
		return o.fail(b.ctx, b.process, errCallCancelled)
	}
	b.finished = true
	return nil
}

func (o *ObjectReader) fail(ctx context.Context, p *batchProcess, cause error) error {
	if o.err != nil {
		return o.err
	}
	for _, c := range []context.Context{ctx, o.session} {
		if c != nil && c.Err() != nil && !errors.Is(cause, c.Err()) {
			cause = fmt.Errorf("%w: %w", cause, c.Err())
		}
	}
	o.stop()
	gitErr := &GitError{Args: []string{"cat-file"}, Class: o.runner.class, Err: cause}
	if p != nil {
		gitErr.Args = p.args
		gitErr.Stderr = string(p.stderr.Bytes())
	}
	o.err = gitErr
	return o.err
}

func (o *ObjectReader) stop() {
	if o.body != nil {
		o.body.release()
		o.body = nil
	}
	for _, p := range []*batchProcess{o.check, o.content} {
		if p != nil {
			p.stop()
		}
	}
}

func watch(ctx context.Context, p *batchProcess) func() bool {
	killed := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		defer close(killed)
		_ = p.cmd.Cancel()
	})
	return func() bool {
		if stop() {
			return true
		}
		<-killed
		return false
	}
}

type batchProcess struct {
	args    []string
	cmd     *exec.Cmd
	stdin   io.WriteCloser
	stdout  *bufio.Reader
	stderr  *procbound.TailBuffer
	stopped bool
}

func (o *ObjectReader) start(mode string) (*batchProcess, error) {
	if err := o.session.Err(); err != nil {
		return nil, err
	}
	args := []string{"cat-file", mode}
	r := o.runner
	cmd := exec.CommandContext(o.session, r.gitPath, r.argv(args)...) //nolint:gosec // G204: fixed plumbing argv; validated object IDs travel over stdin
	cmd.Dir = r.dir
	cmd.Env = r.env
	procbound.Bind(cmd, procbound.DefaultWaitDelay)
	stderr := procbound.NewTailBuffer(batchStderrBytes)
	cmd.Stderr = stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return &batchProcess{args: args, cmd: cmd, stdin: stdin, stdout: bufio.NewReader(stdout), stderr: stderr}, nil
}

func (p *batchProcess) stop() {
	if p.stopped {
		return
	}
	p.stopped = true
	_ = p.stdin.Close()
	_ = p.cmd.Cancel()
	_ = p.cmd.Wait()
	procbound.Reap(p.cmd)
}

type objectBody struct {
	reader    *ObjectReader
	process   *batchProcess
	ctx       context.Context
	release   func() bool
	id        string
	remaining int64
	finished  bool
}

func (b *objectBody) Read(buf []byte) (int, error) {
	if b.reader.body != b {
		if b.finished {
			return 0, io.EOF
		}
		return 0, b.reader.err
	}
	if b.remaining == 0 {
		if err := b.reader.finishBody(); err != nil {
			return 0, err
		}
		return 0, io.EOF
	}
	if int64(len(buf)) > b.remaining {
		buf = buf[:b.remaining]
	}
	n, err := b.process.stdout.Read(buf)
	b.remaining -= int64(n)
	if err != nil {
		if errors.Is(err, io.EOF) {
			err = io.ErrUnexpectedEOF
		}
		return n, b.reader.fail(b.ctx, b.process, fmt.Errorf("read content of %s: %w", b.id, err))
	}
	return n, nil
}
