package signet_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/cordon"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec/fake"
	"github.com/freeside-ai/freeside/daemon/internal/exec/stage"
	"github.com/freeside-ai/freeside/daemon/internal/exportscan"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

type stubPrompts struct {
	prompt string
	found  bool
	err    error
}

func (s stubPrompts) InvocationPrompt(context.Context, domain.InvocationID) (string, bool, error) {
	return s.prompt, s.found, s.err
}

type countingPrompts struct {
	prompt string
	found  bool
	err    error
	mu     sync.Mutex
	calls  int
}

func (c *countingPrompts) InvocationPrompt(context.Context, domain.InvocationID) (string, bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls++
	return c.prompt, c.found, c.err
}

func (c *countingPrompts) callCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.calls
}

type stubLive struct {
	availability signet.InvocationTranscriptAvailability
	live         *signet.LiveTranscript
	err          error
	mu           sync.Mutex
	asks         []string
}

func (s *stubLive) LiveTranscript(_ context.Context, id domain.InvocationID, after int64) (
	signet.InvocationTranscriptAvailability, *signet.LiveTranscript, error,
) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.asks = append(s.asks, fmt.Sprintf("%s@%d", id, after))
	return s.availability, s.live, s.err
}

func (s *stubLive) asked() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.asks)
}

type transcriptFixture struct {
	corpusFixture
	blobs   *signet.BlobStore
	prompts *signet.InvocationPromptReader
	live    *signet.LiveTranscriptReader
	handler http.Handler
}

func newTranscriptFixture(t *testing.T) transcriptFixture {
	t.Helper()
	blobs, err := signet.NewBlobStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var reader signet.InvocationPromptReader
	var live signet.LiveTranscriptReader
	f := newCorpusFixture(t, signet.WithBlobStore(blobs),
		signet.WithInvocationPrompts(func() signet.InvocationPromptReader { return reader }),
		signet.WithLiveTranscripts(func() signet.LiveTranscriptReader { return live }))
	f.seedAuthIdentity(t)
	return transcriptFixture{
		corpusFixture: f, blobs: blobs, prompts: &reader, live: &live,
		handler: signet.NewHTTPHandler(f.service, testAuthorizer),
	}
}

func (f transcriptFixture) seedWriter(t *testing.T, runID domain.RunID, invocation domain.InvocationID, claims ...domain.AgentClaim) {
	t.Helper()
	f.seedStageWriter(t, runID, "implementation", invocation, claims...)
}

func (f transcriptFixture) seedStageWriter(
	t *testing.T, runID domain.RunID, stageName string, invocation domain.InvocationID, claims ...domain.AgentClaim,
) {
	t.Helper()
	attempt := corpusAttempt(runID, invocation)
	agentInvocation, err := domain.NewAgentInvocation(
		invocation, []domain.ArtifactID{domain.ArtifactID("spec-" + invocation)}, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	run := corpusRun(runID, attempt)
	run.Stages[0].Name = stageName
	f.mustWrite(t, func(tx *store.WriteTx) error {
		return tx.PutRun(context.Background(), run)
	})
	f.seedAdmission(t, runID, corpusStageID(runID), attempt.ID, invocation)
	f.mustWrite(t, func(tx *store.WriteTx) error {
		if err := tx.PutAgentInvocation(context.Background(), agentInvocation); err != nil {
			return err
		}
		if len(claims) == 0 {
			return nil
		}
		return tx.PutAgentClaims(context.Background(), invocation, claims)
	})
}

func (f transcriptFixture) storeBytes(t *testing.T, content []byte) domain.Digest {
	t.Helper()
	sum := sha256.Sum256(content)
	digest := domain.Digest("sha256:" + hex.EncodeToString(sum[:]))
	if _, err := f.blobs.Put(digest, bytes.NewReader(content)); err != nil {
		t.Fatal(err)
	}
	return digest
}

func (f transcriptFixture) get(t *testing.T, runID domain.RunID, invocation domain.InvocationID) (int, []byte) {
	t.Helper()
	return f.getQuery(t, runID, invocation, "")
}

func (f transcriptFixture) getQuery(t *testing.T, runID domain.RunID, invocation domain.InvocationID, query string) (int, []byte) {
	t.Helper()
	response := authenticatedRequest(t, f.handler, http.MethodGet,
		"/runs/"+string(runID)+"/invocations/"+string(invocation)+"/transcript"+query, nil)
	if response.Code == http.StatusOK && response.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", response.Header().Get("Cache-Control"))
	}
	return response.Code, response.Body.Bytes()
}

func (f transcriptFixture) mustGet(t *testing.T, runID domain.RunID, invocation domain.InvocationID) signet.InvocationTranscript {
	t.Helper()
	code, body := f.get(t, runID, invocation)
	if code != http.StatusOK {
		t.Fatalf("GET transcript %s = %d %s", invocation, code, body)
	}
	var out signet.InvocationTranscript
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func transcriptClaimFixture(
	invocation domain.InvocationID, artifact domain.ArtifactID, digest domain.Digest, mediaType domain.EvidenceMediaType,
) domain.AgentClaim {
	return domain.AgentClaim{
		Label: "agent-transcript", Artifact: artifact, Digest: digest,
		Provenance: domain.Provenance{
			ProducerClass: domain.ProducerAgent, ProducerInvocationID: invocation,
			HeadBinding: domain.HeadIndependent, SensitivityClass: domain.SensitivitySensitive,
		},
		Metadata: domain.EvidenceMetadata{
			MediaType: mediaType, SizeBytes: 12, CreatedAt: transcriptFixtureTime,
			Source: domain.EvidenceSourceClaim, Availability: domain.EvidenceAvailable,
		},
	}
}

var transcriptFixtureTime = time.Date(2026, 8, 12, 12, 0, 0, 0, time.UTC)

func TestInvocationTranscriptServesTheInvocationsClaim(t *testing.T) {
	t.Parallel()
	f := newTranscriptFixture(t)
	*f.prompts = stubPrompts{prompt: "Implement the approved work item.", found: true}

	succeeded := domain.InvocationID("writer-succeeded")
	digest := f.storeBytes(t, []byte(`{"type":"result"}`+"\n"))
	f.seedWriter(t, "run-transcript", succeeded,
		transcriptClaimFixture(succeeded, "agent-transcript-writer-succeeded", digest, domain.EvidenceMediaApplicationJSONL))
	got := f.mustGet(t, "run-transcript", succeeded)
	if got.RunID != "run-transcript" || got.InvocationID != succeeded ||
		got.Availability != signet.InvocationTranscriptAvailable || got.Transcript == nil ||
		got.Transcript.Digest != digest || got.Transcript.Metadata.Availability != domain.EvidenceAvailable ||
		got.Prompt == nil || *got.Prompt != "Implement the approved work item." {
		t.Fatalf("succeeded transcript = %#v", got)
	}

	failed := domain.InvocationID("writer-failed")
	failedDigest := f.storeBytes(t, []byte("the writer's stdout\n"))
	f.seedWriter(t, "run-transcript-failed", failed,
		transcriptClaimFixture(failed, "artifact-failed-transcript-writer-failed", failedDigest, domain.EvidenceMediaTextPlain))
	got = f.mustGet(t, "run-transcript-failed", failed)
	if got.Availability != signet.InvocationTranscriptAvailable || got.Transcript == nil ||
		got.Transcript.Artifact != "artifact-failed-transcript-writer-failed" {
		t.Fatalf("failed transcript = %#v", got)
	}
}

func TestInvocationTranscriptUnavailable(t *testing.T) {
	t.Parallel()
	f := newTranscriptFixture(t)

	f.seedWriter(t, "run-no-claim", "writer-no-claim")
	got := f.mustGet(t, "run-no-claim", "writer-no-claim")
	if got.Availability != signet.InvocationTranscriptUnavailable || got.Transcript != nil {
		t.Fatalf("no claim = %#v", got)
	}

	absent := domain.Digest("sha256:" + string(bytes.Repeat([]byte("c"), 64)))
	f.seedWriter(t, "run-bytes-gone", "writer-bytes-gone",
		transcriptClaimFixture("writer-bytes-gone", "agent-transcript-writer-bytes-gone", absent, domain.EvidenceMediaApplicationJSONL))
	got = f.mustGet(t, "run-bytes-gone", "writer-bytes-gone")
	if got.Availability != signet.InvocationTranscriptUnavailable || got.Transcript != nil {
		t.Fatalf("bytes gone = %#v", got)
	}
}

func TestInvocationTranscriptNotFound(t *testing.T) {
	t.Parallel()
	f := newTranscriptFixture(t)
	f.seedWriter(t, "run-mine", "writer-mine")
	f.seedWriter(t, "run-other", "writer-other")
	for _, tc := range []struct {
		name       string
		run        domain.RunID
		invocation domain.InvocationID
	}{
		{"unknown run", "run-missing", "writer-mine"},
		{"unknown invocation", "run-mine", "writer-missing"},
		{"another run's invocation", "run-mine", "writer-other"},
	} {
		if code, body := f.get(t, tc.run, tc.invocation); code != http.StatusNotFound {
			t.Errorf("%s = %d %s, want 404", tc.name, code, body)
		}
	}
}

func TestInvocationTranscriptRefusesADisagreeingClaimSet(t *testing.T) {
	t.Parallel()
	f := newTranscriptFixture(t)
	digest := f.storeBytes(t, []byte("stream\n"))
	f.seedWriter(t, "run-foreign-claim", "writer-foreign-claim",
		transcriptClaimFixture("writer-elsewhere", "agent-transcript-elsewhere", digest, domain.EvidenceMediaApplicationJSONL))
	twice := domain.InvocationID("writer-twice")
	f.seedWriter(t, "run-twice", twice,
		transcriptClaimFixture(twice, "agent-transcript-writer-twice", digest, domain.EvidenceMediaApplicationJSONL),
		transcriptClaimFixture(twice, "artifact-failed-transcript-writer-twice", digest, domain.EvidenceMediaTextPlain))
	for run, invocation := range map[domain.RunID]domain.InvocationID{
		"run-foreign-claim": "writer-foreign-claim", "run-twice": twice,
	} {
		code, body := f.get(t, run, invocation)
		if code != http.StatusInternalServerError || bytes.Contains(body, []byte(digest)) {
			t.Errorf("%s = %d %s, want 500 with no content", invocation, code, body)
		}
	}
}

func TestInvocationTranscriptPromptIsNullUnlessServed(t *testing.T) {
	t.Parallel()
	f := newTranscriptFixture(t)
	digest := f.storeBytes(t, []byte("stream\n"))
	f.seedWriter(t, "run-prompt", "writer-prompt",
		transcriptClaimFixture("writer-prompt", "agent-transcript-writer-prompt", digest, domain.EvidenceMediaApplicationJSONL))
	for _, tc := range []struct {
		name   string
		reader signet.InvocationPromptReader
	}{
		{"no reader", nil},
		{"not found", stubPrompts{}},
		{"refused", stubPrompts{err: errors.New("intent prompt disagrees with admitted inputs")}},
	} {
		*f.prompts = tc.reader
		got := f.mustGet(t, "run-prompt", "writer-prompt")
		if got.Prompt != nil || got.Availability != signet.InvocationTranscriptAvailable {
			t.Errorf("%s = %#v, want a null prompt beside the transcript", tc.name, got)
		}
	}

	f.seedWriter(t, "run-prompt-live", "writer-prompt-live")
	*f.live = &stubLive{
		availability: signet.InvocationTranscriptLive,
		live:         &signet.LiveTranscript{Start: 8, End: 24},
	}
	reader := &countingPrompts{prompt: "Implement the approved work item.", found: true}
	*f.prompts = reader
	wantCalls := 0
	for _, tc := range []struct {
		query      string
		wantPrompt bool
	}{
		{"", true},
		{"?after=8", true},
		{"?omit_prompt=false", true},
		{"?omit_prompt=true", false},
		{"?after=8&omit_prompt=true", false},
	} {
		code, body := f.getQuery(t, "run-prompt-live", "writer-prompt-live", tc.query)
		if code != http.StatusOK {
			t.Fatalf("%s = %d %s", tc.query, code, body)
		}
		var got signet.InvocationTranscript
		if err := json.Unmarshal(body, &got); err != nil {
			t.Fatal(err)
		}
		if tc.wantPrompt {
			wantCalls++
			if got.Prompt == nil || *got.Prompt != reader.prompt {
				t.Errorf("%s prompt = %v, want %q", tc.query, got.Prompt, reader.prompt)
			}
		} else if got.Prompt != nil || !bytes.Contains(body, []byte(`"prompt":null`)) {
			t.Errorf("%s = %s, want \"prompt\":null", tc.query, body)
		}
		if gotCalls := reader.callCount(); gotCalls != wantCalls {
			t.Errorf("%s reader calls = %d, want %d", tc.query, gotCalls, wantCalls)
		}
	}
}

func TestInvocationTranscriptServesARunningWriter(t *testing.T) {
	t.Parallel()
	for _, stage := range []string{"implementation", "specification"} {
		t.Run(stage, func(t *testing.T) {
			t.Parallel()
			f := newTranscriptFixture(t)
			runID, invocation := domain.RunID("run-"+stage), domain.InvocationID(stage+"-live")
			f.seedStageWriter(t, runID, stage, invocation)
			live := &stubLive{
				availability: signet.InvocationTranscriptLive,
				live: &signet.LiveTranscript{
					Start: 8, End: 24, Records: []byte(`{"type":"user"}` + "\n"), OmittedBefore: true, UnreadableRecords: 2,
				},
			}
			*f.live = live
			code, body := f.getQuery(t, runID, invocation, "?after=8")
			if code != http.StatusOK {
				t.Fatalf("GET = %d %s", code, body)
			}
			var got signet.InvocationTranscript
			if err := json.Unmarshal(body, &got); err != nil {
				t.Fatal(err)
			}
			if got.Availability != signet.InvocationTranscriptLive || got.Transcript != nil || got.Live == nil ||
				string(got.Live.Records) != `{"type":"user"}`+"\n" || got.Live.Start != 8 || got.Live.End != 24 ||
				!got.Live.OmittedBefore || got.Live.UnreadableRecords != 2 {
				t.Fatalf("live answer = %s", body)
			}
			if asks := live.asked(); !slices.Equal(asks, []string{string(invocation) + "@8"}) {
				t.Fatalf("reader asked %q", asks)
			}

			*f.live = &stubLive{availability: signet.InvocationTranscriptLive, live: &signet.LiveTranscript{}}
			if _, body := f.get(t, runID, invocation); !bytes.Contains(body, []byte(`"records":""`)) {
				t.Errorf("empty live answer = %s", body)
			}

			*f.live = &stubLive{availability: signet.InvocationTranscriptWithheld}
			got = f.mustGet(t, runID, invocation)
			if got.Availability != signet.InvocationTranscriptWithheld || got.Live != nil || got.Transcript != nil {
				t.Fatalf("withheld answer = %#v", got)
			}

			*f.live = &stubLive{availability: signet.InvocationTranscriptUnavailable}
			if got := f.mustGet(t, runID, invocation); got.Availability != signet.InvocationTranscriptUnavailable || got.Live != nil {
				t.Fatalf("no handoff running = %#v", got)
			}

			kept := &stubLive{availability: signet.InvocationTranscriptLive, live: &signet.LiveTranscript{Records: []byte("leak\n")}}
			*f.live = kept
			digest := f.storeBytes(t, []byte("stream\n"))
			ended := domain.InvocationID(stage + "-ended")
			f.seedStageWriter(t, domain.RunID("run-ended-"+stage), stage, ended,
				transcriptClaimFixture(ended, domain.ArtifactID("agent-transcript-"+ended), digest, domain.EvidenceMediaApplicationJSONL))
			if got := f.mustGet(t, domain.RunID("run-ended-"+stage), ended); got.Availability != signet.InvocationTranscriptAvailable ||
				got.Live != nil || got.Transcript == nil {
				t.Fatalf("ended writer = %#v", got)
			}
			if asks := kept.asked(); len(asks) != 0 {
				t.Errorf("live reader asked %q once a transcript was kept", asks)
			}
		})
	}
}

func TestInvocationTranscriptReadsOnlyARunningWriterOrThisRunsReviewerLive(t *testing.T) {
	t.Parallel()
	reviews := newTranscriptFixture(t)
	live := &stubLive{availability: signet.InvocationTranscriptLive, live: &signet.LiveTranscript{Records: []byte("review\n")}}
	*reviews.live = live

	reviews.seedReview(t, "run-review", "run-review", "review-mine")
	if got := reviews.mustGet(t, "run-review", "review-mine"); got.Availability != signet.InvocationTranscriptLive ||
		got.Live == nil || string(got.Live.Records) != "review\n" || got.Transcript != nil {
		t.Fatalf("this run's reviewer = %#v", got)
	}
	reviews.seedReview(t, "run-review-other", "run-review", "review-other")
	if code, body := reviews.get(t, "run-review-other", "review-other"); code != http.StatusNotFound {
		t.Errorf("reviewer read through another run = %d %s, want 404", code, body)
	}
	if asks := live.asked(); !slices.Equal(asks, []string{"review-mine@0"}) {
		t.Fatalf("reader asked %q, want only this run's reviewer", asks)
	}

	f := newTranscriptFixture(t)
	never := &stubLive{availability: signet.InvocationTranscriptLive, live: &signet.LiveTranscript{Records: []byte("leak\n")}}
	*f.live = never
	digest := f.storeBytes(t, []byte("stream\n"))
	f.seedWriter(t, "run-ended", "writer-ended",
		transcriptClaimFixture("writer-ended", "agent-transcript-writer-ended", digest, domain.EvidenceMediaApplicationJSONL))
	if got := f.mustGet(t, "run-ended", "writer-ended"); got.Availability != signet.InvocationTranscriptAvailable || got.Live != nil {
		t.Fatalf("ended writer = %#v", got)
	}
	absent := domain.Digest("sha256:" + string(bytes.Repeat([]byte("d"), 64)))
	f.seedWriter(t, "run-gone", "writer-gone",
		transcriptClaimFixture("writer-gone", "agent-transcript-writer-gone", absent, domain.EvidenceMediaApplicationJSONL))
	if got := f.mustGet(t, "run-gone", "writer-gone"); got.Availability != signet.InvocationTranscriptUnavailable || got.Live != nil {
		t.Fatalf("ended writer whose bytes are gone = %#v", got)
	}

	for _, name := range []string{"review", "verification"} {
		runID := domain.RunID("run-" + name)
		invocation := domain.InvocationID(name + "-invocation")
		f.seedStageInvocation(t, runID, name, invocation)
		if got := f.mustGet(t, runID, invocation); got.Availability != signet.InvocationTranscriptUnavailable || got.Live != nil {
			t.Errorf("%s stage invocation without a review admission = %#v, want unavailable", name, got)
		}
	}

	reply := corpusAttempt("run-reply", "reply-invocation")
	reply.Purpose = new(domain.AttemptPurposeDiscussionReply)
	replyRun := corpusRun("run-reply", reply)
	replyRun.Stages[0].Name = "specification"
	f.mustWrite(t, func(tx *store.WriteTx) error { return tx.PutRun(context.Background(), replyRun) })
	f.seedAdmission(t, "run-reply", corpusStageID("run-reply"), reply.ID, "reply-invocation")
	if got := f.mustGet(t, "run-reply", "reply-invocation"); got.Availability != signet.InvocationTranscriptUnavailable || got.Live != nil {
		t.Errorf("specification discussion reply = %#v, want unavailable", got)
	}

	f.seedWriter(t, "run-mine", "writer-mine")
	f.seedWriter(t, "run-other", "writer-other")
	if code, body := f.get(t, "run-mine", "writer-other"); code != http.StatusNotFound {
		t.Errorf("another run's invocation = %d %s, want 404", code, body)
	}
	if asks := never.asked(); len(asks) != 0 {
		t.Errorf("live reader asked %q, want never", asks)
	}
}

func (f transcriptFixture) seedReview(t *testing.T, runID, admittedRun domain.RunID, invocation domain.InvocationID) {
	t.Helper()
	f.mustWrite(t, func(tx *store.WriteTx) error {
		for _, id := range []domain.RunID{runID, admittedRun} {
			if _, err := tx.GetRun(context.Background(), id); errors.Is(err, store.ErrNotFound) {
				if err := tx.PutRun(context.Background(), corpusRun(id)); err != nil {
					return err
				}
			} else if err != nil {
				return err
			}
		}
		return tx.PutReviewAdmission(context.Background(), *fake.SeededReviewAdmission(admittedRun, invocation))
	})
}

func TestInvocationTranscriptRefusesABadOffset(t *testing.T) {
	t.Parallel()
	f := newTranscriptFixture(t)
	f.seedWriter(t, "run-offset", "writer-offset")
	live := &stubLive{availability: signet.InvocationTranscriptLive, live: &signet.LiveTranscript{}}
	*f.live = live
	prompts := &countingPrompts{prompt: "Implement the approved work item.", found: true}
	*f.prompts = prompts
	for _, query := range []string{
		"?after=", "?after=x", "?after=-1", "?after=1.5", "?after=1&after=2",
		"?omit_prompt=", "?omit_prompt=1", "?omit_prompt=yes", "?omit_prompt=true&omit_prompt=true",
	} {
		if code, body := f.getQuery(t, "run-offset", "writer-offset", query); code != http.StatusBadRequest {
			t.Errorf("%s = %d %s, want 400", query, code, body)
		}
	}
	if asks := live.asked(); len(asks) != 0 {
		t.Errorf("reader asked %q for a malformed query", asks)
	}
	if calls := prompts.callCount(); calls != 0 {
		t.Errorf("prompt reader called %d times for a malformed query", calls)
	}
	*f.live = &stubLive{err: fmt.Errorf("wrapped: %w", signet.ErrLiveTranscriptOffset)}
	if code, body := f.getQuery(t, "run-offset", "writer-offset", "?after=3"); code != http.StatusBadRequest {
		t.Errorf("offset off the records = %d %s, want 400", code, body)
	}
	*f.live = &stubLive{err: errors.New("reader failed")}
	if code, body := f.get(t, "run-offset", "writer-offset"); code != http.StatusInternalServerError {
		t.Errorf("reader failure = %d %s, want 500", code, body)
	}
}

func (f transcriptFixture) seedStageInvocation(t *testing.T, runID domain.RunID, stageName string, invocation domain.InvocationID) {
	t.Helper()
	run := corpusRun(runID, corpusAttempt(runID, invocation))
	run.Stages[0].Name = stageName
	f.mustWrite(t, func(tx *store.WriteTx) error { return tx.PutRun(context.Background(), run) })
	f.seedAdmission(t, runID, corpusStageID(runID), corpusAttempt(runID, invocation).ID, invocation)
}

func TestInvocationTranscriptRefusesAClaimNotSensitiveHeadIndependentAndTextless(t *testing.T) {
	t.Parallel()
	f := newTranscriptFixture(t)
	text := domain.ClaimText{MediaType: domain.MediaTypeTextPlain, Content: "stream\n"}
	digest := f.storeBytes(t, []byte(text.Content))
	for _, tc := range []struct {
		name   string
		mutate func(*domain.AgentClaim)
	}{
		{"normal", func(c *domain.AgentClaim) { c.Provenance.SensitivityClass = domain.SensitivityNormal }},
		{"high", func(c *domain.AgentClaim) { c.Provenance.SensitivityClass = domain.SensitivityHigh }},
		{"head-bound", func(c *domain.AgentClaim) {
			c.Provenance.HeadBinding = domain.HeadBound
			c.Provenance.SourceHeadSHA = strings.Repeat("a", 40)
		}},
		{"inline", func(c *domain.AgentClaim) {
			c.Text = &text
			c.Metadata.MediaType = domain.EvidenceMediaTextPlain
			c.Metadata.SizeBytes = int64(len(text.Content))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			runID := domain.RunID("run-claim-" + tc.name)
			invocation := domain.InvocationID("writer-claim-" + tc.name)
			claim := transcriptClaimFixture(invocation, domain.ArtifactID("agent-transcript-"+tc.name), digest, domain.EvidenceMediaApplicationJSONL)
			tc.mutate(&claim)
			f.seedWriter(t, runID, invocation, claim)
			if code, body := f.get(t, runID, invocation); code != http.StatusInternalServerError || bytes.Contains(body, []byte(digest)) {
				t.Errorf("%s claim = %d %s, want 500 with no content", tc.name, code, body)
			}
		})
	}
}

func (f transcriptFixture) seedHarnessReview(
	t *testing.T, runID domain.RunID, invocation domain.InvocationID, harness domain.HarnessClientKind,
) {
	t.Helper()
	admission := fake.SeededReviewAdmission(runID, invocation)
	admission.AgentBinding.HarnessClient = harness
	f.mustWrite(t, func(tx *store.WriteTx) error {
		if err := tx.PutRun(context.Background(), corpusRun(runID)); err != nil {
			return err
		}
		return tx.PutReviewAdmission(context.Background(), *admission)
	})
}

func TestInvocationTranscriptFormatFollowsTheAdmission(t *testing.T) {
	t.Parallel()
	f := newTranscriptFixture(t)
	*f.prompts = stubPrompts{prompt: "Implement the approved work item.", found: true}
	same := &stubLive{
		availability: signet.InvocationTranscriptLive,
		live:         &signet.LiveTranscript{End: 18, Records: []byte(`{"type":"result"}` + "\n")},
	}
	*f.live = same

	f.seedWriter(t, "run-writer", "writer-legacy")
	digest := f.storeBytes(t, []byte("stream\n"))
	f.seedWriter(t, "run-kept", "writer-kept",
		transcriptClaimFixture("writer-kept", "agent-transcript-writer-kept", digest, domain.EvidenceMediaApplicationJSONL))
	gone := domain.Digest("sha256:" + strings.Repeat("e", 64))
	f.seedWriter(t, "run-gone", "writer-gone",
		transcriptClaimFixture("writer-gone", "agent-transcript-writer-gone", gone, domain.EvidenceMediaApplicationJSONL))
	writer := f.mustGet(t, "run-writer", "writer-legacy")
	for _, tc := range []struct {
		harness domain.HarnessClientKind
		want    signet.InvocationTranscriptFormat
	}{
		{"", signet.InvocationTranscriptClaudeStreamJSON},
		{domain.HarnessClientClaudeCode, signet.InvocationTranscriptClaudeStreamJSON},
		{domain.HarnessClientCodexCLI, signet.InvocationTranscriptCodexJSONL},
		{domain.HarnessClientAntigravityCLI, signet.InvocationTranscriptAntigravityStreamJSON},
	} {
		runID := domain.RunID("run-review-" + string(tc.harness))
		invocation := domain.InvocationID("review-" + string(tc.harness))
		f.seedHarnessReview(t, runID, invocation, tc.harness)
		review := f.mustGet(t, runID, invocation)
		if review.Format != tc.want || !bytes.Equal(review.Live.Records, writer.Live.Records) {
			t.Errorf("review with harness %q = %q, want %q", tc.harness, review.Format, tc.want)
		}
	}
	if writer.Format != signet.InvocationTranscriptClaudeStreamJSON {
		t.Errorf("writer without a binding over the same bytes = %q, want claude_stream_json", writer.Format)
	}

	withheld := &stubLive{availability: signet.InvocationTranscriptWithheld}
	for _, tc := range []struct {
		runID        domain.RunID
		invocation   domain.InvocationID
		query        string
		live         signet.LiveTranscriptReader
		availability signet.InvocationTranscriptAvailability
	}{
		{"run-kept", "writer-kept", "", same, signet.InvocationTranscriptAvailable},
		{"run-gone", "writer-gone", "", same, signet.InvocationTranscriptUnavailable},
		{"run-writer", "writer-legacy", "?omit_prompt=true", same, signet.InvocationTranscriptLive},
		{"run-writer", "writer-legacy", "", withheld, signet.InvocationTranscriptWithheld},
		{"run-writer", "writer-legacy", "", nil, signet.InvocationTranscriptUnavailable},
	} {
		*f.live = tc.live
		code, body := f.getQuery(t, tc.runID, tc.invocation, tc.query)
		var got signet.InvocationTranscript
		if err := json.Unmarshal(body, &got); code != http.StatusOK || err != nil {
			t.Fatalf("%s%s = %d %s", tc.invocation, tc.query, code, body)
		}
		if got.Availability != tc.availability ||
			!bytes.Contains(body, []byte(`"format":"claude_stream_json"`)) {
			t.Errorf("%s%s = %s, want %s and claude_stream_json", tc.invocation, tc.query, body, tc.availability)
		}
	}
}

type boundWriter struct {
	auth     domain.AuthIdentityID
	vendor   domain.AgentVendor
	delivery domain.VendorInstructionDelivery
	binding  domain.AdmissionAgentBinding
}

func (f transcriptFixture) seedBoundWriter(
	t *testing.T, writer boundWriter, r domain.RunID, inv domain.InvocationID, claims ...domain.AgentClaim,
) {
	t.Helper()
	attempt := corpusAttempt(r, inv)
	agentInvocation, err := domain.NewAgentInvocation(
		inv, []domain.ArtifactID{domain.ArtifactID("spec-" + inv)}, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	run := corpusRun(r, attempt)
	run.Stages[0].Name = "implementation"
	d1 := domain.Digest("sha256:" + strings.Repeat("1", 64))
	d2 := domain.Digest("sha256:" + strings.Repeat("2", 64))
	d3 := domain.Digest("sha256:" + strings.Repeat("3", 64))
	run.SpecDigest = d1
	run.PolicyDigest = d3
	snap, err := domain.NewStageInputSnapshot(domain.StageInputSnapshotInput{
		InputDigest:         d1,
		SpecificationDigest: d1,
		PromptPackageDigest: d2,
		PolicyDigest:        d3,
		VendorInstructions: &domain.VendorInstructionSnapshot{
			Vendor:   writer.vendor,
			Delivery: writer.delivery,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	adm, err := domain.NewExecutionAdmission(domain.ExecutionAdmissionInput{
		InvocationID:   inv,
		RunID:          r,
		StageID:        corpusStageID(r),
		AttemptID:      attempt.ID,
		Backend:        string(domain.BackendCordonedHostProcess),
		Capabilities:   domain.CapabilitySnapshot{domain.CapDetachableWorkspace, domain.CapPostExitExport, domain.CapReadOnlyRemount},
		OperatingMode:  domain.ModeAttendedDev,
		CredentialMode: domain.CredentialSubscriptionContained,
		EgressProfile:  domain.EgressHostOpen,
		ImageRef:       new(domain.ImageRef("ghcr.io/owner/repo@sha256:" + strings.Repeat("5", 64))),
		SpecDigest:     d1,
		PolicyDigest:   d3,
		InputDigest:    d1,
		StageInputs:    &snap,
		Base: domain.BaseRevision{
			Repo: "owner/repo", RepositoryID: 1, BaseRef: "main",
			BaseSHA: strings.Repeat("a", 40),
		},
		Workspace:       "ws-" + string(inv),
		AuthIdentityID:  &writer.auth,
		ExecutionHostID: domain.DaemonHostID,
		AdmittedAt:      transcriptFixtureTime,
		AgentBinding:    &writer.binding,
	})
	if err != nil {
		t.Fatal(err)
	}
	f.mustWrite(t, func(tx *store.WriteTx) error {
		if err := tx.PutRun(t.Context(), run); err != nil {
			return err
		}
		if err := tx.RecordExecutionAdmission(t.Context(), adm); err != nil {
			return err
		}
		if err := tx.PutAgentInvocation(t.Context(), agentInvocation); err != nil {
			return err
		}
		if len(claims) == 0 {
			return nil
		}
		return tx.PutAgentClaims(t.Context(), inv, claims)
	})
}

func TestCodexWriterTranscriptUsesCodexJSONLForLiveAndFinalRecords(t *testing.T) {
	t.Parallel()
	f := newTranscriptFixture(t)
	runID := domain.RunID("run-codex-writer-transcript")
	liveInv := domain.InvocationID("inv-codex-writer-live")
	finalInv := domain.InvocationID("inv-codex-writer-final")

	codexAuthID := domain.AuthIdentityID("codex-main")
	codexManifest := domain.Digest("sha256:" + strings.Repeat("9", 64))
	f.mustWrite(t, func(tx *store.WriteTx) error {
		if err := tx.RecordAuthIdentity(t.Context(), domain.AuthIdentity{
			ID: codexAuthID, Provider: domain.AuthProviderOpenAI, AccountBinding: "acct-codex-1",
			AuthStoreMutationLease: true, Enabled: true, CostOwner: "operator",
			Interim: domain.InterimClientFacts{AuthStoreVolume: "/var/codex/auth.json", RefreshStrategy: domain.RefreshOnDemand},
		}, transcriptFixtureTime.Add(-2*time.Minute)); err != nil {
			return err
		}
		if err := tx.RecordClientEnrollment(t.Context(), domain.ClientEnrollment{
			ID: "codex-main/codex_cli", AuthIdentityID: codexAuthID,
			HarnessClient: domain.HarnessClientCodexCLI, Route: "openai_chatgpt_codex",
			AuthMethod: domain.AuthMethodOAuth, CredentialMode: domain.CredentialSubscriptionContained,
			RefreshStrategy: domain.RefreshOnDemand, SupportsReadOnlyAuthSnapshot: true,
			AccountBinding: "acct-codex-1",
		}, transcriptFixtureTime.Add(-time.Minute)); err != nil {
			return err
		}
		lease, err := tx.AcquireAuthStoreMutationLeaseBound(t.Context(), codexAuthID, "inv-adopt-codex",
			&domain.LeaseGenerationBinding{
				EnrollmentID: "codex-main/codex_cli", Generation: 0,
				AuthStoreVolume: "/var/codex/auth.json", StoreManifestDigest: &codexManifest,
			}, transcriptFixtureTime.Add(-50*time.Second), transcriptFixtureTime.Add(10*time.Minute))
		if err != nil {
			return err
		}
		_, err = tx.AppendEnrollmentGeneration(t.Context(), domain.EnrollmentGeneration{
			EnrollmentID: "codex-main/codex_cli", AuthStoreVolume: "/var/codex/auth.json",
			StoreManifestDigest: &codexManifest, LeaseFence: lease.Fence,
			TokenExpiry:    new(transcriptFixtureTime.Add(48 * time.Hour)),
			AccountBinding: "acct-codex-1", RecordedAt: transcriptFixtureTime.Add(-40 * time.Second),
		}, transcriptFixtureTime.Add(-40*time.Second))
		return err
	})
	codex := boundWriter{
		auth: codexAuthID, vendor: domain.AgentVendorCodex, delivery: domain.VendorInstructionDeliveryAppendFile,
		binding: domain.AdmissionAgentBinding{
			AgentDigest:          domain.Digest("sha256:" + strings.Repeat("1", 64)),
			LaunchDigest:         domain.Digest("sha256:" + strings.Repeat("2", 64)),
			TreatmentDigest:      domain.Digest("sha256:" + strings.Repeat("3", 64)),
			LineupRevision:       domain.Digest("sha256:" + strings.Repeat("4", 64)),
			EnrollmentID:         "codex-main/codex_cli",
			EnrollmentGeneration: 1,
			StoreManifestDigest:  &codexManifest,
			EffectiveEgress:      []string{"chatgpt.com:443"},
			RouteModelID:         "gpt-6.1-terra",
			NativeEffort:         "high",
			SelectionSource:      domain.AgentSelectionSourceLineup,
			SelectionDigest:      domain.Digest("sha256:" + strings.Repeat("1", 64)),
			SelectionModelID:     "gpt-6.1-terra",
			SelectionEffort:      string(domain.EffortHigh),
			HarnessClient:        domain.HarnessClientCodexCLI,
			LineageGroup:         domain.LineageGroupOf(domain.HarnessClientCodexCLI, "gpt-6.1-terra"),
			CostOwner:            "operator",
		},
	}

	line := []byte("{\"type\":\"turn.completed\"}\n")
	*f.live = &stubLive{
		availability: signet.InvocationTranscriptLive,
		live:         &signet.LiveTranscript{Start: 0, End: int64(len(line)), Records: line},
	}
	f.seedBoundWriter(t, codex, runID, liveInv)
	liveGot := f.mustGet(t, runID, liveInv)
	if liveGot.Format != signet.InvocationTranscriptCodexJSONL || liveGot.Availability != signet.InvocationTranscriptLive {
		t.Fatalf("live Codex writer transcript = (%q, %q), want (codex_jsonl, live)", liveGot.Format, liveGot.Availability)
	}

	finalDigest := f.storeBytes(t, line)
	f.seedBoundWriter(t, codex, "run-codex-writer-final", finalInv,
		transcriptClaimFixture(finalInv, "agent-transcript-codex-final", finalDigest, domain.EvidenceMediaApplicationJSONL))
	finalGot := f.mustGet(t, "run-codex-writer-final", finalInv)
	if finalGot.Format != signet.InvocationTranscriptCodexJSONL || finalGot.Availability != signet.InvocationTranscriptAvailable {
		t.Fatalf("final Codex writer transcript = (%q, %q), want (codex_jsonl, available)", finalGot.Format, finalGot.Availability)
	}
}

type driverTranscripts struct{ tails *stage.LiveTranscripts }

func (d driverTranscripts) LiveTranscript(ctx context.Context, id domain.InvocationID, after int64) (
	signet.InvocationTranscriptAvailability, *signet.LiveTranscript, error,
) {
	out, found, err := d.tails.Read(ctx, id, after)
	if err != nil || !found {
		return signet.InvocationTranscriptUnavailable, nil, err
	}
	if out.State != stage.LiveTranscriptLive {
		return signet.InvocationTranscriptWithheld, nil, nil
	}
	return signet.InvocationTranscriptLive, &signet.LiveTranscript{Start: out.Start, End: out.End, Records: out.Records}, nil
}

func TestAntigravityWriterTranscriptIsACPAndASplitCredentialIsScreened(t *testing.T) {
	t.Parallel()
	f := newTranscriptFixture(t)
	const identity, enrollment = "google-main", "google-main/antigravity_cli"
	f.mustWrite(t, func(tx *store.WriteTx) error {
		if err := tx.RecordAuthIdentity(t.Context(), domain.AuthIdentity{
			ID: identity, Provider: domain.AuthProviderGoogle, AccountBinding: "acct-google-1",
			AuthStoreMutationLease: true, Enabled: true, CostOwner: "operator",
		}, transcriptFixtureTime.Add(-2*time.Minute)); err != nil {
			return err
		}
		return tx.RecordClientEnrollment(t.Context(), domain.ClientEnrollment{
			ID: enrollment, AuthIdentityID: identity, HarnessClient: domain.HarnessClientAntigravityCLI,
			Route: "google_antigravity", AuthMethod: domain.AuthMethodCLIHeld,
			CredentialMode:  domain.CredentialSubscriptionContained,
			RefreshStrategy: domain.RefreshExternal, SupportsReadOnlyAuthSnapshot: true, AccountBinding: "acct-google-1",
		}, transcriptFixtureTime.Add(-time.Minute))
	})
	home := cordon.NewAntigravityHome().Locator()
	storetest.SignInAntigravity(t, f.store, enrollment, domain.DaemonHostID, home,
		transcriptFixtureTime.Add(-50*time.Second), domain.AntigravityCallWriter)
	writer := boundWriter{
		auth: identity, vendor: domain.AgentVendorAntigravity, delivery: domain.VendorInstructionDeliveryACPPrompt,
		binding: domain.AdmissionAgentBinding{
			AgentDigest:          domain.Digest("sha256:" + strings.Repeat("1", 64)),
			LaunchDigest:         domain.Digest("sha256:" + strings.Repeat("2", 64)),
			TreatmentDigest:      domain.Digest("sha256:" + strings.Repeat("3", 64)),
			LineupRevision:       domain.Digest("sha256:" + strings.Repeat("4", 64)),
			EnrollmentID:         enrollment,
			EnrollmentGeneration: 1,
			AuthStoreVolume:      home,
			EffectiveEgress:      []string{"cloudcode-pa.googleapis.com:443"},
			RouteModelID:         "gemini-4-neon-high",
			NativeEffort:         "high",
			SelectionSource:      domain.AgentSelectionSourceLineup,
			SelectionDigest:      domain.Digest("sha256:" + strings.Repeat("1", 64)),
			SelectionModelID:     "gemini-4-neon-high",
			SelectionEffort:      string(domain.EffortHigh),
			HarnessClient:        domain.HarnessClientAntigravityCLI,
			LineageGroup:         domain.LineageGroupOf(domain.HarnessClientAntigravityCLI, "gemini-4-neon-high"),
			CostOwner:            "operator",
		},
	}
	record := func(text string) string {
		return `{"dir":"in","msg":{"jsonrpc":"2.0","method":"session/update","params":{"update":{"text":"` + text + `"}}}}` + "\n"
	}
	clean := record("reading the specification")
	leak := record("ya29." + strings.Repeat("R", 40))
	half := strings.Index(leak, "ya29.") + 10

	var mu sync.Mutex
	written, now := clean+leak[:half], transcriptFixtureTime
	tails := stage.NewLiveTranscripts(func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		now = now.Add(time.Minute)
		return now
	}, slog.New(slog.DiscardHandler))
	defer tails.Open("inv-agy-live", func(_ context.Context, offset int64, maxBytes int) ([]byte, error) {
		mu.Lock()
		defer mu.Unlock()
		rest := []byte(written)[offset:]
		return rest[:min(len(rest), maxBytes)], nil
	})()
	*f.live = driverTranscripts{tails}
	f.seedBoundWriter(t, writer, "run-agy-live", "inv-agy-live")
	before := f.mustGet(t, "run-agy-live", "inv-agy-live")
	if before.Format != signet.InvocationTranscriptACP || before.Live == nil || string(before.Live.Records) != clean {
		t.Fatalf("before the token's second half = %+v, want the clean ACP record alone", before)
	}
	mu.Lock()
	written = clean + leak
	mu.Unlock()
	after := f.mustGet(t, "run-agy-live", "inv-agy-live")
	if after.Format != signet.InvocationTranscriptACP ||
		after.Availability != signet.InvocationTranscriptWithheld || after.Live != nil {
		t.Fatalf("after the token's second half = %+v, want an ACP transcript withheld", after)
	}

	const scanChunk = 1 << 20
	for _, tc := range []struct {
		name, tail string
		refused    bool
	}{{"clean", clean, false}, {"split", leak, true}} {
		padding := record(strings.Repeat("x", scanChunk-half-len(record(""))))
		transcript := []byte(padding + tc.tail)
		if tc.refused && !bytes.HasSuffix(transcript[:scanChunk], []byte("ya29.RRRRR")) {
			t.Fatal("the token doesn't span the scanner's chunks")
		}
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "transcript.jsonl"), transcript, 0o600); err != nil {
			t.Fatal(err)
		}
		var refusal *runnerio.OutputScanRefusal
		if err := (exportscan.Scanner{}).Scan(t.Context(), dir); errors.As(err, &refusal) != tc.refused || (err != nil) != tc.refused {
			t.Fatalf("%s: retained scan = %v, want refused %t", tc.name, err, tc.refused)
		}
		run, inv, want := domain.RunID("run-agy-"+tc.name), domain.InvocationID("inv-agy-"+tc.name), signet.InvocationTranscriptUnavailable
		var claims []domain.AgentClaim
		if !tc.refused {
			want = signet.InvocationTranscriptAvailable
			claims = append(claims, transcriptClaimFixture(inv, "agent-transcript-agy", f.storeBytes(t, transcript), domain.EvidenceMediaApplicationJSONL))
		}
		f.seedBoundWriter(t, writer, run, inv, claims...)
		if got := f.mustGet(t, run, inv); got.Format != signet.InvocationTranscriptACP || got.Availability != want {
			t.Errorf("%s: retained = (%q, %q), want (acp, %s)", tc.name, got.Format, got.Availability, want)
		}
	}
}
