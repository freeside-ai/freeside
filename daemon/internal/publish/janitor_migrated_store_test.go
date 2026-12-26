package publish_test

import (
	"compress/gzip"
	"database/sql"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/strayrequest"
)

const lastOneStrikeBuildDatabase = "../../cmd/freesided/testdata/stored-corpus/20261226-764c2a588190/spec-approval/freeside.db.gz"

func databaseLeftByAKilledOneStrikeBuild(t *testing.T, requestedAt, heldUntil time.Time) string {
	t.Helper()
	compressed, err := os.Open(lastOneStrikeBuildDatabase)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = compressed.Close() }()
	body, err := gzip.NewReader(compressed)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "store.db")
	file, err := os.Create(path) //nolint:gosec // test-owned path
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(file, body); err != nil { //nolint:gosec // a committed fixture
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(t.Context(), `INSERT INTO publish_installation_mint_holds
		(installation_id, registration_id, requested_at, held_until) VALUES (701, 501, ?, ?)`,
		requestedAt.Format(time.RFC3339Nano), heldUntil.Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestJanitorMintsAtOnceOnADatabaseAKilledOneStrikeBuildLeft(t *testing.T) {
	t.Parallel()
	heldUntil := fixedNow().Add(69 * time.Minute)
	path := databaseLeftByAKilledOneStrikeBuild(t, fixedNow(), heldUntil)
	st, err := store.Open(t.Context(), path, store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	recorder, err := publish.NewStoreRecorder(st)
	if err != nil {
		t.Fatal(err)
	}
	f := &heldTokenForge{now: fixedNow().Add(time.Second)}
	srv := httptest.NewServer(strayrequest.Ignore(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { f.serve(t, w, r) })))
	t.Cleanup(srv.Close)
	h := &strikeFixture{
		forge: f, ks: twoRegistrationKeystore(t), srv: srv,
		dbPath: path, store: st, strikes: recorder,
	}
	h.requireDeadlines(t, heldUntil)
	j, _ := h.start(t)
	if err := j.RunScheduledPass(t.Context()); err != nil || len(j.RegistrationFaults()) != 0 || !j.ActiveFor(501) {
		t.Fatalf("first pass = %v, faults %v, active %t", err, j.RegistrationFaults(), j.ActiveFor(501))
	}
	h.requireDeadlines(t, heldUntil)
}
