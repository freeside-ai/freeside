package codex

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/procbound"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
)

const (
	usageDeadline = time.Minute
	usageFloor    = 5*time.Minute + usageDeadline + time.Minute
	usageSandbox  = "/usr/bin/sandbox-exec"
	usageProfile  = `(version 1)
(deny default)
(import "system.sb")
(deny network*)
(deny mach-lookup)
(define root (param "ROOT"))
(define home (string-append root "/home"))
(define cli (string-append root "/codex"))
(allow process-exec (literal cli))
(allow file-read-metadata file-test-existence (path-ancestors root))
(allow file-read* (subpath root))
(allow file-map-executable (literal cli))
(allow file-write* (subpath home) (subpath (string-append root "/tmp")))
(deny file-write* (literal home) (literal (string-append home "/auth.json")) (literal (string-append home "/config.toml")))
(allow network-outbound (remote tcp (param "RELAY")))`
)

var (
	errUsagePin    = errors.New("cannot verify the host Codex CLI. Check its executable and SHA-256 pin")
	errUsageLaunch = errors.New("cannot start the isolated Codex reader. Check macOS sandbox support and the CLI version")
	errUsageExpiry = errors.New("the Codex CLI needs at least seven minutes of access token life. Retry after credential renewal")
)

type UsageReader struct {
	CLI           string
	SHA256        string
	ScratchParent string
}

func (r UsageReader) Supported() bool {
	return runtime.GOOS == "darwin" && r.CLI != "" && r.SHA256 != ""
}

func (r UsageReader) Read(ctx context.Context, snapshot runnerio.CodexAccessSnapshot, req runnerio.UsageCollectionRequest) (runnerio.UsageCollection, error) {
	return r.read(ctx, snapshot, req, &usageRelay{})
}

func (r UsageReader) read(ctx context.Context, snapshot runnerio.CodexAccessSnapshot, req runnerio.UsageCollectionRequest, relay *usageRelay) (runnerio.UsageCollection, error) {
	var reply []byte
	err := r.session(ctx, snapshot, req.Enrollment.AccountBinding, relay, relay, func(ctx context.Context, root string) (err error) {
		reply, err = runUsage(ctx, root, relay, snapshot)
		return err
	})
	if err != nil {
		return runnerio.UsageCollection{}, err
	}
	return UsageResult(reply, req, time.Now().UTC())
}

func (r UsageReader) session(
	ctx context.Context, snapshot runnerio.CodexAccessSnapshot, account string, relay *usageRelay, serve http.Handler,
	run func(ctx context.Context, root string) error,
) (retErr error) {
	ctx, cancel := context.WithTimeout(ctx, usageDeadline)
	defer cancel()
	if !r.Supported() {
		return errUsageLaunch
	}
	if snapshot.Expires().Before(time.Now().Add(usageFloor)) {
		return errUsageExpiry
	}
	auth, _, err := runnerio.InspectCodexHostAuth(runnerio.CodexAuthSubscription, snapshot.Reveal())
	if err != nil || *auth.Tokens.RefreshToken != "" || auth.Tokens.AccountID == nil || *auth.Tokens.AccountID != account {
		return errUsageExpiry
	}
	relay.tokens = auth.Tokens
	if prepareUsageParent(r.ScratchParent) != nil {
		return errUsageLaunch
	}
	dir, err := os.MkdirTemp(r.ScratchParent, usageDirPrefix)
	if err != nil {
		return errUsageLaunch
	}
	held, err := os.Open(dir) //nolint:gosec // G304: the directory created above
	if err != nil {
		_ = os.Remove(dir)
		return errUsageLaunch
	}
	defer func() { _ = held.Close() }()
	if lockUsageDir(held) != nil {
		_ = os.Remove(dir)
		return errUsageLaunch
	}
	defer func() {
		if os.RemoveAll(dir) != nil {
			retErr = errors.Join(errors.New("cannot remove the temporary Codex snapshot. Inspect codex-usage in the daemon's state directory"), retErr)
		}
	}()
	root, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return errUsageLaunch
	}
	if !r.stageCLI(root) {
		return errUsagePin
	}
	server, err := relay.listen(ctx, serve)
	if err != nil {
		return err
	}
	defer func() { _ = server.Close() }()
	err = run(ctx, root)
	if server.Shutdown(ctx) != nil || usageExpired(ctx) {
		err = errUsageTimeout
	}
	return relay.verdict(err)
}

func (r UsageReader) stageCLI(root string) bool {
	if !filepath.IsAbs(r.CLI) || len(r.SHA256) != 64 {
		return false
	}
	src, err := os.OpenFile(r.CLI, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return false
	}
	defer func() { _ = src.Close() }()
	info, err := src.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 || info.Size() > 1<<30 {
		return false
	}
	dir, err := os.OpenRoot(root)
	if err != nil {
		return false
	}
	defer func() { _ = dir.Close() }()
	dst, err := dir.OpenFile("codex", os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o500)
	if err != nil {
		return false
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(dst, h), io.LimitReader(src, info.Size()+1))
	return dst.Close() == nil && err == nil && n == info.Size() && hex.EncodeToString(h.Sum(nil)) == r.SHA256
}

func runUsage(ctx context.Context, root string, r *usageRelay, snapshot runnerio.CodexAccessSnapshot) ([]byte, error) {
	if usageExpired(ctx) {
		return nil, errUsageTimeout
	}
	cmd, err := prepareUsage(ctx, root, r, snapshot)
	if err != nil {
		return nil, err
	}
	if usageExpired(ctx) {
		return nil, errUsageTimeout
	}
	if snapshot.Expires().Before(time.Now().Add(usageFloor)) {
		return nil, errUsageExpiry
	}
	return exchangeWithCLI(cmd)
}

func usageExpired(ctx context.Context) bool {
	deadline, ok := ctx.Deadline()
	return ctx.Err() != nil || ok && !time.Now().UTC().Before(deadline)
}

func prepareUsage(ctx context.Context, root string, r *usageRelay, snapshot runnerio.CodexAccessSnapshot) (*exec.Cmd, error) {
	if err := stageHome(root, r, snapshot, ""); err != nil {
		return nil, err
	}
	return usageCommand(ctx, root, r.host, "app-server"), nil
}

func stageHome(root string, r *usageRelay, snapshot runnerio.CodexAccessSnapshot, config string) error {
	home, tmp, cwd := filepath.Join(root, "home"), filepath.Join(root, "tmp"), filepath.Join(root, "cwd")
	for _, dir := range []string{home, tmp, cwd} {
		if os.Mkdir(dir, 0o700) != nil {
			return errUsageLaunch
		}
	}
	config = fmt.Sprintf("chatgpt_base_url=%q\ncli_auth_credentials_store=\"file\"\n", r.url()+"/backend-api") + config
	if os.WriteFile(filepath.Join(home, "config.toml"), []byte(config), 0o400) != nil ||
		os.WriteFile(filepath.Join(home, "auth.json"), snapshot.Reveal(), 0o400) != nil {
		return errUsageLaunch
	}
	return nil
}

func exchangeWithCLI(cmd *exec.Cmd) ([]byte, error) {
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, errUsageLaunch
	}
	defer func() { _ = in.Close() }()
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, errUsageLaunch
	}
	defer func() { _ = out.Close() }()
	if cmd.Start() != nil {
		return nil, errUsageLaunch
	}
	defer func() { procbound.Reap(cmd); _ = cmd.Wait() }()
	return usageExchange(in, out)
}

func usageCommand(ctx context.Context, root, host, verb string) *exec.Cmd {
	home, proxy := filepath.Join(root, "home"), "http://"+host
	cmd := exec.CommandContext(ctx, usageSandbox, "-D", "ROOT="+root, "-D", "RELAY=localhost:"+strings.TrimPrefix(host, "127.0.0.1:"), "-p", usageProfile, filepath.Join(root, "codex"), verb) //nolint:gosec // G204: fixed profile and verb, private staged executable verified by digest, and local listener port
	cmd.Dir = filepath.Join(root, "cwd")
	cmd.Env = []string{
		"HOME=" + home, "CODEX_HOME=" + home, "TMPDIR=" + filepath.Join(root, "tmp"), "PATH=/usr/bin:/bin",
		"HTTP_PROXY=" + proxy, "HTTPS_PROXY=" + proxy, "NO_PROXY=127.0.0.1", "CODEX_REFRESH_TOKEN_URL_OVERRIDE=" + proxy + "/oauth/token",
	}
	procbound.Bind(cmd, 0)
	return cmd
}

func usageExchange(in io.Writer, out io.Reader) ([]byte, error) {
	scanner := bufio.NewScanner(io.LimitReader(out, 2*maxUsageBytes))
	scanner.Buffer(nil, maxUsageBytes)
	if _, err := fmt.Fprintln(in, `{"id":1,"method":"initialize","params":{"clientInfo":{"name":"freeside_usage","version":"1"}}}`); err != nil {
		return nil, errUsageLaunch
	}
	if _, err := usageReply(scanner, 1); err != nil {
		return nil, errUsageLaunch
	}
	if _, err := fmt.Fprintln(in, `{"method":"initialized"}
{"id":2,"method":"account/rateLimits/read","params":{"excludeResetCreditDetails":true}}`); err != nil {
		return nil, errUsageLaunch
	}
	return usageReply(scanner, 2)
}

func usageReply(scanner *bufio.Scanner, id int) ([]byte, error) {
	for scanner.Scan() {
		var msg struct {
			ID     *int            `json:"id"`
			Method string          `json:"method"`
			Result json.RawMessage `json:"result"`
			Error  json.RawMessage `json:"error"`
		}
		if strictjson.DecodeAllowingUnknownFields(scanner.Bytes(), &msg, strictjson.RejectInvalidUTF8, maxUsageBytes) != nil {
			break
		}
		if msg.ID == nil && msg.Method != "" {
			continue
		}
		if msg.ID == nil || *msg.ID != id || msg.Method != "" || msg.Error != nil || len(msg.Result) == 0 || msg.Result[0] != '{' {
			break
		}
		return msg.Result, nil
	}
	return nil, errUsageReply
}
