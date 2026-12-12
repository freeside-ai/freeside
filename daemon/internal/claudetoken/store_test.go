package claudetoken_test

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/claudetoken"
	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

const testSentinelToken = "sk-ant-" + "oat-STORE-TEST-0123456789abcdefghijklmnopqrstuvwxyz"

func testDigest(seed string) domain.Digest {
	return domain.Digest(contentaddr.Sum([]byte(seed)))
}

func TestStoreWritesAndReadsAnEntryWithItsDigests(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "claude-tokens")
	st, err := claudetoken.Open(dir)
	if err != nil {
		t.Fatalf("Open = %v", err)
	}
	token := []byte(testSentinelToken)
	tokenDigest := domain.Digest(contentaddr.Sum(token))
	treeDigest := testDigest("volume tree")
	if err := st.Write("claude-main-auth", token, []domain.Digest{tokenDigest, treeDigest, "", treeDigest}); err != nil {
		t.Fatalf("Write = %v", err)
	}
	entry, err := st.Read("claude-main-auth")
	if err != nil {
		t.Fatalf("Read = %v", err)
	}
	if !bytes.Equal(entry.Token, token) {
		t.Fatal("Read returned different token bytes")
	}
	if entry.TokenDigest != tokenDigest {
		t.Errorf("TokenDigest = %q, want %q", entry.TokenDigest, tokenDigest)
	}
	if !slices.Equal(entry.VolumeDigests, []domain.Digest{tokenDigest, treeDigest}) {
		t.Errorf("VolumeDigests = %v, want deduplicated [%s %s]", entry.VolumeDigests, tokenDigest, treeDigest)
	}
	if !entry.Matches(tokenDigest) {
		t.Error("entry did not match its token digest")
	}
	if !entry.Matches(treeDigest) {
		t.Error("entry did not match its volume tree digest")
	}
	if entry.Matches(testDigest("other")) || entry.Matches("") {
		t.Error("entry matched an unrecorded digest")
	}
}

func TestStoreEnforcesOwnerOnlyModes(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	dir := filepath.Join(root, "claude-tokens")
	st, err := claudetoken.Open(dir)
	if err != nil {
		t.Fatalf("Open = %v", err)
	}
	if err := st.Write("claude-main-auth", []byte(testSentinelToken), nil); err != nil {
		t.Fatalf("Write = %v", err)
	}
	dirInfo, err := os.Lstat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := dirInfo.Mode().Perm(); got != 0o700 {
		t.Errorf("store dir mode = %04o, want 0700", got)
	}
	for label, path := range map[string]string{
		"probe":  st.ProbeFile(),
		"token":  filepath.Join(dir, "claude-main-auth.token"),
		"record": filepath.Join(dir, "claude-main-auth.json"),
	} {
		info, err := os.Lstat(path)
		if err != nil {
			t.Fatalf("Lstat %s: %v", label, err)
		}
		if !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 {
			t.Errorf("%s mode = %v, want regular 0600", label, info.Mode())
		}
	}

	broadDir := filepath.Join(root, "broad-dir")
	if err := os.Mkdir(broadDir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(broadDir, 0o750); err != nil { //nolint:gosec // G302: intentionally broad mode to verify refusal
		t.Fatal(err)
	}
	if _, err := claudetoken.Open(broadDir); err == nil {
		t.Error("Open accepted a group-accessible directory")
	}

	if err := os.Chmod(filepath.Join(dir, "claude-main-auth.token"), 0o640); err != nil { //nolint:gosec // G302: intentionally broad mode to verify refusal
		t.Fatal(err)
	}
	if _, err := st.Read("claude-main-auth"); err == nil || errors.Is(err, claudetoken.ErrAbsent) || errors.Is(err, claudetoken.ErrDamaged) {
		t.Errorf("Read of a group-readable token file = %v, want unreadable error", err)
	}
}

func TestStoreRefusesInvalidEntryNamesBeforeTouchingDisk(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "claude-tokens")
	st, err := claudetoken.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"", ".", "..", ".probe", ".hidden", "a/b", "../escape", "a\\b", "has space"} {
		if err := st.Write(bad, []byte(testSentinelToken), nil); !errors.Is(err, claudetoken.ErrInvalidName) {
			t.Errorf("Write(%q) = %v, want ErrInvalidName", bad, err)
		}
		if _, err := st.Read(bad); !errors.Is(err, claudetoken.ErrInvalidName) {
			t.Errorf("Read(%q) = %v, want ErrInvalidName", bad, err)
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != ".probe" {
		t.Errorf("store dir entries after refused writes = %v, want only .probe", entries)
	}
}

func TestStoreRefusesSymlinkedDirectoryAndFiles(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	realDir := filepath.Join(root, "real")
	if err := os.Mkdir(realDir, 0o700); err != nil {
		t.Fatal(err)
	}
	linkDir := filepath.Join(root, "link-tokens")
	if err := os.Symlink(realDir, linkDir); err != nil {
		t.Fatal(err)
	}
	if _, err := claudetoken.Open(linkDir); err == nil {
		t.Error("Open accepted a symlinked directory")
	}

	danglingLink := filepath.Join(root, "dangling-tokens")
	if err := os.Symlink(filepath.Join(root, "missing"), danglingLink); err != nil {
		t.Fatal(err)
	}
	if _, err := claudetoken.Open(danglingLink); err == nil {
		t.Error("Open accepted a dangling symlink directory")
	}

	dir := filepath.Join(root, "claude-tokens")
	st, err := claudetoken.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Write("claude-main-auth", []byte(testSentinelToken), nil); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(root, "outside-token")
	if err := os.WriteFile(outside, []byte(testSentinelToken), 0o600); err != nil {
		t.Fatal(err)
	}
	tokenPath := filepath.Join(dir, "claude-main-auth.token")
	if err := os.Remove(tokenPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, tokenPath); err != nil {
		t.Fatal(err)
	}
	_, err = st.Read("claude-main-auth")
	if !errors.Is(err, syscall.ELOOP) {
		t.Errorf("Read of symlinked token file = %v, want ELOOP", err)
	}
}

func TestStoreReportsAbsentAndDamagedEntries(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "claude-tokens")
	st, err := claudetoken.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Read("missing-entry"); !errors.Is(err, claudetoken.ErrAbsent) {
		t.Errorf("Read of missing entry = %v, want ErrAbsent", err)
	}

	if err := st.Write("partial", []byte(testSentinelToken), nil); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, "partial.json")); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Read("partial"); !errors.Is(err, claudetoken.ErrAbsent) {
		t.Errorf("Read with missing record = %v, want ErrAbsent", err)
	}

	if err := st.Write("mismatched", []byte(testSentinelToken), nil); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "mismatched.token"), []byte(testSentinelToken+"-tampered"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Read("mismatched"); !errors.Is(err, claudetoken.ErrDamaged) {
		t.Errorf("Read of mismatched token = %v, want ErrDamaged", err)
	}

	if err := st.Write("bad-json", []byte(testSentinelToken), nil); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "bad-json.json"), []byte(`{"version":"freeside.claude-token-record/v1","extra":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Read("bad-json"); !errors.Is(err, claudetoken.ErrDamaged) {
		t.Errorf("Read of invalid record JSON = %v, want ErrDamaged", err)
	}
}

func TestStoreAndEntryFormatNeverPrintTokenBytes(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "claude-tokens")
	st, err := claudetoken.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Write("claude-main-auth", []byte(testSentinelToken), nil); err != nil {
		t.Fatal(err)
	}
	entry, err := st.Read("claude-main-auth")
	if err != nil {
		t.Fatal(err)
	}
	formatted := fmt.Sprintf("%s %v %+v %#v", entry, entry, entry, entry)
	if strings.Contains(formatted, testSentinelToken) {
		t.Errorf("formatted Entry leaked token bytes: %q", formatted)
	}
	text, err := entry.MarshalText()
	if err != nil || strings.Contains(string(text), testSentinelToken) {
		t.Errorf("Entry.MarshalText = %q, %v", text, err)
	}
	storeFormatted := fmt.Sprintf("%s %v %+v %#v %v", st, st, *st, st, (*claudetoken.Store)(nil))
	if strings.Contains(storeFormatted, dir) {
		t.Errorf("formatted Store exposed path: %q", storeFormatted)
	}
}

func TestOpenReadOnlyCreatesNothingAndReadsExistingEntries(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "claude-tokens")
	ro, err := claudetoken.OpenReadOnly(dir)
	if err != nil {
		t.Fatalf("OpenReadOnly(missing) = %v", err)
	}
	if _, err := os.Lstat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("OpenReadOnly created missing directory: %v", err)
	}
	if _, err := ro.Read("claude-main-auth"); !errors.Is(err, claudetoken.ErrAbsent) {
		t.Errorf("Read on missing read-only store = %v, want ErrAbsent", err)
	}
	if err := ro.Write("claude-main-auth", []byte(testSentinelToken), nil); err == nil {
		t.Error("Write on read-only store succeeded")
	}

	rw, err := claudetoken.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := rw.Write("claude-main-auth", []byte(testSentinelToken), nil); err != nil {
		t.Fatal(err)
	}
	entry, err := ro.Read("claude-main-auth")
	if err != nil || string(entry.Token) != testSentinelToken {
		t.Errorf("Read after write = %v, want stored token", err)
	}
}
