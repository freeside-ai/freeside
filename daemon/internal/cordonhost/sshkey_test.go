package cordonhost

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/execfixture"
)

// testHostKey and testFingerprint are an ed25519 key ssh-keygen made and
// the fingerprint `ssh-keygen -l` printed for it.
const (
	testHostKey     = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIEEVEtRYIIStrP3D7aYA1z1p6xPGw+NBygKE7eBDO+Ow"
	testFingerprint = "SHA256:Iv+XdgugkGVOyv0dp5Pxu0t0rzRfRgtvqJrZCpR/L1E"
	// otherHostKey is another ed25519 key.
	otherHostKey = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIHtVUxO/9VwSqAlpjiKLt1Ff4Myaz5GR4jHLRUVLBBVg"
)

func TestFingerprintIsOpenSSHs(t *testing.T) {
	t.Parallel()
	got, err := Fingerprint(testHostKey)
	if err != nil || got != testFingerprint {
		t.Fatalf("Fingerprint = %q, %v; want %q", got, err, testFingerprint)
	}
}

func TestCheckHostKeyRefusesAnythingButOneEd25519Key(t *testing.T) {
	t.Parallel()
	if err := CheckHostKey(otherHostKey); err != nil {
		t.Fatalf("CheckHostKey(an ed25519 key) = %v", err)
	}
	blob := strings.TrimPrefix(testHostKey, "ssh-ed25519 ")
	for name, key := range map[string]string{
		"another type":   "ssh-rsa " + blob,
		"no blob":        "ssh-ed25519",
		"a comment":      testHostKey + " me@host",
		"bad base64":     "ssh-ed25519 !!!",
		"a short blob":   "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIEEVEtRY",
		"trailing bytes": "ssh-ed25519 " + blob[:len(blob)-1] + "wAAAA",
		"a wrong name":   "ssh-ed25519 AAAAB3NzaC1yc2EAAAADAQABAAABAQ==",
	} {
		if err := CheckHostKey(key); err == nil {
			t.Errorf("%s: CheckHostKey(%q) = nil, want a refusal", name, key)
		}
	}
}

// fakeKeyscan writes a keyscan that records its arguments and prints out.
func fakeKeyscan(t *testing.T, out string) (program, argsFile string) {
	t.Helper()
	dir := t.TempDir()
	program, argsFile = filepath.Join(dir, "ssh-keyscan"), filepath.Join(dir, "args")
	body := "#!/bin/sh\nfor a in \"$@\"; do printf '%s\\n' \"$a\"; done > '" + argsFile + "'\ncat <<'EOF'\n" + out + "EOF\n"
	execfixture.Write(t, program, []byte(body), 0o700)
	return program, argsFile
}

func TestScanHostKey(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	program, argsFile := fakeKeyscan(t, "# mini.lan:2222 SSH-2.0-OpenSSH_10.0\n[mini.lan]:2222 "+testHostKey+"\n")
	key, err := ScanHostKey(ctx, program, t.TempDir(), "mini.lan:2222")
	if err != nil || key != testHostKey {
		t.Fatalf("ScanHostKey = %q, %v; want the one key", key, err)
	}
	args, err := os.ReadFile(argsFile) //nolint:gosec // G304: the fake keyscan's record in the test's directory
	if err != nil {
		t.Fatal(err)
	}
	if got, want := strings.Fields(string(args)), []string{"-t", "ed25519", "-T", "10", "-p", "2222", "--", "mini.lan"}; !slices.Equal(got, want) {
		t.Fatalf("keyscan argv = %q, want %q", got, want)
	}
	for name, out := range map[string]string{
		"no key":        "# mini.lan SSH-2.0-OpenSSH_10.0\n",
		"two keys":      "mini.lan " + testHostKey + "\nmini.lan " + otherHostKey + "\n",
		"another type":  "mini.lan ssh-rsa AAAAB3NzaC1yc2EAAAADAQABAAABAQ==\n",
		"a broken line": "mini.lan\n",
	} {
		program, _ := fakeKeyscan(t, out)
		if key, err := ScanHostKey(ctx, program, t.TempDir(), "mini.lan"); err == nil {
			t.Errorf("%s: ScanHostKey = %q, want a refusal", name, key)
		}
	}
	if _, err := ScanHostKey(ctx, program, t.TempDir(), "-oProxyCommand=x"); err == nil {
		t.Fatal("ScanHostKey took an address that reads as an option")
	}
}

func TestParseAddress(t *testing.T) {
	t.Parallel()
	for address, want := range map[string][2]string{
		"mini.lan":      {"mini.lan", ""},
		"mini.lan:2222": {"mini.lan", "2222"},
		"10.0.0.5":      {"10.0.0.5", ""},
		"[fe80::1]:22":  {"fe80::1", "22"},
		"fe80::1":       {"fe80::1", ""},
	} {
		host, port, err := ParseAddress(address)
		if err != nil || host != want[0] || port != want[1] {
			t.Errorf("ParseAddress(%q) = %q, %q, %v; want %q, %q", address, host, port, err, want[0], want[1])
		}
	}
	for _, address := range []string{
		"", "-oProxyCommand=x", "agent@mini.lan", "mini.lan:0", "mini.lan:65536",
		"mini.lan:022", "mini lan", "[fe80::1]", "mini.lan:ssh",
	} {
		if host, port, err := ParseAddress(address); err == nil {
			t.Errorf("ParseAddress(%q) = %q, %q; want a refusal", address, host, port)
		}
	}
}

func TestWriteKnownHostsHoldsOnlyThePinnedKey(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "known_hosts")
	if err := os.WriteFile(path, []byte("h1 "+otherHostKey+"\n"), 0o644); err != nil { //nolint:gosec // G306: a stale file WriteKnownHosts must replace
		t.Fatal(err)
	}
	if err := WriteKnownHosts(path, "h1", testHostKey); err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(path) //nolint:gosec // G304: a file in the test's directory
	if err != nil {
		t.Fatal(err)
	}
	if string(body) != "h1 "+testHostKey+"\n" {
		t.Fatalf("known hosts = %q", body)
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("known hosts mode = %v, %v; want 0600", info.Mode().Perm(), err)
	}
	if err := WriteKnownHosts(path, "h 1", testHostKey); err == nil {
		t.Fatal("WriteKnownHosts took an alias with a space")
	}
	if err := WriteKnownHosts(path, "h1", testHostKey+" comment"); err == nil {
		t.Fatal("WriteKnownHosts took a key with a comment")
	}
}

func TestEnsureDaemonKey(t *testing.T) {
	t.Parallel()
	if _, err := os.Stat(SSHKeygen); err != nil {
		t.Skipf("no %s: %v", SSHKeygen, err)
	}
	ctx := context.Background()
	dir := filepath.Join(t.TempDir(), "ssh")
	public, err := EnsureDaemonKey(ctx, SSHKeygen, dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := CheckHostKey(public); err != nil {
		t.Fatalf("public key %q: %v", public, err)
	}
	key := filepath.Join(dir, DaemonKeyName)
	if info, err := os.Stat(key); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("private key mode = %v, %v; want 0600", info.Mode().Perm(), err)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 1 {
		t.Fatalf("key directory holds %v, %v; want the private key alone", entries, err)
	}
	again, err := EnsureDaemonKey(ctx, SSHKeygen, dir)
	if err != nil || again != public {
		t.Fatalf("a second EnsureDaemonKey = %q, %v; want the same key %q", again, err, public)
	}
	if err := os.Chmod(key, 0o644); err != nil { //nolint:gosec // G302: the readable key EnsureDaemonKey must refuse
		t.Fatal(err)
	}
	if _, err := EnsureDaemonKey(ctx, SSHKeygen, dir); err == nil {
		t.Fatal("EnsureDaemonKey used a private key others can read")
	}
	if err := os.Chmod(key, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o755); err != nil { //nolint:gosec // G302: the listable directory EnsureDaemonKey must refuse
		t.Fatal(err)
	}
	if _, err := EnsureDaemonKey(ctx, SSHKeygen, dir); err == nil {
		t.Fatal("EnsureDaemonKey used a key directory others can list")
	}
}

func TestOpenSSHToolsRunByAbsolutePathWithOnlyPathAndHome(t *testing.T) {
	t.Parallel()
	for _, tool := range []string{SSH, SSHKeygen, SSHKeyscan} {
		if !filepath.IsAbs(tool) {
			t.Errorf("%s is not an absolute path", tool)
		}
	}
	home := t.TempDir()
	out, err := runTool(t.Context(), "/usr/bin/env", home)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := strings.Fields(string(out)), []string{"PATH=/usr/bin:/bin", "HOME=" + home}; !slices.Equal(got, want) {
		t.Fatalf("a tool's environment = %q, want %q", got, want)
	}
	if _, err := runTool(t.Context(), "env", home); err == nil {
		t.Fatal("runTool ran a program PATH resolves")
	}
}

func TestMakeDaemonKeyKeepsTheKeyAlreadyInPlace(t *testing.T) {
	t.Parallel()
	if _, err := os.Stat(SSHKeygen); err != nil {
		t.Skipf("no %s: %v", SSHKeygen, err)
	}
	dir := t.TempDir()
	key := filepath.Join(dir, DaemonKeyName)
	if err := os.WriteFile(key, []byte("the first caller's key"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := makeDaemonKey(t.Context(), SSHKeygen, dir, key); err != nil {
		t.Fatalf("a caller that lost the race: %v", err)
	}
	if got, err := os.ReadFile(key); err != nil || string(got) != "the first caller's key" { //nolint:gosec // G304: the test's own key file
		t.Fatalf("the first caller's key was replaced: %v", err)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 1 {
		t.Fatalf("the key directory holds %v, %v", entries, err)
	}
}

func TestCheckPrivateRefusesAFileAnotherAccountOwns(t *testing.T) {
	t.Parallel()
	const rootOnly = "/etc/master.passwd"
	info, err := os.Lstat(rootOnly)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 || os.Geteuid() == 0 {
		t.Skipf("no root-owned 0600 file at %s to refuse: %v", rootOnly, err)
	}
	if err := checkPrivate(rootOnly, false); err == nil {
		t.Fatal("checkPrivate accepted a file another account owns")
	}
}
