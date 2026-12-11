package cordonhost

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/cordon"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
)

type memoryBlobs map[domain.Digest][]byte

func (m memoryBlobs) OpenContext(_ context.Context, digest domain.Digest) (io.ReadCloser, error) {
	body, ok := m[digest]
	if !ok {
		return nil, errors.New("no such blob")
	}
	return io.NopCloser(bytes.NewReader(body)), nil
}

func inputFile(name, body string) runnerio.InputFile {
	return runnerio.InputFile{Name: domain.TaskAttachmentName(name), Digest: digestOf(body), SizeBytes: int64(len(body))}
}

var fixtureInputs = map[string]string{
	"task/notes.txt":     "the operator's notes",
	"discussion/3/1.png": "a stand-in for an image",
}

func withInputs(req cordon.LaunchRequest) cordon.LaunchRequest {
	blobs := memoryBlobs{}
	for _, name := range []string{"task/notes.txt", "discussion/3/1.png"} {
		f := inputFile(name, fixtureInputs[name])
		blobs[f.Digest] = []byte(fixtureInputs[name])
		req.Inputs = append(req.Inputs, f)
	}
	req.InputBlobs = blobs
	return req
}

func stagesItsInputs(t *testing.T, staged map[string]string) func(context.Context, cordon.LaunchRequest) (cordon.LaunchResult, error) {
	t.Helper()
	dir := t.TempDir()
	return func(ctx context.Context, req cordon.LaunchRequest) (cordon.LaunchResult, error) {
		if err := cordon.StageInputs(ctx, dir, req.Inputs, req.InputBlobs); err != nil {
			return cordon.LaunchResult{}, err
		}
		for _, f := range req.Inputs {
			body, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(string(f.Name)))) //nolint:gosec // G304: the test's own directory
			if err != nil {
				return cordon.LaunchResult{}, err
			}
			staged[string(f.Name)] = string(body)
		}
		return cordon.LaunchResult{EndedBy: cordon.EndedByExited}, nil
	}
}

func TestServedLaunchCarriesItsInputFiles(t *testing.T) {
	t.Parallel()
	staged := map[string]string{}
	backend := &fakeServed{digest: digestOf("config")}
	backend.launch = stagesItsInputs(t, staged)
	s := serve(t, "build", backend)
	c := newTestClient(t, s.socket, "build", &countingSeeder{}, &collectingRecorder{})
	if _, err := c.Launch(t.Context(), withInputs(launchRequest(t, "run-1"))); err != nil {
		t.Fatalf("Launch: %v", err)
	}
	for name, want := range fixtureInputs {
		if staged[name] != want {
			t.Errorf("the launcher's backend staged %q as %q, want %q", name, staged[name], want)
		}
	}
	if len(staged) != len(fixtureInputs) {
		t.Errorf("the launcher's backend staged %v", staged)
	}
	for what, dir := range map[string]string{"the launcher's seed root": s.seeds, "the client's input directory": filepath.Join(c.cfg.ScratchRoot, "inputs")} {
		if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
			t.Errorf("%s keeps %v, %v", what, entries, err)
		}
	}
}

func TestReleasingARunRemovesInputFilesARestartLeftStaged(t *testing.T) {
	t.Parallel()
	s := serve(t, "build", &fakeServed{digest: digestOf("config")})
	c := newTestClient(t, s.socket, "build", &countingSeeder{}, &collectingRecorder{})
	left := filepath.Join(c.cfg.ScratchRoot, "inputs", "run-1")
	other := filepath.Join(c.cfg.ScratchRoot, "inputs", "run-2")
	for _, dir := range []string{left, other} {
		if err := os.MkdirAll(filepath.Join(dir, "task"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "task", "notes.txt"), []byte("the operator's notes"), 0o400); err != nil {
			t.Fatal(err)
		}
	}
	if err := c.ReleaseFinished(t.Context(), []string{"run-1"}); err != nil {
		t.Fatalf("ReleaseFinished: %v", err)
	}
	if _, err := os.Lstat(left); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the released run's staged input files stayed: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(other, "task", "notes.txt")); err != nil {
		t.Fatalf("releasing one run removed another's staged input files: %v", err)
	}
}

func TestAClientRefusesInputBytesThatDontMatchBeforeItDials(t *testing.T) {
	t.Parallel()
	backend := &fakeServed{digest: digestOf("config")}
	backend.launch = func(context.Context, cordon.LaunchRequest) (cordon.LaunchResult, error) {
		return cordon.LaunchResult{}, errors.New("a launch whose input files did not match started")
	}
	s := serve(t, "build", backend)
	seeder := &countingSeeder{}
	c := newTestClient(t, s.socket, "build", seeder, &collectingRecorder{})
	req := launchRequest(t, "run-1")
	f := inputFile("task/notes.txt", "the operator's notes")
	req.Inputs, req.InputBlobs = []runnerio.InputFile{f}, memoryBlobs{f.Digest: []byte("the operator's n0tes")}
	if _, err := c.Launch(t.Context(), req); !errors.Is(err, cordon.ErrInputMismatch) {
		t.Fatalf("Launch = %v, want %v", err, cordon.ErrInputMismatch)
	}
	if got := s.kinds(); len(got) != 0 || seeder.calls != 0 {
		t.Fatalf("the client sent %v and seeded %d times for input files that did not match", got, seeder.calls)
	}
	if entries, err := os.ReadDir(filepath.Join(c.cfg.ScratchRoot, "inputs")); err != nil || len(entries) != 0 {
		t.Fatalf("the client's input directory keeps %v, %v", entries, err)
	}
}

type heldBlobs struct {
	memoryBlobs
	opened, release chan struct{}
}

func (b heldBlobs) OpenContext(ctx context.Context, digest domain.Digest) (io.ReadCloser, error) {
	close(b.opened)
	<-b.release
	return b.memoryBlobs.OpenContext(ctx, digest)
}

func TestALaunchStagingItsInputFilesIsOnItsWay(t *testing.T) {
	t.Parallel()
	backend := &fakeServed{digest: digestOf("config")}
	backend.launch = stagesItsInputs(t, map[string]string{})
	s := serve(t, "build", backend)
	c := newTestClient(t, s.socket, "build", &countingSeeder{}, &collectingRecorder{})
	req := launchRequest(t, "run-1")
	f := inputFile("task/notes.txt", "the operator's notes")
	blobs := heldBlobs{memoryBlobs{f.Digest: []byte("the operator's notes")}, make(chan struct{}), make(chan struct{})}
	req.Inputs, req.InputBlobs = []runnerio.InputFile{f}, blobs
	returned := make(chan error, 1)
	go func() {
		_, err := c.Launch(t.Context(), req)
		returned <- err
	}()
	<-blobs.opened
	if !c.Starting() {
		t.Error("a launch still staging its input files isn't on its way, so a lost host could settle under it")
	}
	close(blobs.release)
	if err := <-returned; err != nil {
		t.Fatalf("Launch: %v", err)
	}
	if c.Starting() {
		t.Error("a returned launch is still on its way")
	}
}

type cutBlobs struct{ memoryBlobs }

func (b cutBlobs) OpenContext(ctx context.Context, digest domain.Digest) (io.ReadCloser, error) {
	body, err := b.memoryBlobs.OpenContext(ctx, digest)
	if err != nil {
		return nil, err
	}
	return struct {
		io.Reader
		io.Closer
	}{io.MultiReader(io.LimitReader(body, 4), cutReader{}), body}, nil
}

type cutReader struct{}

func (cutReader) Read([]byte) (int, error) { return 0, errors.New("the blob store went away") }

func TestALaunchWhoseInputFilesFailToStageNeverStarts(t *testing.T) {
	t.Parallel()
	backend := &fakeServed{digest: digestOf("config")}
	backend.launch = func(context.Context, cordon.LaunchRequest) (cordon.LaunchResult, error) {
		return cordon.LaunchResult{}, errors.New("a launch whose input files never arrived started")
	}
	s := serve(t, "build", backend)
	c := newTestClient(t, s.socket, "build", &countingSeeder{}, &collectingRecorder{})
	req := withInputs(launchRequest(t, "run-1"))
	req.InputBlobs = cutBlobs{req.InputBlobs.(memoryBlobs)}
	_, err := c.Launch(t.Context(), req)
	if err == nil || errors.Is(err, cordon.ErrDetached) || !strings.Contains(err.Error(), "input files") {
		t.Fatalf("Launch = %v, want the input files' refusal", err)
	}
	if got := s.kinds(); len(got) != 0 {
		t.Fatalf("the client sent %v for input files it could not read", got)
	}
}

func rawLaunch(t *testing.T, s *testLauncher, listed []runnerio.InputFile, inputs func(*tar.Writer), cutAt ...int) *replyBody {
	t.Helper()
	conn, err := net.Dial("unix", s.socket)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if err := conn.SetDeadline(time.Now().Add(30 * time.Second)); err != nil {
		t.Fatal(err)
	}
	launch := &launchBody{
		RunID: "run-1", Repository: "owner/repo", BaseRef: "main", BaseSHA: "0123456789abcdef0123456789abcdef01234567",
		Prompt: []byte("the prompt"), Args: []string{"-p"}, Token: []byte(fixtureToken),
	}
	for _, f := range listed {
		launch.Inputs = append(launch.Inputs, inputBody{Name: f.Name, Digest: f.Digest, SizeBytes: f.SizeBytes})
	}
	for _, f := range []frame{{Kind: kindHello, Hello: &helloBody{LauncherBuild: "build"}}, {Kind: kindLaunch, Launch: launch}} {
		if err := writeFrame(conn, f); err != nil {
			t.Fatal(err)
		}
	}
	seed := seedOf(t, func(tw *tar.Writer) {
		_ = tw.WriteHeader(&tar.Header{Name: "README", Typeflag: tar.TypeReg, Mode: 0o600, Size: 1})
		_, _ = tw.Write([]byte("x"))
	})
	stream := seedOf(t, inputs).Bytes()
	go func() {
		_, _ = conn.Write(seed.Bytes())
		if len(cutAt) == 0 {
			_, _ = conn.Write(stream)
			return
		}
		_, _ = conn.Write(stream[:cutAt[0]])
		_ = conn.(*net.UnixConn).CloseWrite()
	}()
	if _, err := readFrame(conn, true); err != nil {
		t.Fatal(err)
	}
	reply, err := readFrame(conn, false)
	if err != nil || reply.Reply == nil {
		t.Fatalf("the launcher's reply = %+v, %v", reply, err)
	}
	return reply.Reply
}

func tarFile(tw *tar.Writer, name, body string) {
	_ = tw.WriteHeader(&tar.Header{Name: name, Typeflag: tar.TypeReg, Mode: 0o600, Size: int64(len(body))})
	_, _ = tw.Write([]byte(body))
}

func tarDir(tw *tar.Writer, name string) {
	_ = tw.WriteHeader(&tar.Header{Name: name, Typeflag: tar.TypeDir, Mode: 0o700})
}

func TestTheLauncherRechecksTheInputBytesItReceived(t *testing.T) {
	t.Parallel()
	notes := inputFile("task/notes.txt", "the operator's notes")
	cases := map[string]struct {
		body  string
		start bool
	}{
		"the listed bytes": {body: "the operator's notes", start: true},
		"altered bytes":    {body: "the operator's n0tes"},
		"shorter bytes":    {body: "the operator's"},
	}
	for name, row := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			staged := map[string]string{}
			backend := &fakeServed{digest: digestOf("config")}
			backend.launch = stagesItsInputs(t, staged)
			s := serve(t, "build", backend)
			reply := rawLaunch(t, s, []runnerio.InputFile{notes}, func(tw *tar.Writer) {
				tarDir(tw, "task")
				tarFile(tw, "task/notes.txt", row.body)
			})
			if row.start {
				if reply.Error != nil || reply.End == nil || staged["task/notes.txt"] != row.body {
					t.Fatalf("the reply = %+v with %v staged, want an end", reply, staged)
				}
				return
			}
			if reply.Error == nil || !strings.Contains(reply.Error.Message, cordon.ErrInputMismatch.Error()) {
				t.Fatalf("the reply = %+v, want the mismatch's refusal", reply)
			}
			if entries, err := os.ReadDir(s.seeds); err != nil || len(entries) != 0 {
				t.Fatalf("the seed root keeps %v, %v", entries, err)
			}
		})
	}
}

func TestTheLauncherRefusesInputFilesTheLaunchDidNotList(t *testing.T) {
	t.Parallel()
	notes := inputFile("task/notes.txt", "the operator's notes")
	outside := notes
	outside.Name = "../notes.txt"
	cases := map[string]struct {
		listed []runnerio.InputFile
		build  func(*tar.Writer)
	}{
		"an unlisted file": {listed: []runnerio.InputFile{notes}, build: func(tw *tar.Writer) {
			tarDir(tw, "task")
			tarFile(tw, "task/notes.txt", "the operator's notes")
			tarFile(tw, "task/planted", "x")
		}},
		"another name in a listed file's place": {listed: []runnerio.InputFile{notes}, build: func(tw *tar.Writer) {
			tarDir(tw, "task")
			tarFile(tw, "task/other.txt", "the operator's notes")
		}},
		"a file where no file was listed": {build: func(tw *tar.Writer) { tarFile(tw, "planted", "x") }},
		"a listed name as a link": {listed: []runnerio.InputFile{notes}, build: func(tw *tar.Writer) {
			tarDir(tw, "task")
			_ = tw.WriteHeader(&tar.Header{Name: "task/notes.txt", Typeflag: tar.TypeSymlink, Linkname: "/etc/hosts", Mode: 0o700})
		}},
		"a listed directory as a link": {listed: []runnerio.InputFile{notes}, build: func(tw *tar.Writer) {
			_ = tw.WriteHeader(&tar.Header{Name: "task", Typeflag: tar.TypeSymlink, Linkname: "..", Mode: 0o700})
			tarFile(tw, "task/notes.txt", "the operator's notes")
		}},
		"a listed file as a directory": {listed: []runnerio.InputFile{notes}, build: func(tw *tar.Writer) {
			tarDir(tw, "task")
			tarDir(tw, "task/notes.txt")
		}},
		"bytes past the listed total": {listed: []runnerio.InputFile{notes}, build: func(tw *tar.Writer) {
			tarDir(tw, "task")
			tarFile(tw, "task/notes.txt", "the operator's notes and more")
		}},
		"a listed file twice": {listed: []runnerio.InputFile{inputFile("task/notes.txt", "xx")}, build: func(tw *tar.Writer) {
			tarDir(tw, "task")
			tarFile(tw, "task/notes.txt", "x")
			tarFile(tw, "task/notes.txt", "x")
		}},
		"a list admission would refuse": {listed: []runnerio.InputFile{outside}, build: func(*tar.Writer) {}},
	}
	for name, row := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			backend := &fakeServed{digest: digestOf("config")}
			backend.launch = func(context.Context, cordon.LaunchRequest) (cordon.LaunchResult, error) {
				return cordon.LaunchResult{}, errors.New("a launch whose input files were refused started")
			}
			s := serve(t, "build", backend)
			reply := rawLaunch(t, s, row.listed, row.build)
			if reply.Error == nil || reply.Error.Code != codeInternal || !strings.Contains(reply.Error.Message, "input files") {
				t.Fatalf("the reply = %+v, want the input files' refusal", reply)
			}
			backend.mu.Lock()
			launches := backend.launches
			backend.mu.Unlock()
			if launches != 0 {
				t.Fatal("the backend launched")
			}
			if entries, err := os.ReadDir(s.seeds); err != nil || len(entries) != 0 {
				t.Fatalf("the seed root keeps %v, %v", entries, err)
			}
		})
	}
}

func TestAnInputStreamCutMidFileStartsNoLaunch(t *testing.T) {
	t.Parallel()
	body := strings.Repeat("y", 4<<10)
	backend := &fakeServed{digest: digestOf("config")}
	backend.launch = func(context.Context, cordon.LaunchRequest) (cordon.LaunchResult, error) {
		return cordon.LaunchResult{}, errors.New("a launch whose input files were cut short started")
	}
	s := serve(t, "build", backend)
	reply := rawLaunch(t, s, []runnerio.InputFile{inputFile("task/notes.txt", body)}, func(tw *tar.Writer) {
		tarDir(tw, "task")
		tarFile(tw, "task/notes.txt", body)
	}, 2<<10)
	if reply.Error == nil || !strings.Contains(reply.Error.Message, "input files") {
		t.Fatalf("the reply = %+v, want the input files' refusal", reply)
	}
	if entries, err := os.ReadDir(s.seeds); err != nil || len(entries) != 0 {
		t.Fatalf("the seed root keeps %v, %v", entries, err)
	}
}

func TestInputRulesFitTheTreeTheClientWrites(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("d", domain.MaxTaskAttachmentSegmentBytes)
	deep := fmt.Sprintf("task/%s/%s.txt", long, strings.Repeat("f", domain.MaxTaskAttachmentSegmentBytes-len(".txt")))
	bodies := []string{"x", "", strings.Repeat("y", 2*streamChunk+1), "z"}
	files := []runnerio.InputFile{
		inputFile(deep, bodies[0]), inputFile("task/empty", bodies[1]),
		inputFile("discussion/3/1.png", bodies[2]), inputFile(`task/back\slash.txt`, bodies[3]),
	}
	blobs := memoryBlobs{}
	for i, body := range bodies {
		blobs[files[i].Digest] = []byte(body)
	}
	src := t.TempDir()
	if err := cordon.StageInputs(t.Context(), src, files, blobs); err != nil {
		t.Fatal(err)
	}
	var stream bytes.Buffer
	if err := writeTree(&stream, src); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(t.TempDir(), "inputs")
	if err := readTree(&stream, dst, inputRules(files)); err != nil {
		t.Fatalf("readTree: %v", err)
	}
	if err := cordon.StageInputs(t.Context(), t.TempDir(), files, stagedInputsOf(dst, files)); err != nil {
		t.Fatalf("the received files fail the backend's check: %v", err)
	}
}
