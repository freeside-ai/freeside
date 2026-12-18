package cordon

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	osexec "os/exec"
	"path/filepath"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/term"

	"github.com/freeside-ai/freeside/daemon/internal/procbound"
	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
)

const (
	antigravitySignInTimeout = 20 * time.Minute
	antigravityTierBudget    = 30 * time.Second
	antigravityTierNameCap   = 128

	antigravityACPLineCap         = 64 << 10
	antigravityACPOutputCap       = 1 << 20
	antigravityACPUnauthenticated = -32000
	antigravityACPInitialize      = `{"jsonrpc":"2.0","id":1,"method":"initialize",` +
		`"params":{"protocolVersion":1,"clientCapabilities":{}}}`
	antigravityACPSessionNew = `{"jsonrpc":"2.0","id":2,"method":"session/new",` +
		`"params":{"cwd":"/tmp","mcpServers":[]}}`
)

var errAntigravityTierUnread = errors.New("cordon: the Antigravity plan tier could not be read")

type Terminal struct {
	Stdin, Stdout, Stderr *os.File
}

const AntigravitySignInGuidance = "Antigravity sign-in: open the URL the CLI prints, sign in, then paste " +
	"the authorization code or the full URL it lands on. If the CLI keeps waiting after it reports " +
	"the sign-in, press Ctrl-D to end it; Freeside then checks the sign-in itself.\n" +
	"Before you sign in, check that telemetry is off on this Google account: nothing reads the setting " +
	"back, and a cordoned run can reach the telemetry host.\n"

var ErrNoTerminal = errors.New(
	"the Antigravity sign-in needs an interactive terminal")

func OpenTerminal(stdin, stdout, stderr *os.File) (Terminal, func() error, error) {
	if !term.IsTerminal(int(stdin.Fd())) || !term.IsTerminal(int(stdout.Fd())) {
		return Terminal{}, nil, ErrNoTerminal
	}
	state, err := term.GetState(int(stdin.Fd()))
	if err != nil {
		return Terminal{}, nil, fmt.Errorf("read the terminal's state: %w", err)
	}
	restore := func() error {
		if err := term.Restore(int(stdin.Fd()), state); err != nil {
			return fmt.Errorf("restore the terminal's state: %w", err)
		}
		return nil
	}
	return Terminal{Stdin: stdin, Stdout: stdout, Stderr: stderr}, restore, nil
}

func (b *Backend) SignInAntigravity(
	ctx context.Context, home AntigravityHome, cli string, terminal Terminal,
) (tier string, err error) {
	if home == (AntigravityHome{}) {
		return "", errors.New("cordon: an Antigravity sign-in needs the home to create")
	}
	if terminal.Stdin == nil || terminal.Stdout == nil || terminal.Stderr == nil {
		return "", errors.New("cordon: the Antigravity sign-in needs the operator's terminal")
	}
	state := b.stateDir()
	if err := b.antigravity.retain(state, cli); err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Join(state, antigravityHomesDir), 0o700); err != nil {
		return "", fmt.Errorf("cordon: create the Antigravity homes: %w", err)
	}
	if err := os.Mkdir(home.dir(state), 0o700); err != nil {
		return "", fmt.Errorf("cordon: create the Antigravity home: %w", err)
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, b.RemoveAntigravityHome(home))
		}
	}()
	console, err := b.openAntigravityConsole(home)
	if err != nil {
		return "", err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(console.scratch)) }()
	if err := console.signIn(ctx, terminal); err != nil {
		return "", err
	}
	if err := b.setUpAntigravityHome(ctx, console); err != nil {
		return "", err
	}
	answer, err := b.AntigravityCall(ctx, AntigravityCallRequest{Home: home, Operation: AntigravityModels})
	if err != nil {
		return "", err
	}
	if answer.SignedOut {
		return "", ErrAntigravitySignedOut
	}
	if answer.ExitCode != 0 {
		return "", fmt.Errorf("cordon: the Antigravity sign-in check was inconclusive: it exited %d", answer.ExitCode)
	}
	tier, err = console.tier(ctx)
	if errors.Is(err, ErrAntigravitySignedOut) || ctx.Err() != nil {
		return "", errors.Join(err, ctx.Err())
	}
	return tier, nil
}

func (b *Backend) RemoveAntigravityHome(home AntigravityHome) error {
	if !antigravityHomeName.MatchString(home.name) {
		return fmt.Errorf("%w: it has no name", ErrAntigravityHome)
	}
	if err := os.RemoveAll(home.dir(b.stateDir())); err != nil {
		return fmt.Errorf("cordon: remove the Antigravity home: %w", err)
	}
	return nil
}

func (b *Backend) CheckAntigravityHome(home AntigravityHome) error {
	root, err := openAntigravityHome(home.dir(b.stateDir()))
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	if _, err := antigravityRunSettings(root); err != nil {
		return err
	}
	for _, name := range []string{antigravityTokenFile, antigravityInstallation, antigravityProjectCache, antigravityConfigDir} {
		if _, err := root.Lstat(name); errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("%w: %s is missing", ErrAntigravityHomeNotSetUp, name)
		} else if err != nil {
			return fmt.Errorf("%w: %w", ErrAntigravityHome, err)
		}
	}
	return nil
}

func (b *Backend) setUpAntigravityHome(ctx context.Context, console antigravityConsole) error {
	var output bytes.Buffer
	status, err := console.run(ctx, antigravityCallTimeout, nil, &output, "models")
	if err != nil {
		return err
	}
	if saysSignedOut(status, output.Bytes()) {
		return ErrAntigravitySignedOut
	}
	if status != 0 {
		return fmt.Errorf("cordon: the Antigravity CLI could not set up its home: it exited %d", status)
	}
	return b.CheckAntigravityHome(console.home)
}

type antigravityConsole struct {
	home    AntigravityHome
	dir     string
	scratch string
	argv    []string
	env     []string
}

func (b *Backend) openAntigravityConsole(home AntigravityHome) (antigravityConsole, error) {
	state := b.stateDir()
	scratch, err := os.MkdirTemp(state, "antigravity-console-")
	if err != nil {
		return antigravityConsole{}, fmt.Errorf("cordon: create the sign-in's scratch home: %w", err)
	}
	if err := os.Symlink(home.dir(state), filepath.Join(scratch, ".gemini")); err != nil {
		return antigravityConsole{}, errors.Join(fmt.Errorf("cordon: link the Antigravity home: %w", err), os.RemoveAll(scratch))
	}
	return antigravityConsole{
		home: home, dir: home.dir(state), scratch: scratch,
		argv: append(b.consoleArgv(antigravityConsoleRules(b.cfg.Home)), b.antigravity.path(state)),
		env: []string{
			"HOME=" + scratch, "TMPDIR=" + scratch, "PATH=/usr/bin:/bin:/usr/sbin:/sbin", "TERM=" + os.Getenv("TERM"), antigravityNoUpdate,
		},
	}, nil
}

func sandboxedConsole(rules string) []string { return []string{sandboxExec, "-p", rules} }

func antigravityConsoleRules(home string) string {
	var denied strings.Builder
	for _, dir := range []string{"/.gemini", "/.config/antigravity", "/Library/Keychains"} {
		fmt.Fprintf(&denied, "\n  (subpath %s)", sbString(home+dir))
	}
	return "(version 1)\n(allow default)\n(deny file-read-data file-read-xattr file-write*" + denied.String() + ")\n" +
		"(deny mach-lookup (global-name \"com.apple.securityd.xpc\"))\n" +
		"(deny authorization-right-obtain)\n"
}

const antigravityNoTelemetry = "--disable-telemetry"

func (c antigravityConsole) arguments(args ...string) []string {
	return append(c.argv[:len(c.argv):len(c.argv)], args...)
}

func (c antigravityConsole) signIn(ctx context.Context, terminal Terminal) error {
	ctx, cancel := context.WithTimeout(ctx, antigravitySignInTimeout)
	defer cancel()
	argv := c.arguments("acp", "--login", "--gemini-dir", c.dir, antigravityNoTelemetry)
	cmd := osexec.CommandContext(ctx, argv[0], argv[1:]...) //nolint:gosec // G204: sandbox-exec with fixed rules and the pinned CLI
	cmd.Dir, cmd.Env, cmd.WaitDelay = c.scratch, c.env, time.Second
	cmd.Stdin, cmd.Stdout, cmd.Stderr = terminal.Stdin, terminal.Stdout, terminal.Stderr
	if err := cmd.Run(); err != nil {
		return errors.Join(fmt.Errorf("cordon: the Antigravity sign-in failed: %w", err), ctx.Err())
	}
	return nil
}

func (c antigravityConsole) run(
	ctx context.Context, timeout time.Duration, stdin io.Reader, stdout io.Writer, args ...string,
) (int, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	argv := c.arguments(args...)
	cmd := osexec.CommandContext(ctx, argv[0], argv[1:]...) //nolint:gosec // G204: sandbox-exec with fixed rules and the pinned CLI
	cmd.Dir, cmd.Env = c.scratch, c.env
	stderr := procbound.NewTailBuffer(MaxAntigravityAnswer)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = stdin, stdout, stderr
	err := procbound.Run(cmd, time.Second)
	var exit *osexec.ExitError
	if err != nil && (!errors.As(err, &exit) || ctx.Err() != nil) {
		return 0, errors.Join(fmt.Errorf("cordon: run the Antigravity CLI: %w", err), ctx.Err())
	}
	status := cmd.ProcessState.ExitCode()
	if saysSignedOut(status, stderr.Bytes()) {
		return status, ErrAntigravitySignedOut
	}
	return status, nil
}

func (c antigravityConsole) tier(ctx context.Context) (string, error) {
	stdinR, stdinW := io.Pipe()
	stdoutR, stdoutW := io.Pipe()
	type answer struct {
		tier string
		err  error
	}
	answered := make(chan answer, 1)
	go func() {
		tier, err := converseTier(stdinW, stdoutR)
		answered <- answer{tier, err}
	}()
	_, err := c.run(ctx, antigravityTierBudget+15*time.Second, stdinR, stdoutW, "acp", "--gemini-dir", c.dir, antigravityNoTelemetry)
	_ = stdoutW.Close()
	_ = stdinR.CloseWithError(errAntigravityTierUnread)
	got := <-answered
	if got.err != nil {
		return "", errors.Join(got.err, err)
	}
	return got.tier, nil
}

func converseTier(stdin *io.PipeWriter, stdout *io.PipeReader) (string, error) {
	timer := time.AfterFunc(antigravityTierBudget, func() {
		_ = stdout.CloseWithError(errAntigravityTierUnread)
		_ = stdin.CloseWithError(errAntigravityTierUnread)
	})
	defer func() {
		_ = stdin.Close()
		timer.Stop()
		_, _ = io.Copy(io.Discard, stdout)
	}()
	lines := bufio.NewReaderSize(io.LimitReader(stdout, antigravityACPOutputCap), antigravityACPLineCap)
	if _, err := io.WriteString(stdin, antigravityACPInitialize+"\n"); err != nil {
		return "", errAntigravityTierUnread
	}
	if opened, err := awaitACPAnswer(lines, "1"); err != nil || opened.Error != nil {
		return "", errAntigravityTierUnread
	}
	if _, err := io.WriteString(stdin, antigravityACPSessionNew+"\n"); err != nil {
		return "", errAntigravityTierUnread
	}
	session, err := awaitACPAnswer(lines, "2")
	switch {
	case err != nil:
		return "", err
	case session.Error != nil && session.Error.Code == antigravityACPUnauthenticated:
		return "", ErrAntigravitySignedOut
	case session.Error != nil:
		return "", errAntigravityTierUnread
	}
	return decodeAntigravityTier(session.Result)
}

type acpMessage struct {
	ID     json.RawMessage `json:"id"`
	Result json.RawMessage `json:"result"`
	Error  *struct {
		Code int `json:"code"`
	} `json:"error"`
}

func awaitACPAnswer(lines *bufio.Reader, id string) (acpMessage, error) {
	for {
		line, err := lines.ReadSlice('\n')
		if err != nil {
			return acpMessage{}, errAntigravityTierUnread
		}
		line = bytes.TrimSpace(line)
		if len(line) == 0 {
			continue
		}
		var message acpMessage
		if err := strictjson.DecodeAllowingUnknownFields(
			line, &message, strictjson.RejectInvalidUTF8, strictjson.Limit(antigravityACPLineCap),
		); err != nil {
			return acpMessage{}, errAntigravityTierUnread
		}
		if string(message.ID) == id {
			return message, nil
		}
	}
}

func decodeAntigravityTier(result json.RawMessage) (string, error) {
	var answer struct {
		Meta struct {
			Antigravity struct {
				Tier struct {
					Name string `json:"name"`
				} `json:"tier"`
			} `json:"antigravity"`
		} `json:"_meta"`
	}
	if err := strictjson.DecodeAllowingUnknownFields(
		result, &answer, strictjson.RejectInvalidUTF8, strictjson.Limit(antigravityACPLineCap),
	); err != nil {
		return "", errAntigravityTierUnread
	}
	name := answer.Meta.Antigravity.Tier.Name
	if name == "" || len(name) > antigravityTierNameCap || !utf8.ValidString(name) ||
		strings.ContainsFunc(name, func(r rune) bool { return !unicode.IsPrint(r) }) {
		return "", errAntigravityTierUnread
	}
	return name, nil
}
