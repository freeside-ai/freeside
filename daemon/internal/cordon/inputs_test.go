package cordon

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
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
	return runnerio.InputFile{
		Name: domain.TaskAttachmentName(name), Digest: domain.Digest(contentaddr.Sum([]byte(body))), SizeBytes: int64(len(body)),
	}
}

func withInputs(req LaunchRequest, bodies map[string]string, names ...string) LaunchRequest {
	blobs := memoryBlobs{}
	for _, name := range names {
		f := inputFile(name, bodies[name])
		blobs[f.Digest] = []byte(bodies[name])
		req.Inputs = append(req.Inputs, f)
	}
	req.InputBlobs = blobs
	return req
}

var fixtureInputs = map[string]string{
	"task/notes.txt":     "the operator's notes",
	"discussion/3/1.png": "a stand-in for an image",
}

func TestLaunchStagesItsInputFilesAndReleaseRemovesThem(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	synctest.Test(t, func(t *testing.T) {
		const id = "run-inputs"
		l := layoutFor(cfg.RunsRoot, id)
		staged := map[string]string{}
		b := fakeBackend(t, cfg, &fakeLauncher{host: newFakeHost(), script: func(_ processSpec, p *fakeProcess) {
			for name := range fixtureInputs {
				body, _ := os.ReadFile(filepath.Join(l.inputs, filepath.FromSlash(name)))
				staged[name] = string(body)
			}
			p.exit(0)
		}})
		if _, err := b.Launch(t.Context(), withInputs(request(id), fixtureInputs, "task/notes.txt", "discussion/3/1.png")); err != nil {
			t.Fatalf("Launch: %v", err)
		}
		for name, want := range fixtureInputs {
			if staged[name] != want {
				t.Errorf("the agent started with %q holding %q, want %q", name, staged[name], want)
			}
			path := filepath.Join(l.inputs, filepath.FromSlash(name))
			if info, err := os.Lstat(path); err != nil || info.Mode() != 0o400 {
				t.Errorf("%s: %v, %v; want a regular file of mode 0400", name, info, err)
			}
			if info, err := os.Lstat(filepath.Dir(path)); err != nil || info.Mode().Perm() != 0o700 {
				t.Errorf("%s's directory: %v, %v; want mode 0700", name, info, err)
			}
		}
		if err := b.ReleaseFinished(t.Context(), []string{id}); err != nil {
			t.Fatalf("ReleaseFinished: %v", err)
		}
		if exists(t, l.dir) {
			t.Fatal("the released launch's directory, with its input files, is still there")
		}
	})
}

func TestLaunchRefusesInputBytesThatDontMatchTheAdmittedFile(t *testing.T) {
	t.Parallel()
	const name, body = "task/notes.txt", "the admitted bytes"
	for _, row := range []struct {
		name, served string
	}{
		{"shorter", body[:len(body)-1]},
		{"longer", body + "!"},
		{"altered", strings.ToUpper(body)},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			cfg := testConfig(t)
			synctest.Test(t, func(t *testing.T) {
				l := &fakeLauncher{host: newFakeHost()}
				seeder := &fakeSeeder{}
				b, err := New(cfg, seeder)
				if err != nil {
					t.Fatal(err)
				}
				useFakes(b, l)
				supervisors := 0
				start := b.startSupervisor
				b.startSupervisor = func(spec supervisorSpec) (supervisorProcess, error) {
					supervisors++
					return start(spec)
				}
				req := request("run-mismatch")
				f := inputFile(name, body)
				req.Inputs, req.InputBlobs = []runnerio.InputFile{f}, memoryBlobs{f.Digest: []byte(row.served)}
				if _, err := b.Launch(t.Context(), req); !errors.Is(err, ErrInputMismatch) {
					t.Fatalf("Launch = %v, want %v", err, ErrInputMismatch)
				}
				if supervisors != 0 || len(l.specs) != 0 || seeder.calls != 0 {
					t.Fatalf("started %d supervisors and %d processes and seeded %d times, want none", supervisors, len(l.specs), seeder.calls)
				}
			})
		})
	}
}

func TestLaunchRefusesInputFilesAdmissionWouldRefuse(t *testing.T) {
	t.Parallel()
	good := inputFile("task/notes.txt", "notes")
	source := memoryBlobs{good.Digest: []byte("notes")}
	outside := good
	outside.Name = "../notes.txt"
	oversize := good
	oversize.SizeBytes = domain.MaxTaskAttachmentsTotalBytes + 1
	for _, row := range []struct {
		name   string
		inputs []runnerio.InputFile
		blobs  runnerio.InputBlobSource
	}{
		{"no source for the bytes", []runnerio.InputFile{good}, nil},
		{"a name outside the directory", []runnerio.InputFile{outside}, source},
		{"one name twice", []runnerio.InputFile{good, good}, source},
		{"past the size limit", []runnerio.InputFile{oversize}, source},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			cfg := testConfig(t)
			b := fakeBackend(t, cfg, &fakeLauncher{host: newFakeHost()})
			req := request("run-refused")
			req.Inputs, req.InputBlobs = row.inputs, row.blobs
			if _, err := b.Launch(t.Context(), req); err == nil {
				t.Fatal("Launch accepted the input files")
			}
			if exists(t, layoutFor(cfg.RunsRoot, "run-refused").dir) {
				t.Fatal("the refused launch has a directory")
			}
		})
	}
}
