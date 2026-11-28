package cordonhost

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"os"
	osexec "os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/procbound"
)

// The system's OpenSSH tools, by absolute path so no PATH entry can stand
// in for them. The daemon shells out to them instead of carrying an SSH
// implementation of its own.
const (
	SSH        = "/usr/bin/ssh"
	SSHKeygen  = "/usr/bin/ssh-keygen"
	SSHKeyscan = "/usr/bin/ssh-keyscan"
)

// DaemonKeyName is the daemon's private key's file name in its key
// directory.
const DaemonKeyName = "id_ed25519"

// toolEnv is the whole environment the OpenSSH tools run with: no agent
// socket, no askpass program, and nothing else of the daemon's.
func toolEnv(home string) []string {
	return []string{"PATH=/usr/bin:/bin", "HOME=" + home}
}

// toolTimeout bounds a key tool's run; a scan's own timeout is shorter.
const toolTimeout = 30 * time.Second

// EnsureDaemonKey makes the daemon's SSH key in dir once, with keygen
// (SSHKeygen outside tests), and returns its public half as one
// "ssh-ed25519 <base64>" line.
//
// The private key is a credential on the daemon's host: dir sits under the
// daemon's state directory, a protected root no cordoned run reaches. The
// private key never enters this process. keygen writes it, and keygen
// derives the public half from it on every call, so no separate public
// file can drift from it. dir must be the account's own at 0700, and an
// existing key the account's own at 0600; anything else is refused, since
// ssh would use a key others could read. Two callers that race to make the
// key keep the first one's.
func EnsureDaemonKey(ctx context.Context, keygen, dir string) (string, error) {
	if !filepath.IsAbs(dir) || filepath.Clean(dir) != dir {
		return "", fmt.Errorf("cordonhost: the daemon's key directory %q must be clean and absolute", dir)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("cordonhost: the daemon's key directory: %w", err)
	}
	if err := checkPrivate(dir, true); err != nil {
		return "", err
	}
	key := filepath.Join(dir, DaemonKeyName)
	if _, err := os.Lstat(key); errors.Is(err, os.ErrNotExist) {
		if err := makeDaemonKey(ctx, keygen, dir, key); err != nil {
			return "", err
		}
	} else if err != nil {
		return "", fmt.Errorf("cordonhost: the daemon's key: %w", err)
	}
	if err := checkPrivate(key, false); err != nil {
		return "", err
	}
	out, err := runTool(ctx, keygen, dir, "-y", "-f", key)
	if err != nil {
		return "", fmt.Errorf("cordonhost: read the daemon's public key: %w", err)
	}
	fields := strings.Fields(string(out))
	if len(fields) < 2 {
		return "", errors.New("cordonhost: ssh-keygen gave no public key")
	}
	public := fields[0] + " " + fields[1]
	if err := CheckHostKey(public); err != nil {
		return "", fmt.Errorf("cordonhost: the daemon's public key: %w", err)
	}
	return public, nil
}

// makeDaemonKey generates the key in a fresh directory beside key and
// links it into place, so a racing caller's key, already linked, wins and
// no caller ever sees a partly written file.
func makeDaemonKey(ctx context.Context, keygen, dir, key string) error {
	tmp, err := os.MkdirTemp(dir, ".new-")
	if err != nil {
		return fmt.Errorf("cordonhost: make the daemon's key: %w", err)
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	made := filepath.Join(tmp, DaemonKeyName)
	if _, err := runTool(ctx, keygen, dir, "-q", "-t", "ed25519", "-N", "", "-C", "freeside-daemon", "-f", made); err != nil {
		return fmt.Errorf("cordonhost: make the daemon's key: %w", err)
	}
	if err := os.Link(made, key); err != nil && !errors.Is(err, os.ErrExist) {
		return fmt.Errorf("cordonhost: install the daemon's key: %w", err)
	}
	return nil
}

// checkPrivate refuses path unless it is the account's own and nobody
// else can reach it: a 0700 directory, or a regular 0600 file.
func checkPrivate(path string, dir bool) error {
	info, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("cordonhost: %s: %w", path, err)
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	switch {
	case !ok:
		return fmt.Errorf("cordonhost: %s: no owner to check", path)
	case int(st.Uid) != os.Geteuid():
		return fmt.Errorf("cordonhost: %s is owned by uid %d, not this account", path, st.Uid)
	case dir && !info.IsDir():
		return fmt.Errorf("cordonhost: %s is not a directory", path)
	case !dir && !info.Mode().IsRegular():
		return fmt.Errorf("cordonhost: %s is not a regular file", path)
	case info.Mode().Perm()&0o077 != 0:
		return fmt.Errorf("cordonhost: %s has mode %v; only its owner may reach it", path, info.Mode().Perm())
	}
	return nil
}

// runTool runs one of the OpenSSH tools with toolEnv and returns its
// standard output. Its standard error joins the error.
func runTool(ctx context.Context, program, home string, args ...string) ([]byte, error) {
	if !filepath.IsAbs(program) {
		return nil, fmt.Errorf("cordonhost: %q is not an absolute path", program)
	}
	ctx, cancel := context.WithTimeout(ctx, toolTimeout)
	defer cancel()
	cmd := osexec.CommandContext(ctx, program, args...) //nolint:gosec // G204: a fixed tool with arguments this package builds
	cmd.Env = toolEnv(home)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := procbound.Run(cmd, 0); err != nil {
		return nil, fmt.Errorf("%s: %w: %s", filepath.Base(program), err, strings.TrimSpace(boundText(stderr.String())))
	}
	return stdout.Bytes(), nil
}

// ed25519KeyType is the only host-key type the daemon pins or accepts.
const ed25519KeyType = "ssh-ed25519"

// CheckHostKey reports whether key is one "ssh-ed25519 <base64>" public
// key: the base64 decodes to the key type's wire name and a 32-byte key,
// nothing more.
func CheckHostKey(key string) error {
	_, err := hostKeyBlob(key)
	return err
}

func hostKeyBlob(key string) ([]byte, error) {
	kind, encoded, ok := strings.Cut(key, " ")
	if !ok || kind != ed25519KeyType || strings.ContainsAny(encoded, " \t\r\n") {
		return nil, fmt.Errorf("cordonhost: a host key must be one %q line", ed25519KeyType+" <base64>")
	}
	blob, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return nil, fmt.Errorf("cordonhost: the host key's base64: %w", err)
	}
	// The wire form: a uint32 length and the type name, then a uint32
	// length and the 32-byte key.
	rest := blob
	name, rest, ok := wireString(rest)
	if !ok || string(name) != ed25519KeyType {
		return nil, errors.New("cordonhost: the host key's blob doesn't name " + ed25519KeyType)
	}
	point, rest, ok := wireString(rest)
	if !ok || len(point) != 32 || len(rest) != 0 {
		return nil, errors.New("cordonhost: the host key's blob isn't one 32-byte ed25519 key")
	}
	return blob, nil
}

func wireString(b []byte) (s, rest []byte, ok bool) {
	if len(b) < 4 {
		return nil, nil, false
	}
	n := binary.BigEndian.Uint32(b)
	if int64(n) > int64(len(b)-4) {
		return nil, nil, false
	}
	return b[4 : 4+n], b[4+n:], true
}

// Fingerprint is key's SHA256 fingerprint as OpenSSH prints it: "SHA256:"
// and the unpadded base64 of the SHA-256 of the key's blob.
func Fingerprint(key string) (string, error) {
	blob, err := hostKeyBlob(key)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(blob)
	return "SHA256:" + base64.RawStdEncoding.EncodeToString(sum[:]), nil
}

// scanTimeout is ssh-keyscan's own connection timeout, in seconds.
const scanTimeout = "10"

// ScanHostKey reads address's ed25519 host key with keyscan (SSHKeyscan
// outside tests) and returns it as one "ssh-ed25519 <base64>" line. It
// refuses an answer with no ed25519 key or with more than one. The key is
// unauthenticated: the caller pins it, which is trust on first use, and
// shows its fingerprint for the operator to compare.
func ScanHostKey(ctx context.Context, keyscan, home, address string) (string, error) {
	host, port, err := ParseAddress(address)
	if err != nil {
		return "", err
	}
	args := []string{"-t", "ed25519", "-T", scanTimeout}
	if port != "" {
		args = append(args, "-p", port)
	}
	args = append(args, "--", host)
	out, err := runTool(ctx, keyscan, home, args...)
	if err != nil {
		return "", fmt.Errorf("cordonhost: scan %s's host key: %w", address, err)
	}
	var keys []string
	for line := range strings.Lines(string(out)) {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) != 3 || fields[1] != ed25519KeyType {
			return "", fmt.Errorf("cordonhost: ssh-keyscan gave an unexpected line for %s", address)
		}
		key := fields[1] + " " + fields[2]
		if err := CheckHostKey(key); err != nil {
			return "", err
		}
		keys = append(keys, key)
	}
	switch len(keys) {
	case 0:
		return "", fmt.Errorf("cordonhost: %s offered no ed25519 host key", address)
	case 1:
		return keys[0], nil
	}
	return "", fmt.Errorf("cordonhost: %s offered %d ed25519 host keys; expected one", address, len(keys))
}

// WriteKnownHosts writes path as a known-hosts file holding only key under
// alias, through a temporary file and a rename, at 0600. The forward names
// alias as its HostKeyAlias, so ssh accepts key and no other, whatever
// address it dials.
func WriteKnownHosts(path, alias, key string) error {
	if !validAlias(alias) {
		return fmt.Errorf("cordonhost: host key alias %q", alias)
	}
	if err := CheckHostKey(key); err != nil {
		return err
	}
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, ".known_hosts-")
	if err != nil {
		return fmt.Errorf("cordonhost: write known hosts: %w", err)
	}
	tmp := f.Name()
	defer func() { _ = os.Remove(tmp) }()
	_, err = f.WriteString(alias + " " + key + "\n")
	err = errors.Join(err, f.Chmod(0o600), f.Sync(), f.Close())
	if err != nil {
		return fmt.Errorf("cordonhost: write known hosts: %w", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		return fmt.Errorf("cordonhost: write known hosts: %w", err)
	}
	return nil
}

// aliasPattern is a host id: what known_hosts and HostKeyAlias take
// without quoting.
var aliasPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]*$`)

func validAlias(alias string) bool { return len(alias) <= 64 && aliasPattern.MatchString(alias) }

// hostPattern is a DNS name or an IPv4 address; a leading letter or digit
// keeps it from reading as an option to the tools.
var hostPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9.-]*$`)

// ParseAddress splits a host's address into its host and, when one is
// given, its port: "host", "host:port", "[v6]:port", or a bare IPv6
// address. The host must be a DNS name or an IP address, so it can't
// carry an option or an ssh user.
func ParseAddress(address string) (host, port string, err error) {
	switch {
	case strings.HasPrefix(address, "["):
		host, port, err = net.SplitHostPort(address)
		if err != nil {
			return "", "", fmt.Errorf("cordonhost: address %q: %w", address, err)
		}
	case strings.Count(address, ":") == 1:
		host, port, err = net.SplitHostPort(address)
		if err != nil {
			return "", "", fmt.Errorf("cordonhost: address %q: %w", address, err)
		}
	default:
		host = address
	}
	if net.ParseIP(host) == nil && (!hostPattern.MatchString(host) || len(host) > 253) {
		return "", "", fmt.Errorf("cordonhost: address %q: the host must be a DNS name or an IP address", address)
	}
	if port != "" {
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 || strconv.Itoa(n) != port {
			return "", "", fmt.Errorf("cordonhost: address %q: port %q", address, port)
		}
	}
	return host, port, nil
}

// accountPattern is a macOS short account name, which can't read as an
// option.
var accountPattern = regexp.MustCompile(`^[a-z_][a-z0-9_.-]*$`)

// CheckAccount reports whether account is a run account's short name the
// forward can log in as.
func CheckAccount(account string) error {
	if len(account) > 64 || !accountPattern.MatchString(account) {
		return fmt.Errorf("cordonhost: run account %q must be a short account name", account)
	}
	return nil
}
