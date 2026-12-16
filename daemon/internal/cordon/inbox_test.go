package cordon

import (
	"bufio"
	"context"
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

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func steerScript(got chan<- string, release <-chan struct{}, code int) agentScript {
	return func(spec processSpec, p *fakeProcess) {
		in := bufio.NewReader(spec.stdin)
		for {
			_, text, err := readFrame(in)
			if err != nil {
				break
			}
			got <- text
			if text == "end turn" {
				_, _ = fmt.Fprintln(spec.stdout, `{"subtype":"success","type":"result"}`)
			}
		}
		<-release
		p.exit(code)
	}
}

type launchOutcome struct {
	result LaunchResult
	err    error
}

func launchInBackground(t *testing.T, b *Backend, req LaunchRequest) <-chan launchOutcome {
	done := make(chan launchOutcome, 1)
	go func() {
		got, err := b.Launch(t.Context(), req)
		done <- launchOutcome{got, err}
	}()
	return done
}

func TestSendMessageReachesARunningWriterOnce(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	synctest.Test(t, func(t *testing.T) {
		got, release := make(chan string, 8), make(chan struct{})
		b := fakeBackend(t, cfg, &fakeLauncher{host: newFakeHost(), script: steerScript(got, release, 0)})
		done := launchInBackground(t, b, request("run-steer"))
		if text := <-got; text != "the prompt" {
			t.Fatalf("first message = %q, want the prompt", text)
		}
		ctx := t.Context()
		for range 2 {
			if err := b.SendMessage(ctx, "run-steer", 1, "cmd-1", "keep going"); err != nil {
				t.Fatalf("SendMessage 1: %v", err)
			}
		}
		if text := <-got; text != "keep going" {
			t.Fatalf("second message = %q", text)
		}
		if err := b.SendMessage(ctx, "run-steer", 1, "cmd-other", "keep going"); err == nil {
			t.Fatal("another command's message took ordinal 1")
		}
		if err := b.SendMessage(ctx, "run-steer", 2, "cmd-2", "end turn"); err != nil {
			t.Fatalf("SendMessage 2: %v", err)
		}
		if text := <-got; text != "end turn" {
			t.Fatalf("third message = %q", text)
		}
		synctest.Wait()
		l := layoutFor(cfg.RunsRoot, "run-steer")
		if filepath.Dir(l.messages) != l.ctl || filepath.Dir(l.inputClosed) != l.ctl {
			t.Fatalf("the inbox %s or its marker %s is outside ctl/", l.messages, l.inputClosed)
		}
		if err := b.SendMessage(ctx, "run-steer", 3, "cmd-3", "too late"); !errors.Is(err, ErrInputClosed) {
			t.Fatalf("SendMessage after the input closed = %v, want ErrInputClosed", err)
		}
		close(release)
		r := <-done
		if r.err != nil || r.result.ExitCode != 0 || r.result.EndedBy != EndedByExited {
			t.Fatalf("Launch = %+v, %v", r.result, r.err)
		}
		if len(got) != 0 {
			t.Fatalf("the agent read %q more", <-got)
		}
		if err := b.SendMessage(ctx, "run-steer", 4, "cmd-4", "after the end"); !errors.Is(err, ErrRunEnded) {
			t.Fatalf("SendMessage after the end = %v, want ErrRunEnded", err)
		}
		if err := b.SendMessage(ctx, "run-steer", 1, "cmd-1", "keep going"); err != nil {
			t.Fatalf("SendMessage 1 again after the end: %v", err)
		}
		if _, err := os.Stat(filesFor(l, 3).waiting); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("a refused message was left waiting: %v", err)
		}
	})
}

func TestSendMessageWithdrawsAMessageNobodyTakes(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		b := fakeBackend(t, cfg, &fakeLauncher{host: newFakeHost(), script: func(_ processSpec, p *fakeProcess) {
			<-release
			p.exit(0)
		}})
		done := launchInBackground(t, b, request("run-untaken"))
		synctest.Wait()
		for range 2 {
			if err := b.SendMessage(t.Context(), "run-untaken", 1, "cmd-1", "hello"); !errors.Is(err, ErrNotTaken) {
				t.Fatalf("SendMessage = %v, want ErrNotTaken", err)
			}
		}
		f := filesFor(layoutFor(cfg.RunsRoot, "run-untaken"), 1)
		if _, err := os.Stat(f.refused); err != nil {
			t.Fatalf("the withdrawn message: %v", err)
		}
		close(release)
		if r := <-done; r.err != nil {
			t.Fatalf("Launch: %v", r.err)
		}
	})
}

func TestAnEarlyResultClosesTheInputAndTheExitStatusDecides(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	synctest.Test(t, func(t *testing.T) {
		var sawEOF bool
		b := fakeBackend(t, cfg, &fakeLauncher{host: newFakeHost(), script: func(spec processSpec, p *fakeProcess) {
			in := bufio.NewReader(spec.stdin)
			_, _, _ = readFrame(in)
			_, _ = fmt.Fprintln(spec.stdout, `{"subtype":"success","is_error":false,"type":"result"}`)
			_, _, err := readFrame(in)
			sawEOF = err != nil
			p.exit(3)
		}})
		got, err := b.Launch(t.Context(), request("run-early"))
		if err != nil || got.ExitCode != 3 || got.EndedBy != EndedByExited {
			t.Fatalf("Launch = %+v, %v; want exit 3 ended by exited", got, err)
		}
		if !sawEOF {
			t.Fatal("the agent's input stayed open after its turn ended")
		}
		if _, err := os.Stat(layoutFor(cfg.RunsRoot, "run-early").inputClosed); err != nil {
			t.Fatalf("the input-closed marker: %v", err)
		}
	})
}

const (
	usageResultLine  = `{"type":"result","subtype":"success","is_error":false}`
	usageAnswerLine  = `{"type":"control_response","response":{"request_id":"usage-read","subtype":"success","response":{"subscription_type":null,"rate_limits_available":true,"rate_limits":{"seven_day":{"utilization":56.99999999999999,"resets_at":"2026-11-06T03:00:00.000Z"}}}}}`
	usageRequestLine = `{"type":"control_request","request_id":"usage-read","request":{"subtype":"get_usage"}}`
)

func TestAUsageReadingWriterAsksOnceAfterItsTurnAndKeepsItsStatus(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	synctest.Test(t, func(t *testing.T) {
		prompted, asked, late := make(chan struct{}), make(chan string, 1), make(chan struct{})
		var steered string
		var sawEOF bool
		launcher := &fakeLauncher{host: newFakeHost(), script: func(spec processSpec, p *fakeProcess) {
			in := bufio.NewReader(spec.stdin)
			_, _, _ = readFrame(in)
			close(prompted)
			_, steered, _ = readFrame(in)
			_, _ = fmt.Fprintln(spec.stdout, usageResultLine)
			line, _ := in.ReadString('\n')
			asked <- strings.TrimSuffix(line, "\n")
			<-late
			_, _ = fmt.Fprintln(spec.stdout, usageAnswerLine)
			_, err := in.ReadByte()
			sawEOF = err != nil
			p.exit(3)
		}}
		b := fakeBackend(t, cfg, launcher)
		req := request("run-usage")
		req.AskUsage = true
		done := launchInBackground(t, b, req)
		<-prompted
		if err := b.SendMessage(t.Context(), "run-usage", 1, "cmd-1", "keep going"); err != nil {
			t.Fatalf("SendMessage during the turn: %v", err)
		}
		if got := <-asked; got != usageRequestLine {
			t.Fatalf("after its turn the writer read %q, want the usage request %q", got, usageRequestLine)
		}
		if err := b.SendMessage(t.Context(), "run-usage", 2, "cmd-2", "too late"); !errors.Is(err, ErrInputClosed) {
			t.Fatalf("SendMessage while usage is asked = %v, want ErrInputClosed", err)
		}
		close(late)
		r := <-done
		if r.err != nil || r.result.ExitCode != 3 || r.result.EndedBy != EndedByExited {
			t.Fatalf("Launch = %+v, %v; want exit 3 ended by exited", r.result, r.err)
		}
		if agent := launcher.specs[1]; !slices.Contains(agent.env, usageOAuthScopes) {
			t.Fatalf("agent env = %q, want the usage scopes", agent.env)
		}
		if steered != "keep going" || !sawEOF {
			t.Fatalf("the writer read %q during its turn and EOF %t after the answer; want the message and EOF", steered, sawEOF)
		}
		transcript, err := os.ReadFile(r.result.TranscriptPath)
		if err != nil || string(transcript) != usageResultLine+"\n"+usageAnswerLine+"\n" {
			t.Fatalf("transcript = %q, %v; want the writer's own output unchanged", transcript, err)
		}
	})
}

func TestAUsageReadingWriterGetsEOFWhateverItAnswers(t *testing.T) {
	t.Parallel()
	oversized := `{"type":"control_response","response":{"request_id":"usage-read"},"pad":"` +
		strings.Repeat("x", maxUsageAnswerBytes) + `"}` + "\n"
	for _, tc := range []struct {
		name     string
		output   []string
		exits    bool
		answered bool
	}{
		{"an answer split across writes", []string{usageAnswerLine[:40], usageAnswerLine[40:] + "\n"}, false, true},
		{"a duplicate answer", []string{usageAnswerLine + "\n" + usageAnswerLine + "\n"}, false, true},
		{"another request's answer", []string{strings.Replace(usageAnswerLine, "usage-read", "usage-init", 1) + "\n"}, false, false},
		{"a malformed answer", []string{`{"type":"control_response","response":{"request_id":"usage-read"}` + "\n"}, false, false},
		{"an answer past the bound", []string{oversized}, false, false},
		{"no answer", nil, false, false},
		{"an exit without an answer", nil, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cfg := testConfig(t)
			synctest.Test(t, func(t *testing.T) {
				var waited time.Duration
				var rest []byte
				b := fakeBackend(t, cfg, &fakeLauncher{host: newFakeHost(), script: func(spec processSpec, p *fakeProcess) {
					in := bufio.NewReader(spec.stdin)
					_, _, _ = readFrame(in)
					_, _ = fmt.Fprintln(spec.stdout, usageResultLine)
					_, _ = in.ReadString('\n')
					for _, chunk := range tc.output {
						_, _ = io.WriteString(spec.stdout, chunk)
					}
					if tc.exits {
						p.exit(5)
						return
					}
					asked := time.Now()
					rest, _ = io.ReadAll(in)
					waited = time.Since(asked)
					p.exit(3)
				}})
				req := request("run-usage")
				req.AskUsage = true
				began := time.Now()
				got, err := b.Launch(t.Context(), req)
				want := map[bool]int{true: 5, false: 3}[tc.exits]
				if err != nil || got.ExitCode != want {
					t.Fatalf("Launch = %+v, %v; want exit %d", got, err, want)
				}
				if tc.exits && time.Since(began) >= usageAnswerTimeout {
					t.Fatalf("the launch waited %s for an answer after the writer exited", time.Since(began))
				}
				if !tc.exits && (len(rest) != 0 || (waited < usageAnswerTimeout) != tc.answered) {
					t.Fatalf("the writer read %q more and waited %s for EOF; want nothing more, answered %t", rest, waited, tc.answered)
				}
				transcript, err := os.ReadFile(got.TranscriptPath)
				if err != nil || string(transcript) != usageResultLine+"\n"+strings.Join(tc.output, "") {
					t.Fatalf("transcript = %.200q, %v; want the writer's own output unchanged", transcript, err)
				}
			})
		})
	}
}

func TestSendMessageRefusesARunWithoutAnInbox(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	synctest.Test(t, func(t *testing.T) {
		got, release := make(chan string, 1), make(chan struct{})
		b := fakeBackend(t, cfg, &fakeLauncher{host: newFakeHost(), script: steerScript(got, release, 0)})
		done := launchInBackground(t, b, request("run-old"))
		<-got
		if err := os.Remove(layoutFor(cfg.RunsRoot, "run-old").messages); err != nil {
			t.Fatal(err)
		}
		if err := b.SendMessage(t.Context(), "run-old", 1, "cmd-1", "hello"); !errors.Is(err, ErrNotStreamed) {
			t.Fatalf("SendMessage = %v, want ErrNotStreamed", err)
		}
		if err := b.SendMessage(t.Context(), "run-none", 1, "cmd-1", "hello"); !errors.Is(err, ErrNoRun) {
			t.Fatalf("SendMessage to no run = %v, want ErrNoRun", err)
		}
		if err := os.MkdirAll(layoutFor(cfg.RunsRoot, "run-seeding").ctl, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := b.SendMessage(t.Context(), "run-seeding", 1, "cmd-1", "hello"); !errors.Is(err, ErrNotStarted) {
			t.Fatalf("SendMessage to a seeding run = %v, want ErrNotStarted", err)
		}
		close(release)
		if r := <-done; r.err != nil || r.result.ExitCode != 0 {
			t.Fatalf("Launch = %+v, %v", r.result, r.err)
		}
	})
}

func TestTakeAndWithdrawLeaveOneWinner(t *testing.T) {
	t.Parallel()
	l := layoutFor(t.TempDir(), "run-race")
	if err := os.MkdirAll(l.messages, 0o700); err != nil {
		t.Fatal(err)
	}
	const n = 200
	for i := int64(1); i <= n; i++ {
		m := inboxMessage{Version: messageVersion, RunID: "run-race", Ordinal: i, CommandID: fmt.Sprint("cmd-", i), Text: "hello"}
		if err := writeRecord(filesFor(l, i).waiting, m); err != nil {
			t.Fatal(err)
		}
	}
	var taken []string
	var takeErr error
	withdrawn := make([]error, n+1)
	var wg sync.WaitGroup
	wg.Go(func() { taken, takeErr = takeWaiting(l, "run-race") })
	wg.Go(func() {
		for i := int64(n); i >= 1; i-- {
			withdrawn[i] = withdraw(filesFor(l, i), ErrNotTaken)
		}
	})
	wg.Wait()
	if takeErr != nil {
		t.Fatal(takeErr)
	}
	delivered := 0
	for i := int64(1); i <= n; i++ {
		f := filesFor(l, i)
		_, tErr := os.Stat(f.taken)
		_, rErr := os.Stat(f.refused)
		_, wErr := os.Stat(f.waiting)
		if (tErr == nil) == (rErr == nil) || wErr == nil {
			t.Fatalf("message %d: taken %v, refused %v, waiting %v", i, tErr, rErr, wErr)
		}
		if (withdrawn[i] == nil) != (tErr == nil) {
			t.Fatalf("message %d: withdraw = %v, but taken is %v", i, withdrawn[i], tErr == nil)
		}
		if tErr == nil {
			delivered++
		}
	}
	if delivered != len(taken) {
		t.Fatalf("%d messages read as taken, but the take returned %d", delivered, len(taken))
	}
}

func TestTheLongestMessageFitsItsRecord(t *testing.T) {
	t.Parallel()
	l := layoutFor(t.TempDir(), "run-long")
	if err := os.MkdirAll(l.messages, 0o700); err != nil {
		t.Fatal(err)
	}
	text := strings.Repeat("<", MaxMessageBytes)
	f := filesFor(l, 1)
	commandID := strings.Repeat("<", domain.MaxOperatorMessageCommandIDBytes)
	m := inboxMessage{Version: messageVersion, RunID: "run-long", Ordinal: 1, CommandID: commandID, Text: text}
	if err := writeRecord(f.waiting, m); err != nil {
		t.Fatal(err)
	}
	got, err := readMessage(f.waiting, "run-long", 1)
	if err != nil || got.Text != text {
		t.Fatalf("readMessage: %v", err)
	}
}

func TestSendMessageRefusesARunWhoseCancellationWasRequested(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	b := fakeBackend(t, cfg, &fakeLauncher{host: newFakeHost()})
	l := layoutFor(cfg.RunsRoot, "run-stopping")
	if err := os.MkdirAll(l.messages, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := writeExclusive(l.request, nil); err != nil {
		t.Fatal(err)
	}
	if err := b.RequestCancellation(t.Context(), "run-stopping"); err != nil {
		t.Fatalf("RequestCancellation: %v", err)
	}
	if err := b.SendMessage(t.Context(), "run-stopping", 1, "cmd-1", "hello"); !errors.Is(err, ErrRunEnded) {
		t.Fatalf("SendMessage to a run being canceled = %v, want ErrRunEnded", err)
	}
	if _, err := os.Lstat(filesFor(l, 1).waiting); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a refused message was left waiting: %v", err)
	}
}

func TestSendMessageLeavesItsMessageWaitingWhenCanceled(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		b := fakeBackend(t, cfg, &fakeLauncher{host: newFakeHost(), script: func(_ processSpec, p *fakeProcess) {
			<-release
			p.exit(0)
		}})
		done := launchInBackground(t, b, request("run-waiting"))
		synctest.Wait()
		ctx, cancel := context.WithCancel(t.Context())
		go func() {
			time.Sleep(time.Second)
			cancel()
		}()
		if err := b.SendMessage(ctx, "run-waiting", 1, "cmd-1", "hello"); !errors.Is(err, context.Canceled) {
			t.Fatalf("SendMessage = %v, want context.Canceled", err)
		}
		f := filesFor(layoutFor(cfg.RunsRoot, "run-waiting"), 1)
		if _, err := os.Stat(f.waiting); err != nil {
			t.Fatalf("the canceled offer's message isn't waiting: %v", err)
		}
		close(release)
		if r := <-done; r.err != nil {
			t.Fatalf("Launch: %v", r.err)
		}
	})
}

func TestSendMessageRefusesTextThatIsNotOneToMaxBytesOfUTF8(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	synctest.Test(t, func(t *testing.T) {
		b := fakeBackend(t, cfg, &fakeLauncher{host: newFakeHost()})
		l := layoutFor(cfg.RunsRoot, "run-text")
		if err := os.MkdirAll(l.messages, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := writeExclusive(l.request, nil); err != nil {
			t.Fatal(err)
		}
		for name, text := range map[string]string{
			"empty":     "",
			"too long":  strings.Repeat("a", MaxMessageBytes+1),
			"not UTF-8": "caf\xe9",
		} {
			if err := b.SendMessage(t.Context(), "run-text", 1, "cmd-1", text); err == nil {
				t.Errorf("SendMessage of %s text succeeded", name)
			}
		}
		if entries, err := os.ReadDir(l.messages); err != nil || len(entries) != 0 {
			t.Fatalf("refused text reached the inbox: %v, %v", entries, err)
		}
	})
}

func TestReadMessageRefusesAnotherRunsOrOrdinalsMessage(t *testing.T) {
	t.Parallel()
	l := layoutFor(t.TempDir(), "run-a")
	if err := os.MkdirAll(l.messages, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filesFor(l, 1).waiting
	if err := writeRecord(path, inboxMessage{Version: messageVersion, RunID: "run-a", Ordinal: 1, CommandID: "cmd-1", Text: "hello"}); err != nil {
		t.Fatal(err)
	}
	if m, err := readMessage(path, "run-a", 1); err != nil || m.Text != "hello" {
		t.Fatalf("readMessage of its own message = %+v, %v", m, err)
	}
	for _, tc := range []struct {
		runID   string
		ordinal int64
	}{{"run-b", 1}, {"run-a", 2}} {
		if _, err := readMessage(path, tc.runID, tc.ordinal); err == nil {
			t.Errorf("readMessage read run-a's message 1 as %s's message %d", tc.runID, tc.ordinal)
		}
	}
}

func TestTakeWaitingTakesMessagesInOrdinalOrder(t *testing.T) {
	t.Parallel()
	l := layoutFor(t.TempDir(), "run-order")
	if err := os.MkdirAll(l.messages, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, ordinal := range []int64{10, 2, 1} {
		m := inboxMessage{Version: messageVersion, RunID: "run-order", Ordinal: ordinal, CommandID: fmt.Sprint("cmd-", ordinal), Text: fmt.Sprint(ordinal)}
		if err := writeRecord(filesFor(l, ordinal).waiting, m); err != nil {
			t.Fatal(err)
		}
	}
	texts, err := takeWaiting(l, "run-order")
	if err != nil || !slices.Equal(texts, []string{"1", "2", "10"}) {
		t.Fatalf("takeWaiting = %q, %v; want ordinals 1, 2, 10 in order", texts, err)
	}
}
