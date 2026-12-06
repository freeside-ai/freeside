package ward

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestReviewCredentialKeepsItsBytesAfterTheCallerWipesTheBufferItCameFrom(t *testing.T) {
	t.Parallel()
	source := []byte("review-credential-body")
	credential := NewReviewCredential(source)
	for i := range source {
		source[i] = 0
	}
	_, delivered, err := readReviewAuth(t.TempDir(), "", &credential)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(delivered, []byte("review-credential-body")) {
		t.Fatalf("delivered %q after the caller wiped its buffer", delivered)
	}
}

func TestReadReviewAuthRereadsTheSnapshotSoAChangeBetweenTwoChecksIsSeen(t *testing.T) {
	t.Parallel()
	root, err := os.MkdirTemp(t.TempDir(), "review-input-")
	if err != nil {
		t.Fatal(err)
	}
	snapshot := filepath.Join(root, "auth.json")
	if err := os.WriteFile(snapshot, []byte(`{"first":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, first, err := readReviewAuth(root, snapshot, nil); err != nil || string(first) != `{"first":true}` {
		t.Fatalf("first read = %q, %v", first, err)
	}
	if err := os.WriteFile(snapshot, []byte(`{"second":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	_, second, err := readReviewAuth(root, snapshot, nil)
	if err != nil {
		t.Fatal(err)
	}
	if string(second) != `{"second":true}` {
		t.Fatalf("second read = %q, want the changed snapshot", second)
	}
}
