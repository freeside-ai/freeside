package cordonhost

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/acp"
	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/cordon"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
)

type writerInputs struct{}

func (writerInputs) OpenContext(context.Context, domain.Digest) (io.ReadCloser, error) {
	return io.NopCloser(strings.NewReader("png")), nil
}

func writerRequest(runID string) cordon.AntigravityWriterRequest {
	prompt := []byte("# Instructions\n\n# Work\n")
	inputs := []runnerio.InputFile{{Name: "task/shot.png", Digest: domain.Digest(contentaddr.Sum([]byte("png"))), SizeBytes: 3}}
	return cordon.AntigravityWriterRequest{
		Launch: runnerio.ACPWriterLaunch{
			InvocationID: "inv-1", RunID: runID, WorkflowRunID: "workflow-1",
			AdmissionID: domain.Digest(contentaddr.Sum([]byte("admission"))),
			Base:        domain.BaseRevision{Repo: "owner/repo", RepositoryID: 7, BaseRef: "refs/heads/main", BaseSHA: fixtureBaseSHA},
			Host:        "h0123456789abcdef", Class: domain.BackendCordonedHostProcess,
			Harness: domain.HarnessClientAntigravityCLI, Model: "gemini-4-neon", Effort: "high",
			PromptDelivery: runnerio.AntigravityACPPromptDelivery, PromptDigest: domain.Digest(contentaddr.Sum(prompt)),
			InputsDigest: runnerio.InputFilesDigest(inputs),
		},
		Prompt: prompt, Home: cordon.NewAntigravityHome(), RequireProof: true, Inputs: inputs, InputBlobs: writerInputs{},
		ProtectedPaths: []string{"deploy/**"},
	}
}

func writerEvidence(launch runnerio.ACPWriterLaunch, end runnerio.ACPWriterEnd) *runnerio.ACPWriterEvidence {
	return &runnerio.ACPWriterEvidence{
		Version: runnerio.ACPWriterEvidenceVersion, Launch: launch, End: end, SignedOut: new(false),
		Relay: acp.Result{Turns: []acp.TurnResult{
			{Ordinal: 1, Outcome: acp.OutcomeSuperseded},
			{Ordinal: 2, Outcome: acp.OutcomeCompleted, StopReason: "end_turn", Usage: &acp.Usage{OutputTokens: new(int64(7))}},
		}},
	}
}

func TestAWriterRequestAndItsResultCrossWhole(t *testing.T) {
	t.Parallel()
	asked := writerRequest("run-1")
	want := writerEvidence(asked.Launch, cordon.ACPWriterEnd(cordon.EndedByExited, 0))
	s := serve(t, "build", &fakeServed{
		digest: digestOf("config"),
		writer: func(ctx context.Context, req cordon.AntigravityWriterRequest) (cordon.LaunchResult, error) {
			if req.Launch != asked.Launch || !bytes.Equal(req.Prompt, asked.Prompt) || req.Home != asked.Home ||
				!req.RequireProof || !slices.Equal(req.Inputs, asked.Inputs) || !slices.Equal(req.ProtectedPaths, asked.ProtectedPaths) {
				t.Errorf("the host was asked %+v, want %+v", req, asked)
			}
			body, err := req.InputBlobs.OpenContext(ctx, req.Inputs[0].Digest)
			if err != nil {
				return cordon.LaunchResult{}, err
			}
			defer func() { _ = body.Close() }()
			if got, err := io.ReadAll(body); err != nil || string(got) != "png" {
				t.Errorf("the input file crossed as %q, %v", got, err)
			}
			return cordon.LaunchResult{EndedBy: cordon.EndedByExited, Writer: want}, nil
		},
	})
	asked.Seeder = &countingSeeder{}
	got, err := newTestClient(t, s.socket, "build", &countingSeeder{}, &collectingRecorder{}).AntigravityWriter(t.Context(), asked)
	if err != nil || got.EndedBy != cordon.EndedByExited || !reflect.DeepEqual(got.Writer, want) {
		t.Fatalf("AntigravityWriter = %+v, %v; want %+v", got, err, want)
	}
}

func TestAWriterClientRefusesAReplyThatDoesNotProveItsLaunch(t *testing.T) {
	t.Parallel()
	asked := writerRequest("run-1")
	asked.Seeder = &countingSeeder{}
	clean := cordon.ACPWriterEnd(cordon.EndedByExited, 0)
	other := asked.Launch
	other.AdmissionID = domain.Digest(contentaddr.Sum([]byte("another admission")))
	signedOut := writerEvidence(asked.Launch, clean)
	signedOut.SignedOut = new(true)
	for name, evidence := range map[string]*runnerio.ACPWriterEvidence{
		"missing": nil, "another launch's": writerEvidence(other, clean), "signed out": signedOut,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := serve(t, "build", &fakeServed{
				digest: digestOf("config"),
				writer: func(context.Context, cordon.AntigravityWriterRequest) (cordon.LaunchResult, error) {
					return cordon.LaunchResult{EndedBy: cordon.EndedByExited, Writer: evidence}, nil
				},
			})
			c := newTestClient(t, s.socket, "build", &countingSeeder{}, &collectingRecorder{})
			_, err := c.AntigravityWriter(t.Context(), asked)
			if !errors.Is(err, runnerio.ErrACPWriterUnproven) {
				t.Fatalf("AntigravityWriter = %v, want ErrACPWriterUnproven", err)
			}
			if own := cordon.UnprovenWriterEvidence(&asked.Launch, err); cordon.WriterSignedOut(&asked.Launch, own) != (name == "signed out") {
				t.Fatalf("the refusal carries %+v", own)
			}
		})
	}
}

func TestAWriterFrameRefusesACredentialAndAMixedLaunch(t *testing.T) {
	t.Parallel()
	asked := writerRequest("run-1")
	body := antigravityWriterBody{
		Launch: asked.Launch, Prompt: asked.Prompt, Home: asked.Home.Locator(), Inputs: inputBodies(asked.Inputs),
	}
	read := func(f any) error {
		raw, err := json.Marshal(f)
		if err != nil {
			t.Fatal(err)
		}
		var size [4]byte
		binary.BigEndian.PutUint32(size[:], uint32(len(raw))) //nolint:gosec // G115: a short fixture
		_, err = readFrame(bytes.NewReader(append(size[:], raw...)), false)
		return err
	}
	if err := read(frame{Kind: kindAntigravityWriter, Writer: &body}); err != nil {
		t.Fatalf("a whole writer frame: %v", err)
	}
	withToken := map[string]any{}
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &withToken); err != nil {
		t.Fatal(err)
	}
	withToken["token"] = "a-placeholder"
	for name, f := range map[string]any{
		"a token":          map[string]any{"kind": kindAntigravityWriter, "antigravity_writer": withToken},
		"another launch":   frame{Kind: kindAntigravityWriter, Writer: &body, Launch: &launchBody{RunID: "run-1"}},
		"no writer":        frame{Kind: kindAntigravityWriter, Launch: &launchBody{RunID: "run-1"}},
		"a launch's frame": frame{Kind: kindLaunch, Writer: &body},
	} {
		if err := read(f); !errors.Is(err, ErrProtocol) {
			t.Errorf("a writer frame with %s = %v, want ErrProtocol", name, err)
		}
	}
}

func TestAServerRefusesAWriterRequestBeforeItStagesAnything(t *testing.T) {
	t.Parallel()
	asked := writerRequest("run-1")
	s, err := newServer("build", []served{&fakeServed{digest: digestOf("config")}}, Account{Name: "run", UID: 501},
		filepath.Join(shortDir(t), "seeds"), nil)
	if err != nil {
		t.Fatal(err)
	}
	for name, edit := range map[string]func(*antigravityWriterBody){
		"a home that's a path": func(b *antigravityWriterBody) { b.Home = "../agy" },
		"another prompt":       func(b *antigravityWriterBody) { b.Prompt = []byte("other work") },
		"another run's inputs": func(b *antigravityWriterBody) { b.Inputs = nil },
		"no model":             func(b *antigravityWriterBody) { b.Launch.Model = "" },
		"an unserved class":    func(b *antigravityWriterBody) { b.Launch.Class = domain.BackendUncordonedSimulatorHostProcess },
	} {
		body := antigravityWriterBody{
			Launch: asked.Launch, Prompt: asked.Prompt, Home: asked.Home.Locator(), Inputs: inputBodies(asked.Inputs),
		}
		edit(&body)
		unread := strings.NewReader("seed bytes")
		if _, _, refusal := s.receiveAntigravityWriter(unread, &body); refusal == nil || unread.Len() != len("seed bytes") {
			t.Errorf("%s: refusal %+v with %d seed bytes unread; want a refusal before any is read", name, refusal, unread.Len())
		}
	}
}

func TestAWritersExportKeepsItsResultThroughTheReceipt(t *testing.T) {
	t.Parallel()
	exp := exportFixture(t, map[string]string{"README": "the change\n"})
	launch := writerRequest("run-1").Launch
	exp.Writer = writerEvidence(launch, cordon.ACPWriterEnd(cordon.EndedByExited, 0))
	backend := &fakeServed{digest: digestOf("config")}
	backend.export = func(_ context.Context, req cordon.ExportRequest) (cordon.ExportResult, error) {
		if req.Writer == nil || *req.Writer != launch {
			t.Errorf("the host was asked to export for %+v, want %+v", req.Writer, launch)
		}
		return exp, nil
	}
	s := serve(t, "build", backend)
	places := newReceiptPlaces(t)
	ask := cordon.ExportRequest{RunID: "run-1", Writer: &launch}
	res, err := newReceiptClient(t, s.socket, places.root).Export(t.Context(), ask)
	if err != nil || !reflect.DeepEqual(res.Writer, exp.Writer) {
		t.Fatalf("Export = %+v, %v; want the writer's result", res, err)
	}

	fresh := newReceiptClient(t, filepath.Join(places.parent, "absent.sock"), places.root)
	again, err := fresh.Export(t.Context(), ask)
	if err != nil || !reflect.DeepEqual(again.Writer, exp.Writer) {
		t.Fatalf("the kept receipt's export = %+v, %v", again, err)
	}
	rec, err := fresh.Recover(t.Context(), cordon.RecoverRequest{RunID: "run-1", Export: ask})
	if err != nil || rec.Outcome != cordon.RecoveryExported || !reflect.DeepEqual(rec.Writer, exp.Writer) {
		t.Fatalf("the kept receipt's recovery = %+v, %v", rec, err)
	}
	changed := launch
	changed.AdmissionID = domain.Digest(contentaddr.Sum([]byte("another admission")))
	for name, writer := range map[string]*runnerio.ACPWriterLaunch{"a changed admission": &changed, "no writer": nil} {
		other := cordon.ExportRequest{RunID: "run-1", Writer: writer}
		if _, err := fresh.Export(t.Context(), other); !errors.Is(err, cordon.ErrExportUnauthenticated) {
			t.Errorf("%s: Export = %v, want ErrExportUnauthenticated", name, err)
		}
		if _, err := fresh.Recover(t.Context(), cordon.RecoverRequest{RunID: "run-1", Export: other}); !errors.Is(err, cordon.ErrExportUnauthenticated) {
			t.Errorf("%s: Recover = %v, want ErrExportUnauthenticated", name, err)
		}
		if err := fresh.AuthenticateReleasedExport(t.Context(), "run-1", res.Dir, writer); !errors.Is(err, cordon.ErrExportUnauthenticated) {
			t.Errorf("%s: AuthenticateReleasedExport = %v, want ErrExportUnauthenticated", name, err)
		}
	}
	if err := fresh.AuthenticateReleasedExport(t.Context(), "run-1", res.Dir, &launch); err != nil {
		t.Fatalf("the approved launch: %v", err)
	}
}

func TestAWritersRecoveryRefusesAnotherLaunchsResult(t *testing.T) {
	t.Parallel()
	launch := writerRequest("run-1").Launch
	other := launch
	other.Model = "gemini-4-pro"
	clean, failed := cordon.ACPWriterEnd(cordon.EndedByExited, 0), cordon.ACPWriterEnd(cordon.EndedByExited, 3)
	for name, tc := range map[string]struct {
		ended    *runnerio.ACPWriterEvidence
		exported *runnerio.ACPWriterEvidence
		exit     int
		want     error
	}{
		"a failed end":               {ended: writerEvidence(launch, failed), exit: 3},
		"a failed end, swapped":      {ended: writerEvidence(other, failed), exit: 3, want: runnerio.ErrACPWriterUnproven},
		"an export":                  {exported: writerEvidence(launch, clean)},
		"an export, swapped":         {exported: writerEvidence(other, clean), want: runnerio.ErrACPWriterUnproven},
		"an export with none":        {want: runnerio.ErrACPWriterUnproven},
		"an export with one outside": {ended: writerEvidence(launch, clean), exported: writerEvidence(launch, clean), want: ErrProtocol},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			reply := &replyBody{End: &endBody{
				Outcome: cordon.RecoveryFailed, EndedBy: cordon.EndedByExited, ExitCode: tc.exit, Writer: tc.ended,
			}}
			response := rawResponse{reply: reply}
			if tc.exit == 0 {
				reply.End.Outcome = cordon.RecoveryExported
				reply.Export = &exportReplyBody{BaseSHA: fixtureBaseSHA, Writer: tc.exported}
				exp := exportFixture(t, map[string]string{"README": "the change\n"})
				response.stream = func(w io.Writer) { _ = writeTree(w, exp.Dir) }
			}
			places := newReceiptPlaces(t)
			c := newReceiptClient(t, newRawLauncher(t, response).socket, places.root)
			res, err := c.Recover(t.Context(), cordon.RecoverRequest{
				RunID: "run-1", Export: cordon.ExportRequest{RunID: "run-1", Writer: &launch},
			})
			if !errors.Is(err, tc.want) {
				t.Fatalf("Recover = %+v, %v; want %v", res, err, tc.want)
			}
			if err == nil && (res.Writer == nil || res.Writer.Launch != launch) {
				t.Fatalf("Recover kept the result %+v", res.Writer)
			}
			if tc.want != nil {
				if _, err := os.Stat(filepath.Join(places.root, "run-1", "export")); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("a refused recovery left an export: %v", err)
				}
			}
		})
	}
}
