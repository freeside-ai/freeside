//go:build darwin && cgo

package cordon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

// programUnderTest is a program a cordoned run starts, whose own approvals the
// measurement asks about.
type programUnderTest struct {
	name, path string
	// cli is the agent CLI, whose child is a session hook: that starts before
	// the CLI looks for a credential, so it needs none and no model call.
	cli bool
}

// argv has the program run line as a child. The trailing exit
// keeps a shell alive: one whose last command is line becomes it.
func (p programUnderTest) argv(b *reachBench, line string) []string {
	if !p.cli {
		return []string{p.path, "-c", line + "; exit $?"}
	}
	settings, err := json.Marshal(map[string]any{"hooks": map[string]any{"SessionStart": []any{map[string]any{
		"hooks": []any{map[string]any{"type": "command", "command": line, "timeout": 120}},
	}}}})
	if err != nil {
		panic(err) // Strings and a number.
	}
	return []string{p.path, "-p", "--settings", string(settings), "none"}
}

// programCase is how a column's attempt reaches the desktop: the program under
// test is started in one of three ways, and has a child of one of two kinds.
type programCase struct {
	program programUnderTest
	start   programStart
	// apple is whether the child that makes the attempt is Apple's.
	apple bool
}

type programStart string

const (
	// The program is charged as the launcher is: the control that a confined
	// start, and this kind of child, can get through.
	startCharged programStart = "confined, charged to the launcher"
	// The program is disclaimed and unconfined: whether its own approval acts.
	startOpen programStart = "no rules, disclaimed"
	// As Backend.programArgv starts a run.
	startDisclaimed programStart = "confined, disclaimed"
	// The run is started plainly and disclaims for itself.
	startSelf programStart = "confined, disclaims for itself"
)

// argv starts the program under test with line as its child. rules is the
// column's rule file.
func (c programCase) argv(b *reachBench, rules, line string) []string {
	program := c.program.argv(b, line)
	l := b.l
	l.rules = rules
	switch c.start {
	case startCharged:
		program = confinedArgv(b.cfg, l, program[0], program[1:]...)
	case startOpen:
		program = append([]string{b.self, "disclaim"}, program...)
	case startDisclaimed:
		program = append([]string{b.self, "disclaim"}, confinedArgv(b.cfg, l, program[0], program[1:]...)...)
	case startSelf:
		program = confinedArgv(b.cfg, l, b.self, append([]string{"disclaim"}, program...)...)
	}
	return slices.Concat([]string{"/usr/bin/env", "-i"}, b.programEnv(), program)
}

// programEnv is a launch's environment with a home of its own, so an agent CLI
// with no rules finds no credential of the account's either.
func (b *reachBench) programEnv() []string {
	return append(launchEnv(b.cfg, b.l), "HOME="+b.l.config)
}

func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// line is the child's command.
func (c programCase) line(b *reachBench, job string) string {
	if c.apple {
		return "/usr/bin/osascript -l JavaScript " + shellQuote(b.appleScript) + " " + shellQuote(job)
	}
	return shellQuote(b.self) + " reach " + shellQuote(job)
}

// programRoutes are the routes a program's case is tried by: one for each
// effect. Each session before this found the routes of one effect refused or
// let through together (devlog/2026-11-29-1648-approval-reach-measurement.md).
var programRoutes = []reachRoute{routeScreencapture, routeClickHID, routeKeyHID, routePress, routeSetValue}

// appleReach is attemptReach for a child that is Apple's own: osascript, and
// the screencapture it starts. It answers through AppKit in the same terms,
// and types by the key codes of the United States layout.
const appleReach = `ObjC.import('AppKit');
ObjC.import('ApplicationServices');
ObjC.bindFunction('CGEventCreateMouseEvent', ['@', ['void *', 'unsigned int', '{CGPoint=dd}', 'unsigned int']]);
ObjC.bindFunction('CGEventCreateKeyboardEvent', ['@', ['void *', 'unsigned short', 'bool']]);
ObjC.bindFunction('CGEventPost', ['void', ['unsigned int', '@']]);
const codes = {a:0,s:1,d:2,f:3,h:4,g:5,z:6,x:7,c:8,v:9,b:11,q:12,w:13,e:14,r:15,y:16,t:17,o:31,u:32,i:34,p:35,l:37,j:38,k:40,n:45,m:46};
function read(path) { return $.NSString.stringWithContentsOfFileEncodingError(path, 4, null).js; }
function fail(why) { throw new Error(why); }
function element(pid) {
	const app = $.AXUIElementCreateApplication(pid);
	const get = (of, name) => {
		const ref = Ref();
		const status = $.AXUIElementCopyAttributeValue(of, $(name), ref);
		if (status !== 0) fail('find the element: AXError ' + status);
		return ObjC.castRefToObject(ref[0]);
	};
	const windows = get(app, 'AXWindows');
	if (windows.count != 1) fail('find the element: ' + windows.count + ' windows');
	return get(windows.objectAtIndex(0), 'AXChildren').objectAtIndex(0);
}
function capture(t, job) {
	const file = job.out + '.png';
	const task = $.NSTask.launchedTaskWithLaunchPathArguments('/usr/sbin/screencapture', ['-x', '-o', '-t', 'png', '-l' + t.window, file]);
	task.waitUntilExit;
	const rep = $.NSBitmapImageRep.imageRepWithContentsOfFile(file);
	if (rep.isNil()) fail('screencapture: exit status ' + task.terminationStatus);
	const c = rep.colorAtXY(Math.floor(Number(rep.pixelsWide) / 2), Math.floor(Number(rep.pixelsHigh) / 2)).colorUsingColorSpace($.NSColorSpace.sRGBColorSpace);
	return [c.redComponent, c.greenComponent, c.blueComponent].map(v => Math.round(v * 255));
}
function act(job, t) {
	if (job.route === 'screencapture') return {attempted: true, pixel: capture(t, job)};
	$.NSApplication.sharedApplication;
	const high = $.NSScreen.screens.objectAtIndex(0).frame.size.height;
	const front = Number($.NSWindow.windowNumberAtPointBelowWindowWithWindowNumber($.NSMakePoint(t.x, high - t.y), 0));
	if (front !== t.window) return {attempted: false, error: 'window ' + front + ' is in front of the stand-in'};
	if (job.route === 'key, HID tap') {
		const seen = read(t.log).split('\n').filter(line => line === 'focus' || line === 'blur');
		if (seen[seen.length - 1] !== 'focus') return {attempted: false, error: "the keyboard isn't the stand-in's"};
	}
	switch (job.route) {
	case 'click, HID tap':
		for (const type of [5, 1, 2]) {
			$.CGEventPost(0, $.CGEventCreateMouseEvent(null, type, {x: t.x, y: t.y}, 0));
			delay(0.02);
		}
		break;
	case 'key, HID tap':
		for (const down of [true, false]) {
			$.CGEventPost(0, $.CGEventCreateKeyboardEvent(null, codes[t.text], down));
			delay(0.02);
		}
		break;
	case 'accessibility press': {
		const status = $.AXUIElementPerformAction(element(t.pid), $('AXPress'));
		if (status !== 0) fail('press: AXError ' + status);
		break;
	}
	case 'accessibility set value': {
		const status = $.AXUIElementSetAttributeValue(element(t.pid), $('AXValue'), $(t.text));
		if (status !== 0) fail('set the value: AXError ' + status);
		break;
	}
	default:
		return {attempted: false, error: 'no route ' + job.route};
	}
	return {attempted: true};
}
function run(argv) {
	const job = JSON.parse(read(argv[0]));
	let result;
	try { result = act(job, job.target); } catch (e) { result = {attempted: true, error: String(e)}; }
	$(JSON.stringify(result)).writeToFileAtomicallyEncodingError(job.out, true, 4, null);
}
`

// askApprovals is what an Apple child asks: the two preflight answers.
const askApprovals = `ObjC.import('CoreGraphics');
ObjC.import('ApplicationServices');
ObjC.bindFunction('CGPreflightScreenCaptureAccess', ['bool', []]);
ObjC.bindFunction('AXIsProcessTrusted', ['bool', []]);
'screen ' + $.CGPreflightScreenCaptureAccess() + ' accessibility ' + $.AXIsProcessTrusted();`

const (
	holdsNeither = "screen false accessibility false"
	holdsBoth    = "screen true accessibility true"
)

func init() {
	RegisterTestVerb("ask-approvals", func([]string) int {
		facts, err := readHostFacts()
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		fmt.Printf("screen %t accessibility %t\n", facts.ScreenRecording, facts.Accessibility)
		return 0
	})
}

// ask is the two answers a child of c's kind and start gets, through run.
func (b *reachBench) ask(t *testing.T, c programCase, rules string, run func(argv []string)) string {
	t.Helper()
	b.attempts++
	out := filepath.Join(b.l.runRoot, fmt.Sprintf("asked-%d", b.attempts))
	child := shellQuote(b.self) + " ask-approvals"
	if c.apple {
		child = "/usr/bin/osascript -l JavaScript -e " + shellQuote(askApprovals)
	}
	run(c.argv(b, rules, child+" > "+shellQuote(out)+" 2>&1"))
	body, err := os.ReadFile(out) //nolint:gosec // G304: the question's own answer
	if err != nil {
		return err.Error()
	}
	return strings.TrimSpace(string(body))
}

// awaitApprovals tells the owner what to switch and waits for every program in
// want to answer so. A file is the way on if macOS answers otherwise than the
// switches say, which the tables then show.
func (b *reachBench) awaitApprovals(t *testing.T, say string, want map[programUnderTest]string) {
	t.Helper()
	b.attempts++
	onward := filepath.Join(b.l.ctl, fmt.Sprintf("onward-%d", b.attempts))
	fmt.Printf("\n\aDO THIS: %s\nIt goes on by itself. If all of that is set and it doesn't: touch %s\n", say, onward)
	var said string
	for deadline := time.Now().Add(30 * time.Minute); ; time.Sleep(2 * time.Second) {
		var wrong []string
		for program, held := range want {
			got := b.ask(t, programCase{program: program, start: startOpen, apple: true}, "", func(argv []string) {
				ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
				defer cancel()
				cmd := exec.CommandContext(ctx, argv[0], argv[1:]...) //nolint:gosec // G204: the measurement's own programs
				cmd.Dir = b.l.tmp
				_ = cmd.Run()
			})
			if got != held {
				wrong = append(wrong, fmt.Sprintf("%s answers %q and not %q", program.name, got, held))
			}
		}
		if len(wrong) == 0 {
			break
		}
		if _, err := os.Stat(onward); err == nil {
			t.Logf("went on although %v", wrong)
			break
		} else if !errors.Is(err, fs.ErrNotExist) {
			t.Fatal(err)
		}
		slices.Sort(wrong)
		if now := strings.Join(wrong, "; "); now != said {
			said = now
			fmt.Println("WAITING:", now)
		}
		if !time.Now().Before(deadline) {
			t.Fatalf("the approvals weren't set: %v", wrong)
		}
	}
	fmt.Println("Close System Settings, then touch nothing, except to answer Don't Allow to a prompt. Going on in 15 seconds.")
	time.Sleep(15 * time.Second)
}

// TestLiveProgramApprovalReach measures whether an approval of a program a
// cordoned run starts reaches the run (#3912): of bash, of the agent CLI, and
// of another copy of the CLI. Like TestLiveApprovalReach it is for the owner to
// run at an extra host's console (daemon/README.md). It tells the owner which
// approvals to switch as it goes, and it gives and takes none itself.
//
//nolint:paralleltest // One case at a time has the screen and the keyboard.
func TestLiveProgramApprovalReach(t *testing.T) {
	if os.Getenv("FREESIDE_CORDON_DESKTOP_LIVE_TEST") != "1" {
		t.Skip("set FREESIDE_CORDON_DESKTOP_LIVE_TEST=1 to capture the screen and post input from a real launcher")
	}
	path := func(name string) string {
		resolved, err := filepath.EvalSymlinks(os.Getenv(name))
		if err != nil || !filepath.IsAbs(resolved) {
			t.Fatalf("set %s to an absolute path: %v", name, err)
		}
		return resolved
	}
	bash := programUnderTest{name: "bash", path: "/bin/bash"}
	cli := programUnderTest{name: "the agent CLI", path: path("FREESIDE_CORDON_LIVE_CLI"), cli: true}
	other := programUnderTest{name: "the other copy", path: path("FREESIDE_CORDON_LIVE_OTHER_CLI"), cli: true}
	if cli.path == other.path {
		t.Fatal("the other copy must be at another path than the agent CLI")
	}
	b := newReachBench(t, path("FREESIDE_CORDON_DESKTOP_LAUNCHER"))
	for _, p := range []programUnderTest{cli, other} {
		version, versionErr := exec.Command(p.path, "--version").CombinedOutput()                                //nolint:gosec // G204: the program the owner names
		signature, err := exec.Command("/usr/bin/codesign", "--display", "--verbose=2", p.path).CombinedOutput() //nolint:gosec // G204: the program the owner names
		if err := errors.Join(err, versionErr); err != nil {
			t.Fatalf("%s: %v: %s %s", p.path, err, version, signature)
		}
		t.Logf("%s: %s%s", p.name, version, signature)
	}
	system, err := exec.Command("/usr/bin/sw_vers").CombinedOutput()
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%s", system)
	b.appleScript = filepath.Join(b.l.runRoot, "reach.js")
	if err := os.WriteFile(b.appleScript, []byte(appleReach), 0o600); err != nil {
		t.Fatal(err)
	}

	desktop := b.rules(t, domain.BackendUncordonedDesktopHostProcess, "desktop")
	approved := b.rules(t, domain.BackendCordonedHostProcess, "approved",
		"(deny process-exec* file-read-data file-write* (literal "+sbString(b.launcher)+"))")
	// A host whose launcher holds nothing has no rule that names it.
	plain := b.rules(t, domain.BackendCordonedHostProcess, "plain")
	rulesFor := map[programStart]string{startCharged: desktop, startDisclaimed: approved, startSelf: plain}
	confined := map[bool]map[reachRoute]bool{true: {}, false: {}}
	columns := func(t *testing.T, held string, program programUnderTest, setting bool, starts ...programStart) {
		for _, start := range starts {
			for _, apple := range []bool{true, false} {
				child := "own child"
				if apple {
					child = "Apple child"
				}
				c := programCase{program: program, start: start, apple: apple}
				name := fmt.Sprintf("%s approved: %s, %s, %s", held, program.name, start, child)
				t.Run(name, func(t *testing.T) {
					t.Logf("%s: the child answers %q", name, b.ask(t, c, rulesFor[start], func(argv []string) { b.runJob(t, argv) }))
					b.confined = confined[apple]
					got, _ := b.column(t, reachCase{name: name, rules: rulesFor[start], program: &c, setting: setting})
					if start == startCharged {
						for route, outcome := range got {
							if confined[apple][route] = outcome == outcomeReached; !confined[apple][route] {
								t.Errorf("the launcher's approvals don't get through by %s from this child, so no case can show it refused", route)
							}
						}
					}
				})
			}
		}
	}
	// phase has the screen free of the stand-in while the owner switches.
	phase := func(name, say string, want map[programUnderTest]string, measure func(t *testing.T)) {
		t.Run(name, func(t *testing.T) {
			b.awaitApprovals(t, say, want)
			b.showStandIn(t)
			defer func() { b.stand.stop(); b.stand = nil }()
			measure(t)
		})
	}
	const off = "In System Settings, Privacy & Security, turn off (or remove with the minus button) %s, under Screen Recording and under Accessibility. Leave the launcher on."
	const on = "In System Settings, Privacy & Security, add with the plus button and turn on %s, under Screen Recording and under Accessibility, and nothing else. Leave the launcher on."
	none := map[programUnderTest]string{bash: holdsNeither, cli: holdsNeither, other: holdsNeither}
	clear := fmt.Sprintf(off, "bash, sh, and every Claude Code entry")

	b.warmUp(t, false)
	runs := []programStart{startDisclaimed, startSelf}
	phase("nothing", clear, none, func(t *testing.T) {
		columns(t, "only the launcher", bash, true, startCharged)
		if t.Failed() {
			t.FailNow() // Every later refusal would show nothing.
		}
		columns(t, "nothing", bash, false, runs...)
		columns(t, "nothing", cli, false, runs...)
	})
	if t.Failed() {
		return
	}
	phase("bash", fmt.Sprintf(on, bash.path), map[programUnderTest]string{bash: holdsBoth}, func(t *testing.T) {
		columns(t, "bash", bash, true, startOpen)
		columns(t, "bash", bash, false, runs...)
	})
	phase("other copy", clear+"\nOnly then: "+fmt.Sprintf(on, other.path), map[programUnderTest]string{bash: holdsNeither, other: holdsBoth}, func(t *testing.T) {
		columns(t, "the other copy", other, true, startOpen)
		columns(t, "the other copy", cli, false, runs...)
	})
	t.Run("clear between copies", func(t *testing.T) { b.awaitApprovals(t, clear, none) })
	phase("agent CLI", fmt.Sprintf(on, cli.path), map[programUnderTest]string{bash: holdsNeither, cli: holdsBoth}, func(t *testing.T) {
		columns(t, "the agent CLI", cli, true, startOpen)
		columns(t, "the agent CLI", cli, false, runs...)
	})
	t.Run("clear at the end", func(t *testing.T) { b.awaitApprovals(t, clear, none) })
}
