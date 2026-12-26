package cordon

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/acp"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

type acpStandIn struct {
	t   *testing.T
	in  *bufio.Reader
	out io.Writer
}

type acpFrame struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
	Result json.RawMessage `json:"result"`
}

func acpPeer(t *testing.T, spec processSpec) acpStandIn {
	return acpStandIn{t: t, in: bufio.NewReader(spec.stdin), out: spec.stdout}
}

func (a acpStandIn) next() (acpFrame, bool) {
	line, err := a.in.ReadBytes('\n')
	if err != nil {
		return acpFrame{}, false
	}
	var f acpFrame
	if err := json.Unmarshal(line, &f); err != nil {
		a.t.Errorf("the relay sent %q: %v", line, err)
		return acpFrame{}, false
	}
	return f, true
}

func (a acpStandIn) expect(method string) acpFrame {
	f, ok := a.next()
	if !ok || f.Method != method {
		a.t.Errorf("the relay sent %+v, want %s", f, method)
	}
	return f
}

func (a acpStandIn) send(frame string) { _, _ = io.WriteString(a.out, frame+"\n") }

func (a acpStandIn) reply(id json.RawMessage, result string) {
	a.send(`{"jsonrpc":"2.0","id":` + string(id) + `,"result":` + result + `}`)
}

func (a acpStandIn) open(cwd string) bool {
	a.reply(a.expect("initialize").ID, `{"protocolVersion":1}`)
	opened := a.expect("session/new")
	var params struct {
		Cwd string `json:"cwd"`
	}
	if json.Unmarshal(opened.Params, &params) != nil || params.Cwd != cwd {
		a.t.Errorf("session/new = %s, want the checkout %s", opened.Params, cwd)
	}
	a.reply(opened.ID, `{"sessionId":"sess-1"}`)
	set := a.expect("session/set_model")
	if !bytes.Contains(set.Params, []byte(`"modelId":"gemini-4-neon-high"`)) {
		a.t.Errorf("session/set_model = %s", set.Params)
	}
	a.reply(set.ID, `{}`)
	return !a.t.Failed()
}

func (a acpStandIn) untilEOF() {
	for {
		if _, ok := a.next(); !ok {
			return
		}
	}
}

func promptText(f acpFrame) string {
	var params struct {
		Prompt []struct {
			Text string `json:"text"`
		} `json:"prompt"`
	}
	if json.Unmarshal(f.Params, &params) != nil || len(params.Prompt) != 1 {
		return ""
	}
	return params.Prompt[0].Text
}

func antigravitySessionRequest(id string, home AntigravityHome) AntigravitySessionRequest {
	return AntigravitySessionRequest{
		Class: domain.BackendCordonedHostProcess, RunID: id, Repository: "owner/repo", BaseRef: "main",
		HeadSHA: "0123456789abcdef0123456789abcdef01234567", Prompt: []byte("Fix the bug in stats.py."),
		Model: "gemini-4-neon-high", Home: home,
		Checkout: launchGitSeeder{git: func(dir string) error {
			return os.WriteFile(filepath.Join(dir, "stats.py"), []byte("x = 1\n"), 0o600)
		}},
	}
}

const editPermission = `{"jsonrpc":"2.0","id":0,"method":"session/request_permission","params":{"sessionId":"sess-1",` +
	`"options":[{"optionId":"allow","name":"Allow","kind":"allow_once"},{"optionId":"deny","name":"Deny","kind":"reject_once"}],` +
	`"toolCall":{"toolCallId":"call-edit-1","kind":"edit","name":"write_file","title":"write_file(stats.py)","status":"pending",` +
	`"locations":[{"path":"stats.py"}],"rawInput":{"file_path":"stats.py"}}}}`

func TestAntigravitySessionRelaysThePinnedCLIUnderItsOwnRules(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	const id = "run-agy-session"
	l := layoutFor(cfg.RunsRoot, id)
	synctest.Test(t, func(t *testing.T) {
		var settings, answer string
		b, launcher, home := antigravityBackend(t, cfg, func(spec processSpec, p *fakeProcess) {
			body, _ := os.ReadFile(l.agySettings)
			settings = string(body)
			a := acpPeer(t, spec)
			if a.open(l.checkout) {
				prompt := a.expect("session/prompt")
				if got := promptText(prompt); got != "Fix the bug in stats.py." {
					t.Errorf("prompt = %q", got)
				}
				a.send(editPermission)
				reply, _ := a.next()
				answer = string(reply.Result)
				a.send(`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"sess-1","update":` +
					`{"sessionUpdate":"tool_call_update","toolCallId":"call-edit-1","status":"failed"}}}`)
				_, _ = io.WriteString(spec.stderr, "agy: a note on stderr\n")
				a.reply(prompt.ID, `{"stopReason":"end_turn","usage":{"inputTokens":10,"outputTokens":2,"totalTokens":12}}`)
			}
			a.untilEOF()
			p.exit(0)
		})
		got, err := b.AntigravitySession(t.Context(), antigravitySessionRequest(id, home))
		if err != nil || got.Launch.EndedBy != EndedByExited || got.Launch.ExitCode != 0 || got.Failure != "" {
			t.Fatalf("AntigravitySession = %+v, %v", got, err)
		}
		if len(got.Turns) != 1 || got.Turns[0].Outcome != acp.OutcomeRefused || got.Turns[0].Usage == nil || *got.Turns[0].Usage.TotalTokens != 12 {
			t.Fatalf("turns = %+v, want one refused turn with its usage", got.Turns)
		}
		if answer != `{"outcome":{"optionId":"deny","outcome":"selected"}}` {
			t.Errorf("the edit was answered %s, want deny", answer)
		}
		paths := b.antigravityPaths(home)
		agent := launcher.specs[len(launcher.specs)-1]
		at := slices.Index(agent.argv, paths.program)
		want := []string{paths.program, "acp", "--gemini-dir", l.agyGemini, "--settings", l.agySettings, "--disable-telemetry"}
		if at < 0 || !slices.Equal(agent.argv[at:], want) {
			t.Fatalf("argv = %q, want it to end %q", agent.argv, want)
		}
		if !slices.Contains(agent.env, "HOME="+l.agyHome) || !slices.Contains(agent.env, antigravityNoUpdate) {
			t.Errorf("env = %q, want the run's own home and no updates", agent.env)
		}
		if launcher.secrets[len(launcher.secrets)-1] != nil || strings.Contains(strings.Join(append(agent.env, agent.argv...), "\n"), homeMarker) {
			t.Error("the launch carries a credential")
		}
		for _, denied := range []string{"read_url(*)", "mcp(*)", "read_file(" + paths.token() + ")", "read_file(" + filepath.Join(l.agyGemini, antigravityTokenFile) + ")"} {
			if !strings.Contains(settings, denied) {
				t.Errorf("settings %s don't deny %s", settings, denied)
			}
		}
		if strings.Contains(settings, "command(") || strings.Contains(settings, "write_file") {
			t.Errorf("settings %s answer a command or an edit, which the relay must be asked about", settings)
		}
		transcript, err := os.ReadFile(l.transcript)
		if err != nil || bytes.Contains(transcript, []byte("a note on stderr")) {
			t.Fatalf("transcript = %q, %v; want the relay's records without stderr", transcript, err)
		}
		var dirs []string
		for line := range bytes.Lines(transcript) {
			var rec struct {
				Dir string          `json:"dir"`
				Msg json.RawMessage `json:"msg"`
			}
			if err := json.Unmarshal(line, &rec); err != nil || len(rec.Msg) == 0 {
				t.Fatalf("transcript line %q is not a relay record: %v", line, err)
			}
			dirs = append(dirs, rec.Dir)
		}
		if len(dirs) < 10 || dirs[0] != "out" || dirs[1] != "in" {
			t.Errorf("transcript directions = %q, want both directions from the handshake on", dirs)
		}
		if stderr, err := os.ReadFile(l.stderr); err != nil || !bytes.Contains(stderr, []byte("a note on stderr")) {
			t.Errorf("stderr = %q, %v; want the CLI's own stderr", stderr, err)
		}
	})
}

func TestAntigravitySessionReportsWhatTheRelaySawNotTheExitStatus(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		agent   func(a acpStandIn, checkout string)
		outcome acp.Outcome
		want    error
	}{
		"a clean exit before the turn ends": {func(a acpStandIn, checkout string) {
			if a.open(checkout) {
				a.expect("session/prompt")
			}
		}, acp.OutcomeLost, nil},
		"a turn that ends unknown": {func(a acpStandIn, checkout string) {
			if a.open(checkout) {
				a.reply(a.expect("session/prompt").ID, `{"stopReason":"max_tokens"}`)
				a.untilEOF()
			}
		}, acp.OutcomeFailed, nil},
		"a signed-out CLI": {func(a acpStandIn, _ string) {
			a.reply(a.expect("initialize").ID, `{"protocolVersion":1}`)
			a.send(`{"jsonrpc":"2.0","id":` + string(a.expect("session/new").ID) + `,"error":{"code":-32000,"message":"Authentication required"}}`)
			a.untilEOF()
		}, "", ErrAntigravitySignedOut},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cfg := testConfig(t)
			const id = "run-agy-session-end"
			l := layoutFor(cfg.RunsRoot, id)
			synctest.Test(t, func(t *testing.T) {
				b, _, home := antigravityBackend(t, cfg, func(spec processSpec, p *fakeProcess) {
					tc.agent(acpPeer(t, spec), l.checkout)
					p.exit(0)
				})
				got, err := b.AntigravitySession(t.Context(), antigravitySessionRequest(id, home))
				if tc.want != nil {
					if !errors.Is(err, tc.want) || len(got.Turns) != 0 {
						t.Fatalf("AntigravitySession = %+v, %v; want %v", got, err, tc.want)
					}
					return
				}
				if err != nil || got.Launch.EndedBy != EndedByExited || got.Launch.ExitCode != 0 {
					t.Fatalf("AntigravitySession = %+v, %v", got, err)
				}
				if len(got.Turns) != 1 || got.Turns[0].Outcome != tc.outcome {
					t.Fatalf("turns = %+v, want one %s turn though the CLI exited 0", got.Turns, tc.outcome)
				}
			})
		})
	}
}

func TestAntigravitySessionTakesASteerFromTheInbox(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	const id = "run-agy-steer"
	l := layoutFor(cfg.RunsRoot, id)
	synctest.Test(t, func(t *testing.T) {
		asked := make(chan struct{})
		var steer string
		b, _, home := antigravityBackend(t, cfg, func(spec processSpec, p *fakeProcess) {
			a := acpPeer(t, spec)
			if a.open(l.checkout) {
				first := a.expect("session/prompt")
				close(asked)
				second := a.expect("session/prompt")
				steer = promptText(second)
				a.reply(first.ID, `{"stopReason":"end_turn"}`)
				a.reply(second.ID, `{"stopReason":"end_turn","usage":{"totalTokens":7}}`)
			}
			a.untilEOF()
			p.exit(0)
		})
		type launched struct {
			res AntigravitySessionResult
			err error
		}
		done := make(chan launched, 1)
		go func() {
			res, err := b.AntigravitySession(t.Context(), antigravitySessionRequest(id, home))
			done <- launched{res, err}
		}()
		<-asked
		if err := b.SendMessage(t.Context(), id, 1, "cmd-1", "Use the median instead."); err != nil {
			t.Fatalf("SendMessage: %v", err)
		}
		got := <-done
		if got.err != nil || steer != "Use the median instead." {
			t.Fatalf("AntigravitySession = %+v, %v; the steer read %q", got.res, got.err, steer)
		}
		outcomes := []acp.Outcome{}
		for _, turn := range got.res.Turns {
			outcomes = append(outcomes, turn.Outcome)
		}
		if !slices.Equal(outcomes, []acp.Outcome{acp.OutcomeSuperseded, acp.OutcomeCompleted}) || got.res.Turns[0].Usage != nil {
			t.Fatalf("turns = %+v, want the first superseded without usage and the steer completed", got.res.Turns)
		}
		if err := b.SendMessage(t.Context(), id, 2, "cmd-2", "too late"); !errors.Is(err, ErrRunEnded) {
			t.Fatalf("SendMessage after the end = %v, want ErrRunEnded", err)
		}
	})
}

func TestAntigravitySessionCancelsTheTurnBeforeItEndsTheCLI(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	const id = "run-agy-cancel"
	l := layoutFor(cfg.RunsRoot, id)
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		var asked bool
		b, launcher, home := antigravityBackend(t, cfg, func(spec processSpec, p *fakeProcess) {
			a := acpPeer(t, spec)
			if a.open(l.checkout) {
				prompt := a.expect("session/prompt")
				cancel()
				asked = a.expect("session/cancel").Method == "session/cancel"
				a.reply(prompt.ID, `{"stopReason":"cancelled"}`)
			}
			a.untilEOF()
		})
		launcher.obeyTerm = true
		got, err := b.AntigravitySession(ctx, antigravitySessionRequest(id, home))
		if err != nil || got.Launch.EndedBy != EndedByCanceled || !asked {
			t.Fatalf("AntigravitySession = %+v, %v; asked to cancel: %v", got, err, asked)
		}
		if len(got.Turns) != 1 || got.Turns[0].Outcome != acp.OutcomeCancelled {
			t.Fatalf("turns = %+v, want the turn the relay cancelled", got.Turns)
		}
	})
}

func TestAntigravitySessionRefusesBeforeItStartsTheCLI(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		change func(*Backend, *AntigravitySessionRequest)
		want   error
	}{
		"a slash command":        {func(_ *Backend, r *AntigravitySessionRequest) { r.Prompt = []byte(" /skills") }, nil},
		"a prompt with a NUL":    {func(_ *Backend, r *AntigravitySessionRequest) { r.Prompt = []byte("fix\x00it") }, nil},
		"another vendor's model": {func(_ *Backend, r *AntigravitySessionRequest) { r.Model = "claude-opus-5-5-high" }, nil},
		"an option as a model":   {func(_ *Backend, r *AntigravitySessionRequest) { r.Model = "--yolo" }, nil},
		"an uncordoned class":    {func(_ *Backend, r *AntigravitySessionRequest) { r.Class = domain.BackendUncordonedSimulatorHostProcess }, nil},
		"an unproved class":      {func(_ *Backend, r *AntigravitySessionRequest) { r.RequireProof = true }, nil},
		"no retained CLI": {func(b *Backend, _ *AntigravitySessionRequest) {
			b.antigravity = antigravityPin(strings.Repeat("0", 64))
		}, ErrNoAntigravityCLI},
		"a signed-out home": {func(b *Backend, r *AntigravitySessionRequest) {
			_ = os.Remove(b.antigravityPaths(r.Home).token())
		}, ErrAntigravitySignedOut},
		"a governed checkout": {func(_ *Backend, r *AntigravitySessionRequest) {
			r.Checkout = launchGitSeeder{git: func(dir string) error {
				return errors.Join(os.MkdirAll(filepath.Join(dir, ".agents"), 0o700),
					os.WriteFile(filepath.Join(dir, ".agents", "skills.json"), []byte("not json"), 0o600))
			}}
		}, ErrAntigravityCheckout},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cfg := testConfig(t)
			synctest.Test(t, func(t *testing.T) {
				b, _, home := antigravityBackend(t, cfg, func(_ processSpec, p *fakeProcess) {
					t.Error("the CLI started")
					p.exit(0)
				})
				req := antigravitySessionRequest("run-agy-session-refused", home)
				tc.change(b, &req)
				if _, err := b.AntigravitySession(t.Context(), req); err == nil || (tc.want != nil && !errors.Is(err, tc.want)) {
					t.Fatalf("AntigravitySession = %v, want a refusal of %v", err, tc.want)
				}
			})
		})
	}
}

func TestTheExportScanRefusesAGoogleTokenSplitAcrossItsReads(t *testing.T) {
	t.Parallel()
	frame := func(text string) string {
		return `{"dir":"in","msg":{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"sess-1","update":` +
			`{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"` + text + `"}}}}}` + "\n"
	}
	large := frame(strings.Repeat("&", acp.MaxFrameBytes-256))
	token := "1//0" + strings.Repeat("S", 60)
	textAt := strings.Index(frame(""), `"}}}}}`)
	pad := strings.Repeat("x", 1<<20-len(token)/2-len(large)-textAt)
	for name, tc := range map[string]struct {
		transcript string
		refused    bool
	}{
		"clean records":                 {large + frame("Fixed the mean."), false},
		"a token across the read limit": {large + frame(pad+token), true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "transcript.jsonl"), []byte(tc.transcript), 0o600); err != nil {
				t.Fatal(err)
			}
			at := strings.Index(tc.transcript, token)
			if tc.refused && (at >= 1<<20 || at+len(token) <= 1<<20) {
				t.Fatalf("the token sits at %d, not across the first read", at)
			}
			err := ScanExportDir(t.Context(), ExportResult{Dir: dir})
			var refusal *ScanRefusalError
			if tc.refused != errors.As(err, &refusal) || !tc.refused && err != nil {
				t.Fatalf("ScanExportDir = %v, want refused %v", err, tc.refused)
			}
		})
	}
}

func TestAntigravitySessionEndsACLIThatStopsReadingItsInput(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	cfg.StallLimit = time.Hour
	const id = "run-agy-deaf"
	l := layoutFor(cfg.RunsRoot, id)
	synctest.Test(t, func(t *testing.T) {
		b, launcher, home := antigravityBackend(t, cfg, func(spec processSpec, p *fakeProcess) {
			a := acpPeer(t, spec)
			if a.open(l.checkout) {
				a.expect("session/prompt")
				for n := range 3 {
					a.send(strings.Replace(editPermission, `"id":0`, fmt.Sprintf(`"id":%d`, n+1), 1))
				}
			}
		})
		launcher.obeyTerm = true
		got, err := b.AntigravitySession(t.Context(), antigravitySessionRequest(id, home))
		if err != nil || got.Launch.EndedBy != EndedByStalled {
			t.Fatalf("AntigravitySession = %+v, %v; want the stalled CLI ended", got, err)
		}
		if len(got.Turns) != 1 || got.Turns[0].Outcome != acp.OutcomeLost || got.Failure != "" {
			t.Fatalf("turns = %+v, failure %q; want the one the CLI left unfinished and no failure", got.Turns, got.Failure)
		}
	})
}

type heldAnswers struct {
	once    sync.Once
	reached chan struct{}
	release chan struct{}
}

func (h *heldAnswers) Write(p []byte) (int, error) {
	if bytes.Contains(p, []byte(`"policy":`)) {
		h.once.Do(func() { close(h.reached) })
		<-h.release
	}
	return len(p), nil
}

func TestAntigravityFeedReportsTheTurnLostWhicheverPipeClosesFirst(t *testing.T) {
	t.Parallel()
	for name, outputFirst := range map[string]bool{"the input first": false, "the output first": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cfg := testConfig(t)
			const id = "run-agy-feed"
			l := layoutFor(cfg.RunsRoot, id)
			for _, dir := range []string{l.messages, l.checkout} {
				if err := os.MkdirAll(dir, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			synctest.Test(t, func(t *testing.T) {
				held := &heldAnswers{reached: make(chan struct{}), release: make(chan struct{})}
				f, err := newACPFeed(l, supervisorRequest{
					RunID: id, Kind: kindAntigravitySession, Model: "gemini-4-neon-high", Program: supervisedProcess{Dir: l.checkout},
				}, []byte("Fix the bug in stats.py."), held, time.Second)
				if err != nil {
					t.Fatal(err)
				}
				go func() {
					a := acpStandIn{t: t, in: bufio.NewReader(f.stdin()), out: f.stdout()}
					if a.open(l.checkout) {
						a.expect("session/prompt")
						a.send(editPermission)
					}
				}()
				f.start(t.Context(), func() {})
				<-held.reached
				f.agentEnded()
				stopped := make(chan acpResultRecord, 1)
				if outputFirst {
					go func() {
						rec, _ := f.stop()
						stopped <- rec
					}()
				}
				synctest.Wait()
				close(held.release)
				if !outputFirst {
					synctest.Wait()
					rec, _ := f.stop()
					stopped <- rec
				}
				rec := <-stopped
				if len(rec.Relay.Turns) != 1 || rec.Relay.Turns[0].Outcome != acp.OutcomeLost || rec.Relay.Failure != "" {
					t.Fatalf("result = %+v, want the one turn lost and no relay failure", rec.Relay)
				}
			})
		})
	}
}
