package publish_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/golden"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
)

type memoryLedger struct {
	rows  map[string][]byte
	kinds map[string]string
	keys  []string
	err   error
}

func newMemoryLedger() *memoryLedger {
	return &memoryLedger{rows: map[string][]byte{}, kinds: map[string]string{}}
}

func (l *memoryLedger) Record(_ context.Context, key, kind string, payload []byte, claim *publish.Reservation) ([]byte, bool, error) {
	if claim != nil {
		return nil, false, errors.New("memory ledger cannot honour an invocation reservation")
	}
	if l.err != nil {
		return nil, false, l.err
	}
	if prior, ok := l.rows[key]; ok {
		return prior, false, nil
	}
	stored := append([]byte(nil), payload...)
	l.rows[key] = stored
	l.kinds[key] = kind
	l.keys = append(l.keys, key)
	return stored, true, nil
}

func fixtureIntent() publish.Intent {
	return publish.Intent{
		FormatVersion:   publish.IntentFormatCurrent,
		Identity:        "sha256:01c663f9a986e10d214b2c31c75fa5088e2995674a8e8f2ba959111e06a23fb8",
		Branch:          "freeside/publish/01c663f9a986e10d",
		InvocationID:    "inv-0001",
		Repo:            "freeside-ai/evidence-repo",
		BaseRef:         "main",
		SourceHeadSHA:   "6dcb09b5b57875f334f61aebed695e2e4193db5e",
		AuthorizationID: "sha256:02c663f9a986e10d214b2c31c75fa5088e2995674a8e8f2ba959111e06a23fb8",
	}
}

func TestIntentGolden(t *testing.T) {
	t.Parallel()
	payload, err := fixtureIntent().Encode()
	if err != nil {
		t.Fatal(err)
	}
	golden.Assert(t, "publication-intent", append(payload, '\n'))
}

func TestIntentRoundTrip(t *testing.T) {
	t.Parallel()
	payload, err := fixtureIntent().Encode()
	if err != nil {
		t.Fatal(err)
	}
	got, err := publish.DecodeIntent(payload)
	if err != nil {
		t.Fatal(err)
	}
	if got != fixtureIntent() {
		t.Errorf("round trip = %+v, want %+v", got, fixtureIntent())
	}
}

func TestIntentValidation(t *testing.T) {
	t.Parallel()
	cases := map[string]func(*publish.Intent){
		"empty identity":      func(i *publish.Intent) { i.Identity = "" },
		"non-digest identity": func(i *publish.Intent) { i.Identity = "freeside/publish/abcd" },
		"truncated identity":  func(i *publish.Intent) { i.Identity = "sha256:abcd" },
		"empty invocation":    func(i *publish.Intent) { i.InvocationID = "" },
		"empty repo":          func(i *publish.Intent) { i.Repo = "" },
		"empty base ref":      func(i *publish.Intent) { i.BaseRef = "" },
		"empty source head":   func(i *publish.Intent) { i.SourceHeadSHA = "" },
		"source without run": func(i *publish.Intent) {
			i.ProducingInvocationID = "inv-producing"
		},
		"run without source": func(i *publish.Intent) {
			i.ReservationRunID = "run-producing"
		},
	}
	for name, mutate := range cases {
		i := fixtureIntent()
		mutate(&i)
		if _, err := i.Encode(); err == nil {
			t.Errorf("%s: Encode accepted, want error", name)
		}
	}

	if _, err := publish.DecodeIntent([]byte(`{"identity":"","invocation_id":"","repo":"","base_ref":"","source_head_sha":""}`)); err == nil {
		t.Error("DecodeIntent accepted an empty intent, want error")
	}
	if _, err := publish.DecodeIntent([]byte(`not json`)); err == nil {
		t.Error("DecodeIntent accepted non-JSON, want error")
	}
	payload, err := fixtureIntent().Encode()
	if err != nil {
		t.Fatal(err)
	}
	widened := strings.Replace(string(payload), "{", `{"force":true,`, 1)
	if _, err := publish.DecodeIntent([]byte(widened)); err == nil {
		t.Error("DecodeIntent accepted an unknown field, want error")
	}
	for name, trailer := range map[string]string{
		"second JSON value": ` {"other":true}`,
		"garbage":           `garbage`,
	} {
		if _, err := publish.DecodeIntent([]byte(string(payload) + trailer)); err == nil {
			t.Errorf("DecodeIntent accepted trailing %s, want error", name)
		}
	}
}

func TestIntentKey(t *testing.T) {
	t.Parallel()
	key, err := publish.IntentKey("inv-0001", publish.IntentKindPublication)
	if err != nil {
		t.Fatal(err)
	}
	if key != "publish/inv-0001/publish.publication" {
		t.Errorf("IntentKey = %q", key)
	}
	if _, err := publish.IntentKey("", publish.IntentKindPublication); err == nil {
		t.Error("empty invocation id accepted, want error")
	}
	if _, err := publish.IntentKey("inv-0001", ""); err == nil {
		t.Error("empty kind accepted, want error")
	}
}

func TestMemoryLedgerConverges(t *testing.T) {
	t.Parallel()
	l := newMemoryLedger()
	first, recorded, err := l.Record(context.Background(), "k", "kind", []byte("original"), nil)
	if err != nil || !recorded || string(first) != "original" {
		t.Fatalf("first Record = (%q, %t, %v)", first, recorded, err)
	}
	prior, recorded, err := l.Record(context.Background(), "k", "kind", []byte("retry"), nil)
	if err != nil || recorded || string(prior) != "original" {
		t.Errorf("second Record = (%q, %t, %v), want original payload, not recorded", prior, recorded, err)
	}
}

var _ publish.IntentLedger = (*memoryLedger)(nil)

func TestValidateIntentDispositionHistoryRefusesHistoryTheCandidateLacks(t *testing.T) {
	t.Parallel()
	intent := fixtureIntent()
	if err := publish.ValidateIntentDispositionHistory(intent, publish.Candidate{}); err != nil {
		t.Fatalf("intent and candidate without history: %v", err)
	}
	intent.DispositionHistoryDigest = "sha256:03c663f9a986e10d214b2c31c75fa5088e2995674a8e8f2ba959111e06a23fb8"
	if err := publish.ValidateIntentDispositionHistory(intent, publish.Candidate{}); !errors.Is(err, publish.ErrPublicationConflict) {
		t.Fatalf("intent with history, candidate without = %v, want ErrPublicationConflict", err)
	}
}
