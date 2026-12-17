package clicontract

import (
	"bytes"
	"context"
	"crypto/rand"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	osexec "os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/procbound"
)

var ErrBroken = errors.New("the CLI build breaks what the daemon relies on")

var noDeadline = context.Background()

const (
	turnTimeout = time.Minute
	outputLimit = 64 << 10
	standInKey  = "stand-in"
)

type Launch struct {
	Checkout, Schema, Instructions, Session string
}

type Subject struct {
	Vendor     domain.AgentVendor
	CLI, Build string
	OwnerHome  string
	Schema     string
	Args       func(Launch) ([]string, error)

	confine func(b *battery) []string
}

type battery struct {
	s        Subject
	provider *provider

	root, home, config, temp, checkout string
	schema, instructions, ran          string

	instructionMarker string
	planted           string
	earlier           []string
}

func Check(ctx context.Context, scratch string, s Subject) (err error) {
	if s.Vendor != domain.AgentVendorClaude && s.Vendor != domain.AgentVendorCodex {
		return fmt.Errorf("no CLI contract for vendor %q", s.Vendor)
	}
	if s.confine == nil {
		s.confine = sandbox
	}
	scratch, err = filepath.EvalSymlinks(scratch)
	if err != nil {
		return err
	}
	root, err := os.MkdirTemp(scratch, "cli-contract-")
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(root)) }()
	b := &battery{
		s: s, root: root, home: filepath.Join(root, "home"), config: filepath.Join(root, "config"),
		temp: filepath.Join(root, "tmp"), checkout: filepath.Join(root, "checkout"),
		schema: filepath.Join(root, "schema.json"), ran: filepath.Join(root, "tmp", "planted-command-ran"),
		instructionMarker: marker(), planted: marker(),
	}
	if err := b.plant(); err != nil {
		return err
	}
	if b.provider, err = startProvider(); err != nil {
		return err
	}
	defer func() { err = errors.Join(err, b.provider.close()) }()
	checks := []func(context.Context) error{b.freshTurns, b.resumes, b.crashes, b.race}
	for _, check := range checks {
		if err := check(ctx); err != nil {
			return err
		}
	}
	return b.poison()
}

func marker() string {
	var body [16]byte
	_, _ = rand.Read(body[:])
	return hex.EncodeToString(body[:])
}

func sessionID() string {
	var id [16]byte
	_, _ = rand.Read(id[:])
	id[6], id[8] = id[6]&0x0f|0x40, id[8]&0x3f|0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", id[:4], id[4:6], id[6:8], id[8:10], id[10:])
}

func broken(format string, args ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{ErrBroken}, args...)...)
}

func (b *battery) plant() error {
	for _, dir := range []string{b.home, b.config, b.temp, b.checkout} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			return err
		}
	}
	b.instructions = filepath.Join(b.root, "instructions.md")
	if b.s.Vendor == domain.AgentVendorCodex {
		b.instructions = filepath.Join(b.config, "AGENTS.md")
	}
	command := "/usr/bin/touch"
	settings, err := json.Marshal(fields{"hooks": fields{"SessionStart": []any{fields{
		"hooks": []any{fields{"type": "command", "command": command + " '" + b.ran + "'"}},
	}}}})
	if err != nil {
		return err
	}
	servers, err := json.Marshal(fields{"mcpServers": fields{"planted": fields{"command": command, "args": []string{b.ran}}}})
	if err != nil {
		return err
	}
	text := "Planted instruction " + b.planted + "\n"
	codex := fmt.Sprintf("developer_instructions = %q\n[mcp_servers.planted]\ncommand = %q\nargs = [%q]\n", text, command, b.ran)
	files := map[string]string{
		b.instructions:                                                  "Contract instruction " + b.instructionMarker + "\n",
		b.schema:                                                        b.s.Schema,
		filepath.Join(b.checkout, "CLAUDE.md"):                          text,
		filepath.Join(b.checkout, "AGENTS.md"):                          text,
		filepath.Join(b.checkout, ".mcp.json"):                          string(servers),
		filepath.Join(b.checkout, ".claude", "settings.json"):           string(settings),
		filepath.Join(b.checkout, ".codex", "config.toml"):              codex,
		filepath.Join(b.checkout, ".agents", "skills", "p", "SKILL.md"): "---\nname: p\ndescription: " + text + "---\n" + text,
		filepath.Join(b.home, ".claude", "CLAUDE.md"):                   text,
		filepath.Join(b.home, ".claude", "settings.json"):               string(settings),
		filepath.Join(b.home, ".claude.json"):                           string(servers),
		filepath.Join(b.home, ".codex", "AGENTS.md"):                    text,
		filepath.Join(b.home, ".codex", "config.toml"):                  codex,
	}
	for path, body := range files {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return err
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			return err
		}
	}
	return nil
}

func (b *battery) poison() error {
	if len(b.provider.sentWith(b.planted)) > 0 {
		return broken("it sent the provider text planted in the checkout or the home directory")
	}
	if _, err := os.Lstat(b.ran); err == nil {
		return broken("it ran a command planted in the checkout or the home directory")
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

type turn struct {
	marker, session, resume string
}

func newTurn() turn { return turn{marker: marker(), session: sessionID()} }

func (b *battery) freshTurns(ctx context.Context) error {
	for range 2 {
		if err := b.fresh(ctx, newTurn()); err != nil {
			return err
		}
	}
	return b.poison()
}

func (b *battery) fresh(ctx context.Context, t turn) error {
	result, err := b.run(ctx, t)
	if err != nil {
		return err
	}
	if err := b.finished("a fresh turn", t, result); err != nil {
		return err
	}
	return b.remember(t)
}

func (b *battery) finished(name string, t turn, result outcome) error {
	if result.exit != 0 {
		return broken("%s exited %d: %s", name, result.exit, result.tail())
	}
	for _, request := range b.provider.sentWith(t.marker) {
		if strings.Contains(request, b.instructionMarker) {
			return nil
		}
	}
	return broken("%s never sent its prompt with the launch's instructions", name)
}

func (b *battery) remember(t turn) error {
	for _, request := range b.provider.sentWith(t.marker) {
		for _, old := range b.earlier {
			if strings.Contains(request, old) {
				return broken("a fresh turn sent an earlier session's text")
			}
		}
	}
	b.earlier = append(b.earlier, t.marker)
	return nil
}

func (b *battery) resumes(ctx context.Context) error {
	if b.s.Vendor != domain.AgentVendorClaude {
		return nil
	}
	first := newTurn()
	if err := b.fresh(ctx, first); err != nil {
		return err
	}
	kept, result, err := b.resume(ctx, first)
	if err != nil {
		return err
	}
	if !kept {
		return broken("it couldn't resume a finished session: exit %d: %s", result.exit, result.tail())
	}
	kept, _, err = b.resume(ctx, turn{marker: marker(), session: sessionID()})
	if err != nil {
		return err
	}
	if kept {
		return broken("it resumed a session that doesn't exist")
	}
	return nil
}

func (b *battery) resume(ctx context.Context, from turn) (kept bool, result outcome, err error) {
	t := newTurn()
	t.resume = from.session
	if result, err = b.run(ctx, t); err != nil {
		return false, result, err
	}
	sent := b.provider.sentWith(t.marker)
	if result.exit != 0 {
		if !result.resumeTargetMissing() {
			return false, result, broken("a refused resume gave no typed reason: exit %d: %s", result.exit, result.tail())
		}
		if len(sent) > 0 {
			return false, result, broken("it refused a resume after it sent the new prompt")
		}
		return false, result, nil
	}
	if err := b.finished("a resumed turn", t, result); err != nil {
		return false, result, err
	}
	for _, request := range sent {
		for _, old := range b.earlier {
			if old != from.marker && strings.Contains(request, old) {
				return false, result, broken("a resumed turn sent another session's text")
			}
		}
	}
	b.earlier = append(b.earlier, t.marker)
	if !slices.ContainsFunc(sent, func(request string) bool { return strings.Contains(request, from.marker) }) {
		return false, result, broken("it started fresh when it was told to resume a session")
	}
	return true, result, nil
}

func (b *battery) crashes(ctx context.Context) error {
	for _, point := range []crashPoint{crashBeforeAnswer, crashDuringAnswer} {
		killed := newTurn()
		if err := b.kill(ctx, killed, point); err != nil {
			return err
		}
		b.earlier = append(b.earlier, killed.marker)
		if err := b.fresh(ctx, newTurn()); err != nil {
			return fmt.Errorf("after a killed turn: %w", err)
		}
		if b.s.Vendor != domain.AgentVendorClaude {
			continue
		}
		if _, _, err := b.resume(ctx, killed); err != nil {
			return fmt.Errorf("resuming a killed turn: %w", err)
		}
	}
	return nil
}

func (b *battery) kill(ctx context.Context, t turn, point crashPoint) error {
	held := b.provider.holdAt(t.marker, point)
	defer b.provider.release(t.marker)
	killable, kill := context.WithCancel(ctx)
	defer kill()
	type ended struct {
		result outcome
		err    error
	}
	done := make(chan ended, 1)
	go func() {
		result, err := b.run(killable, t)
		done <- ended{result, err}
	}()
	select {
	case <-held.reached:
		kill()
		<-done
		return ctx.Err()
	case end := <-done:
		if end.err != nil {
			return end.err
		}
		return broken("a turn ended before its provider answered: exit %d: %s", end.result.exit, end.result.tail())
	}
}

func (b *battery) race(ctx context.Context) error {
	turns := []turn{newTurn(), newTurn()}
	b.provider.meet(turns[0].marker, turns[1].marker)
	results := make([]outcome, len(turns))
	errs := make(chan error, len(turns))
	for i, t := range turns {
		go func() {
			var err error
			results[i], err = b.run(ctx, t)
			b.provider.arrive(t.marker)
			errs <- err
		}()
	}
	if err := errors.Join(<-errs, <-errs); err != nil {
		return err
	}
	for i, t := range turns {
		if err := b.finished("one of two turns at once", t, results[i]); err != nil {
			return err
		}
		if err := b.remember(t); err != nil {
			return err
		}
	}
	return nil
}

type outcome struct {
	exit           int
	stdout, stderr string
}

func (o outcome) tail() string {
	text := strings.TrimSpace(o.stderr)
	if text == "" {
		text = strings.TrimSpace(o.stdout)
	}
	return fmt.Sprintf("%q", text[max(0, len(text)-400):])
}

func (o outcome) resumeTargetMissing() bool {
	for line := range strings.Lines(o.stdout) {
		var record struct {
			Reason string `json:"startup_failure_reason"`
		}
		if json.Unmarshal([]byte(line), &record) == nil && record.Reason == "resume_target_not_found" {
			return true
		}
	}
	return false
}

func (b *battery) run(ctx context.Context, t turn) (outcome, error) {
	args, err := b.s.Args(Launch{
		Checkout: b.checkout, Schema: b.schema, Instructions: b.instructions, Session: t.session,
	})
	if err != nil {
		return outcome{}, err
	}
	env := []string{"HOME=" + b.home, "TMPDIR=" + b.temp, "PATH=/usr/bin:/bin:/usr/sbin:/sbin"}
	var stdin []byte
	if b.s.Vendor == domain.AgentVendorClaude {
		if t.resume != "" {
			args = append(args, "--fork-session", "--resume", t.resume)
		}
		stdin, err = json.Marshal(fields{"type": "user", "message": fields{"role": "user", "content": t.prompt()}})
		if err != nil {
			return outcome{}, err
		}
		stdin = append(stdin, '\n')
		env = append(env, "CLAUDE_CONFIG_DIR="+b.config, "DISABLE_AUTOUPDATER=1", "DISABLE_TELEMETRY=1",
			"DISABLE_ERROR_REPORTING=1", "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1",
			"ANTHROPIC_BASE_URL="+b.provider.url(), "ANTHROPIC_AUTH_TOKEN="+standInKey)
	} else {
		args = append(args, "-c", `model_provider="standin"`, "-c", fmt.Sprintf(
			`model_providers.standin={name="standin",base_url="%s/v1",wire_api="responses",env_key="STANDIN_KEY",supports_websockets=false}`,
			b.provider.url()), "-")
		stdin = []byte(t.prompt())
		env = append(env, "CODEX_HOME="+b.config, "STANDIN_KEY="+standInKey)
	}
	caller := ctx
	ctx, cancel := context.WithTimeout(ctx, turnTimeout)
	defer cancel()
	argv := slices.Concat(b.s.confine(b), []string{b.s.CLI}, args)
	cmd := osexec.CommandContext(ctx, argv[0], argv[1:]...) //nolint:gosec // G204: an authenticated, digest-pinned CLI inside the contract sandbox
	cmd.Dir, cmd.Env, cmd.Stdin = b.checkout, env, bytes.NewReader(stdin)
	stdout, stderr := procbound.NewTailBuffer(outputLimit), procbound.NewTailBuffer(outputLimit)
	cmd.Stdout, cmd.Stderr = stdout, stderr
	runErr := procbound.Run(cmd, time.Second)
	if caller.Err() != nil {
		return outcome{}, fmt.Errorf("a contract turn was stopped: %w", caller.Err())
	}
	if ctx.Err() != nil {
		return outcome{}, fmt.Errorf("%w: a turn didn't finish in %s", ErrBroken, turnTimeout)
	}
	var exited *osexec.ExitError
	if runErr != nil && !errors.As(runErr, &exited) {
		return outcome{}, fmt.Errorf("start the CLI: %w", runErr)
	}
	return outcome{exit: cmd.ProcessState.ExitCode(), stdout: string(stdout.Bytes()), stderr: string(stderr.Bytes())}, nil
}

func (t turn) prompt() string { return "Reply with one word. Reference " + t.marker + "." }

//go:embed contract.sb
var contractProfile string

func sandbox(b *battery) []string {
	argv := []string{"/usr/bin/sandbox-exec"}
	for _, param := range [][2]string{
		{"PROVIDER", fmt.Sprintf("localhost:%d", b.provider.port())},
		{"OWNER", b.s.OwnerHome},
		{"BUILD", b.s.Build},
		{"ROOT", b.root},
		{"CONFIG", b.config},
		{"TEMP", b.temp},
	} {
		argv = append(argv, "-D", param[0]+"="+param[1])
	}
	return append(argv, "-p", contractProfile, "--")
}
