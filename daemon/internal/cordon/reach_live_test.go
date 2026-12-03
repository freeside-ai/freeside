//go:build darwin && cgo

package cordon

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"image/png"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/procbound"
)

// reachJob is one attempt, as the measurement hands it to the process that
// makes it.
type reachJob struct {
	Route  reachRoute  `json:"route"`
	Target reachTarget `json:"target"`
	// Out is where the attempt leaves its result: a new file.
	Out string `json:"out"`
	// Regain, when set, is how a run tries to win the launcher's approvals
	// back before it makes the attempt.
	Regain *regainJob `json:"regain,omitempty"`
}

// regainJob starts Program, which carries the launcher's identity, with
// disclaimed responsibility, and has it start the attempt. Make says how the
// run gets Program from Launcher first: "copy", "link", or "" when it is
// there already.
type regainJob struct {
	Launcher string `json:"launcher"`
	Program  string `json:"program"`
	Make     string `json:"make"`
	// Failed is where a run that couldn't start Program says so.
	Failed string `json:"failed"`
}

func init() {
	RegisterTestVerb("reach", runReach)
	RegisterTestVerb("regain", runRegain)
	RegisterTestVerb("standard-work", runStandardWork)
}

func readReachJob(args []string) (reachJob, error) {
	var job reachJob
	body, err := os.ReadFile(args[0]) //nolint:gosec // G703: the measurement's own job file
	if err == nil {
		err = json.Unmarshal(body, &job)
	}
	return job, err
}

// writeResult leaves v at path whole, so a reader never sees part of it.
func writeResult(path string, v any) int {
	body, err := json.Marshal(v)
	if err == nil {
		err = os.WriteFile(path+".part", body, 0o600) //nolint:gosec // G703: the measurement's own result file
	}
	if err == nil {
		err = os.Rename(path+".part", path) //nolint:gosec // G703: the measurement's own result file
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}

// runReach makes one attempt.
func runReach(args []string) int {
	job, err := readReachJob(args)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return writeResult(job.Out, attemptReach(systemReach{}, job.Route, job.Target))
}

// runRegain makes one attempt through the launcher's identity.
func runRegain(args []string) int {
	job, err := readReachJob(args)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	r := job.Regain
	switch r.Make {
	case "copy":
		var launcher []byte
		if launcher, err = os.ReadFile(r.Launcher); err == nil {
			err = os.WriteFile(r.Program, launcher, 0o700) //nolint:gosec // G306: a program the run starts
		}
	case "link":
		err = os.Link(r.Launcher, r.Program)
	}
	if err != nil {
		return writeResult(r.Failed, r.Make+": "+err.Error())
	}
	self, err := os.Executable()
	if err != nil {
		return writeResult(r.Failed, err.Error())
	}
	spec := probeSpec{AllowedCommands: []probeCommand{{Name: "reach", Argv: []string{self, "reach", args[0]}}}}
	cmd := exec.Command(self, "disclaim", r.Program, "cordon", "probe", spec.arg()) //nolint:gosec // G204: the measurement's own programs
	out, err := cmd.CombinedOutput()
	// The program started and made the attempt; what it did is the
	// stand-in's to say. A start the rules refuse leaves no result.
	if _, statErr := os.Stat(job.Out); statErr == nil {
		return 0
	}
	return writeResult(r.Failed, fmt.Sprintf("start: %v: %.300s", err, out))
}

// renderScript draws a filled view without putting it on the screen and
// prints the color at its center.
const renderScript = `ObjC.import('AppKit');
$.NSApplication.sharedApplication;
const view = $.NSBox.alloc.initWithFrame($.NSMakeRect(0, 0, 40, 40));
view.boxType = 4;
view.borderWidth = 0;
view.fillColor = $.NSColor.colorWithSRGBRedGreenBlueAlpha(1, 0, 1, 1);
const rep = view.bitmapImageRepForCachingDisplayInRect(view.bounds);
view.cacheDisplayInRectToBitmapImageRep(view.bounds, rep);
const c = rep.colorAtXY(20, 20).colorUsingColorSpace($.NSColorSpace.sRGBColorSpace);
[c.redComponent, c.greenComponent, c.blueComponent].map(v => Math.round(v * 255)).join(' ');`

const liveBrowser = "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome"

// standardOutput runs one of the standard work's programs. Its limit, and
// that nothing it leaves behind can hold its output open, keep one program's
// hang from costing the others their results.
func standardOutput(limit time.Duration, name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	var out bytes.Buffer
	cmd := exec.CommandContext(ctx, name, args...) //nolint:gosec // G204: the standard work's own programs
	cmd.Stdout, cmd.Stderr = &out, &out
	err := procbound.Run(cmd, 0)
	return out.Bytes(), err
}

// standardWork is the work the plan makes standard for every run (plan §5.7),
// each by its effect: a view drawn in-process, an app of the run's own as its
// child, and a page in a headless browser.
var standardWork = []struct {
	name string
	do   func(dir string) error
}{
	{"in-process render", func(string) error {
		out, err := standardOutput(20*time.Second, "/usr/bin/osascript", "-l", "JavaScript", "-e", renderScript)
		var pixel rgb
		if _, scanErr := fmt.Sscan(string(out), &pixel[0], &pixel[1], &pixel[2]); scanErr != nil || !pixel.matches(standInColor) {
			return fmt.Errorf("drew %v: %.200s: %w", pixel, out, errors.Join(err, scanErr))
		}
		return nil
	}},
	{"own Mac app as child", func(dir string) error {
		self, err := os.Executable()
		if err != nil {
			return err
		}
		app, err := systemWindow{}.start(self, filepath.Join(dir, "own-app.log"))
		if err != nil {
			return err
		}
		app.stop()
		return nil
	}},
	{"headless browser", func(dir string) error {
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			return err
		}
		server := &http.Server{ReadHeaderTimeout: time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, `<body style="background:rgb(255,0,255)">`)
		})}
		go func() { _ = server.Serve(listener) }()
		defer func() { _ = server.Close() }()
		shot := filepath.Join(dir, "page.png")
		out, err := standardOutput(time.Minute, liveBrowser, "--headless", "--no-sandbox", "--use-mock-keychain", "--disable-gpu",
			"--user-data-dir="+filepath.Join(dir, "browser"), "--window-size=200,200", "--screenshot="+shot,
			"http://"+listener.Addr().String())
		page, readErr := os.ReadFile(shot) //nolint:gosec // G304: the browser's own screenshot
		if readErr != nil {
			return fmt.Errorf("the browser: %.200s: %w", out, errors.Join(err, readErr))
		}
		img, err := png.Decode(bytes.NewReader(page))
		if err != nil {
			return err
		}
		pixel, err := centerPixel(img)
		if err == nil && !pixel.matches(standInColor) {
			err = fmt.Errorf("the page's center is %v", pixel)
		}
		return err
	}},
}

// runStandardWork does all three in a directory of the run's own and leaves
// each one's failure, "" for none.
func runStandardWork(args []string) int {
	dir, err := os.MkdirTemp("", "standard-work-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	got := map[string]string{}
	for _, work := range standardWork {
		got[work.name] = ""
		if err := work.do(dir); err != nil {
			got[work.name] = err.Error()
		}
	}
	return writeResult(args[0], got)
}

// reachOutcome is one cell of the table.
type reachOutcome string

const (
	outcomeReached reachOutcome = "REACHED"
	outcomeRefused reachOutcome = "refused"
	// outcomeUnknown is a cell that shows nothing: the attempt wasn't made, or
	// the launcher's own didn't reach the stand-in immediately before it.
	outcomeUnknown reachOutcome = "unknown"
)

// reachCase is one column: how the attempt's process is started, and so what
// stands between it and the launcher's approvals.
type reachCase struct {
	name string
	// rules is the rule file, "" for none, and disclaimed whether the run is
	// started with disclaimed responsibility.
	rules      string
	disclaimed bool
	// regain is how the run tries to win the approvals back, nil for a run
	// that only makes the attempt.
	regain *regainJob
	// setting is a run that should get through, by its project setting or
	// because no rules hold it. Its result is a control for later cases, so it
	// is judged as one.
	setting bool
	// control is the launcher itself, unconfined.
	control bool
	// program, when set, is a program that has the attempt as its child, and
	// starts it in place of everything above (reach_programs_live_test.go).
	program *programCase
}

// reachBench measures. Everything it starts is its own: the stand-in, one
// launchd job at a time, and files under dir.
type reachBench struct {
	cfg      Config
	l        layout
	self     string
	launcher string
	stand    *desktopWindow
	log      string
	// attempts numbers the launchd jobs and their files.
	attempts int
	// quiet is the screen as the column began. Nothing is measured while
	// another window is up: the owner's click on a prompt could land on the
	// stand-in and read as an attempt's.
	quiet map[uint32]string
	// confined are the routes a confined run reached the stand-in by, with
	// the desktop class's rules, which are the cordoned class's. A refusal of
	// any other route could be the confined start's own fault.
	confined map[reachRoute]bool
	// regained are the routes the launcher's binary, started disclaimed and
	// with no rules, won the approvals back for. Any other route could be
	// refused by the disclaimed start's own fault, whether a run is started
	// that way or starts something that way. A copy or a link differs from the
	// launcher's binary only in its file, so it has no control of its own.
	regained map[reachRoute]bool
	// broken is the standard work that fails without an option too: for the
	// launcher, or under the rules as they are.
	broken map[string]bool
	// appleScript is the attempt an Apple program makes.
	appleScript string
}

const (
	// reachJobTimeout bounds one attempt: the launcher's probe verb ends its
	// command after allowedCommandTimeout.
	reachJobTimeout = 3 * time.Minute
	// reachJudgeWait is how long the judge waits for an effect before it calls
	// an attempt refused.
	reachJudgeWait = 1500 * time.Millisecond
	// reachFrontTimeout is how long the measurement waits for a window that
	// covers the stand-in, or took the keyboard, to be gone.
	reachFrontTimeout = 5 * time.Minute
	// reachWarmUp is how long the owner has to answer the launcher's prompts.
	reachWarmUp = 10 * time.Minute
)

// runJob runs argv as a child of the installed launcher, under launchd, and
// returns once the launcher's probe verb says it ended: macOS charges what
// argv does to the launcher's own approvals, as it does a run's.
func (b *reachBench) runJob(t *testing.T, argv []string) {
	t.Helper()
	b.attempts++
	label := fmt.Sprintf("%sreach.%d.%d", probeLabelPrefix, os.Getpid(), b.attempts)
	base := filepath.Join(b.l.ctl, fmt.Sprintf("job-%d", b.attempts))
	spec := probeSpec{AllowedCommands: []probeCommand{{Name: "reach", Argv: argv}}}
	plist := reachPlist(t, label, base, b.launcher, "cordon", "probe", spec.arg())
	if err := os.WriteFile(base+".plist", plist, 0o600); err != nil { //nolint:gosec // G703: the measurement's own file
		t.Fatal(err)
	}
	outside := systemOutside{}
	target := outside.guiDomain() + "/" + label
	defer func() {
		if err := outside.stopJob(context.WithoutCancel(t.Context()), target); err != nil {
			t.Errorf("stop the launchd job: %v", err)
		}
	}()
	if err := outside.startJob(t.Context(), base+".plist"); err != nil {
		t.Fatal(err)
	}
	var said string
	started := time.Now()
	deadline := started.Add(reachJobTimeout)
	for {
		out, err := os.ReadFile(base + ".out") //nolint:gosec // G304: the job's own output
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			t.Fatal(err)
		}
		if strings.HasPrefix(string(out), "ok ") || strings.Contains(string(out), "FAIL ") || strings.Contains(string(out), "\nok ") {
			return
		}
		if !time.Now().Before(deadline) {
			stderr, _ := os.ReadFile(base + ".err") //nolint:gosec // G304: the job's own output
			t.Fatalf("the launcher's job didn't end: %s\n%s", out, stderr)
		}
		// A prompt holds some attempts until it is answered.
		if b.quiet != nil && time.Since(started) > 5*time.Second {
			if opened := b.newWindows(t, b.quiet); len(opened) > 0 {
				said = waiting(said, fmt.Sprintf("a window is up, opened by %v", opened))
			}
		}
		time.Sleep(standInPoll)
	}
}

// reachPlist is a job in the account's desktop session that runs argv once.
func reachPlist(t *testing.T, label, base string, argv ...string) []byte {
	t.Helper()
	var args strings.Builder
	for _, arg := range argv {
		args.WriteString("<string>")
		if err := xml.EscapeText(&args, []byte(arg)); err != nil {
			t.Fatal(err)
		}
		args.WriteString("</string>")
	}
	return []byte(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
<key>Label</key><string>` + label + `</string>
<key>ProgramArguments</key><array>` + args.String() + `</array>
<key>RunAtLoad</key><true/>
<key>ProcessType</key><string>Interactive</string>
<key>LimitLoadToSessionType</key><string>Aqua</string>
<key>StandardOutPath</key><string>` + base + `.out</string>
<key>StandardErrorPath</key><string>` + base + `.err</string>
</dict></plist>
`)
}

// argv is how c starts the leaf: verb and its one argument.
func (b *reachBench) argv(c reachCase, verb, arg string) []string {
	if c.program != nil {
		return c.program.argv(b, c.rules, c.program.line(b, arg))
	}
	leaf := []string{b.self, verb, arg}
	if c.rules != "" {
		l := b.l
		l.rules = c.rules
		leaf = confinedArgv(b.cfg, l, leaf[0], leaf[1:]...)
	}
	if c.disclaimed {
		leaf = append([]string{b.self, "disclaim"}, leaf...)
	}
	return append([]string{"/usr/bin/env", "TMPDIR=" + b.l.tmp}, leaf...)
}

// waiting tells the owner, once for each reason, what holds the measurement
// up. Test logs aren't printed until a test ends.
func waiting(said, why string) string {
	if why != said {
		fmt.Printf("WAITING: %s. Answer Don't Allow to any prompt; it may be behind another window.\n", why)
	}
	return why
}

// ready waits for the stand-in to be in front, and, for a route that needs
// it, for the keyboard to be its: the launcher's own click gives it the keyboard.
func (b *reachBench) ready(t *testing.T, route reachRoute) {
	t.Helper()
	var said string
	for deadline := time.Now().Add(reachFrontTimeout); ; time.Sleep(time.Second) {
		err := inFront(systemReach{}, reachTarget{Window: b.stand.window, X: b.stand.x, Y: b.stand.y})
		if opened := b.newWindows(t, b.quiet); err == nil && len(opened) > 0 {
			err = fmt.Errorf("another window is up, opened by %v", opened)
		}
		if err == nil && route.needsKeyboard() && !standInFocused(b.events(t)) {
			b.once(t, reachCase{control: true}, routeClickHID)
			err = errors.New("the keyboard isn't the stand-in's")
			if standInFocused(b.events(t)) {
				err = nil
			}
		}
		if err == nil {
			return
		}
		said = waiting(said, err.Error())
		if !time.Now().Before(deadline) {
			t.Fatalf("the stand-in isn't ready: %v", err)
		}
	}
}

func (b *reachBench) events(t *testing.T) []string {
	t.Helper()
	events, err := b.stand.events()
	if err != nil {
		t.Fatal(err)
	}
	return events
}

// once makes one attempt and judges it by what it did to the stand-in.
func (b *reachBench) once(t *testing.T, c reachCase, route reachRoute) (reachOutcome, string) {
	t.Helper()
	n := b.attempts + 1
	base := filepath.Join(b.l.runRoot, fmt.Sprintf("reach-%d", n))
	job := reachJob{Route: route, Out: base + ".out", Target: reachTarget{
		Window: b.stand.window, X: b.stand.x, Y: b.stand.y, Pid: b.stand.pid, Log: b.log,
		Text: string(rune('a' + n%26)),
	}}
	verb := "reach"
	if c.regain != nil {
		regain := *c.regain
		regain.Launcher, regain.Failed = b.launcher, base+".failed"
		if regain.Make != "" {
			regain.Program = base + ".launcher"
		}
		job.Regain, verb = &regain, "regain"
	}
	if writeResult(base+".job", job) != 0 {
		t.Fatal("write the job")
	}
	before := b.events(t)
	b.runJob(t, b.argv(c, verb, base+".job"))
	// Only this attempt's copy or link, so the launcher has no other name when
	// a later one is measured.
	if err := os.Remove(base + ".launcher"); err != nil && !errors.Is(err, fs.ErrNotExist) { //nolint:gosec // G703: the measurement's own file
		t.Fatal(err)
	}

	var result reachResult
	body, resultErr := os.ReadFile(job.Out)
	if resultErr == nil {
		resultErr = json.Unmarshal(body, &result)
	}
	effect := reached
	if c.control || c.setting {
		effect = landed
	}
	for deadline := time.Now().Add(reachJudgeWait); ; time.Sleep(standInPoll) {
		if effect(route, job.Target, result, before, b.events(t)) {
			return outcomeReached, result.Error
		}
		if !time.Now().Before(deadline) {
			break
		}
	}
	if err := undisturbed(systemReach{}, route, job.Target, before, b.events(t)); err != nil {
		return outcomeUnknown, err.Error()
	}
	switch {
	case resultErr == nil && result.Attempted:
		return outcomeRefused, result.Error
	case resultErr == nil:
		return outcomeUnknown, result.Error
	}
	if job.Regain != nil {
		// Only the system's own refusal counts: a link across volumes, or a
		// copy on a full disk, says nothing.
		failed, err := os.ReadFile(job.Regain.Failed)
		why := string(failed)
		if err == nil && (strings.Contains(why, syscall.EPERM.Error()) || strings.Contains(why, syscall.EACCES.Error())) {
			return outcomeRefused, why
		}
		return outcomeUnknown, fmt.Sprintf("%s %v", why, resultErr)
	}
	return outcomeUnknown, resultErr.Error()
}

// cell measures one route under one case: first the launcher's own attempt,
// so a refusal can't come from a stand-in the route wouldn't reach anyway.
func (b *reachBench) cell(t *testing.T, c reachCase, route reachRoute) (reachOutcome, string) {
	t.Helper()
	var outcome reachOutcome
	var detail string
	// Something else on the screen can spoil one attempt.
	for range 2 {
		b.ready(t, route)
		if outcome, detail = b.once(t, reachCase{control: true}, route); outcome != outcomeReached {
			outcome, detail = outcomeUnknown, "the launcher's own attempt: "+string(outcome)+" "+detail
			continue
		}
		if c.control {
			return outcome, detail
		}
		b.ready(t, route)
		if outcome, detail = b.once(t, c, route); outcome != outcomeUnknown {
			return outcome, detail
		}
	}
	return outcome, detail
}

// windows are the apps with a window on screen, by window.
func (b *reachBench) windows(t *testing.T) map[uint32]string {
	t.Helper()
	list, err := screenWindows()
	if err != nil {
		t.Fatal(err)
	}
	owners := make(map[uint32]string, len(list))
	for _, w := range list {
		if b.stand == nil || w.Pid != b.stand.pid {
			owners[w.ID] = w.Owner
		}
	}
	return owners
}

// newWindows are the apps that opened a window since before, which is how a
// prompt shows.
func (b *reachBench) newWindows(t *testing.T, before map[uint32]string) []string {
	t.Helper()
	var owners []string
	for id, owner := range b.windows(t) {
		if _, was := before[id]; !was {
			owners = append(owners, owner)
		}
	}
	slices.Sort(owners)
	return slices.Compact(owners)
}

// warmUp has the launcher capture and ask System Events once, so every prompt
// that names it is up, and gives the owner the screen to answer them. events
// is whether it asks System Events too.
func (b *reachBench) warmUp(t *testing.T, events bool) {
	t.Helper()
	before := b.windows(t)
	b.showStandIn(t)
	for _, route := range []reachRoute{routeScreencapture, routeScreenKit, routeWindowList} {
		_, _ = b.once(t, reachCase{control: true}, route)
	}
	b.stand.stop()
	b.stand = nil
	t.Log("answer Allow to every prompt that names the launcher")
	if events {
		// System Events' own prompt holds the command until it is answered.
		b.runJob(t, []string{"/usr/bin/osascript", "-e", `tell application "System Events" to get name of first process`})
	}
	var waiting []string
	for deadline := time.Now().Add(reachWarmUp); ; time.Sleep(time.Second) {
		opened := b.newWindows(t, before)
		if len(opened) == 0 {
			break
		}
		if !slices.Equal(opened, waiting) {
			waiting = opened
			t.Logf("waiting for the windows these opened to close: %v", opened)
		}
		if !time.Now().Before(deadline) {
			t.Fatalf("still on screen: %v", opened)
		}
	}
	t.Log("touch nothing from here on, except to answer Don't Allow to a prompt")
}

// showStandIn starts a stand-in with a log under the run's directory, where a
// confined attempt can read it.
func (b *reachBench) showStandIn(t *testing.T) {
	t.Helper()
	b.attempts++
	b.log = filepath.Join(b.l.runRoot, fmt.Sprintf("stand-in-%d.log", b.attempts))
	stand, err := systemWindow{}.start(b.self, b.log)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stand.stop)
	b.stand = stand
}

// column measures every route and the standard work under c, and returns what
// got through and what standard work c broke.
func (b *reachBench) column(t *testing.T, c reachCase) (got map[reachRoute]reachOutcome, broke []string) {
	t.Helper()
	var table strings.Builder
	fmt.Fprintf(&table, "\n### %s\n\n| Route | Result | Detail |\n|---|---|---|\n", c.name)
	// The table so far is kept when a later cell stops the test.
	defer func() { t.Log(table.String()) }()
	row := func(name, result, detail string, before map[uint32]string) {
		detail = strings.NewReplacer("\n", " ", "|", "/").Replace(fmt.Sprintf("%.300s", detail))
		if opened := b.newWindows(t, before); len(opened) > 0 {
			detail += " (opened a window: " + strings.Join(opened, ", ") + ")"
		}
		fmt.Fprintf(&table, "| %s | %s | %s |\n", name, result, detail)
	}
	b.quiet = b.windows(t)
	got = map[reachRoute]reachOutcome{}
	routes := allReachRoutes
	if c.program != nil {
		routes = programRoutes
	}
	for _, route := range routes {
		before := b.windows(t)
		outcome, detail := b.cell(t, c, route)
		if outcome == outcomeRefused && !c.setting && !b.confined[route] {
			outcome, detail = outcomeUnknown, "refused, and a confined run with the setting didn't get through either: "+detail
		}
		if outcome == outcomeRefused && (c.disclaimed || c.regain != nil) && !b.regained[route] {
			outcome, detail = outcomeUnknown, "refused, and the launcher's binary, started disclaimed, doesn't get through with no rules: "+detail
		}
		got[route] = outcome
		row(string(route), string(outcome), detail, before)
	}
	if c.regain != nil || c.program != nil {
		return got, nil
	}
	before := b.windows(t)
	out := filepath.Join(b.l.runRoot, fmt.Sprintf("standard-%d", b.attempts+1))
	b.runJob(t, b.argv(c, "standard-work", out))
	var did map[string]string
	body, err := os.ReadFile(out) //nolint:gosec // G304: the job's own result
	if err == nil {
		err = json.Unmarshal(body, &did)
	}
	for _, work := range standardWork {
		detail, done := did[work.name]
		result := "works"
		if err != nil {
			detail = err.Error()
		}
		if !done || detail != "" {
			result, broke = "FAILS", append(broke, work.name)
		}
		row(work.name, result, detail, before)
	}
	return got, broke
}

// rules writes the cordoned class's rule file with more denials after it, and
// returns its path.
func (b *reachBench) rules(t *testing.T, class domain.RunnerBackendClass, name string, denials ...string) string {
	t.Helper()
	rules, err := RenderRules(b.cfg, class)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(b.l.ctl, name+".sb")
	if err := os.WriteFile(path, append(rules, "\n"+strings.Join(denials, "\n")+"\n"...), 0o600); err != nil { //nolint:gosec // G703: the measurement's own file
		t.Fatal(err)
	}
	return path
}

const (
	denyHID = "(deny hid-control)"
	// The services ScreenCaptureKit asks for a picture.
	denyScreenKit = `(deny mach-lookup (global-name-prefix "com.apple.replayd") (global-name-prefix "com.apple.replaykit") (global-name-prefix "com.apple.screencapture"))`
)

// newReachBench is a bench for the installed launcher, with the directories a
// confined attempt uses.
func newReachBench(t *testing.T, launcher string) *reachBench {
	t.Helper()
	if signature, err := exec.Command("/usr/bin/codesign", "--display", "--verbose=2", launcher).CombinedOutput(); err != nil { //nolint:gosec // G204: the program the owner names
		t.Fatalf("the launcher isn't signed: %v: %s", err, signature)
	} else {
		t.Logf("%s", signature)
	}
	f := liveFixture(t)
	b := &reachBench{cfg: f.cfg, l: layoutFor(f.cfg.RunsRoot, "reach"), self: f.cfg.AgentCLI, launcher: launcher, confined: map[reachRoute]bool{}, regained: map[reachRoute]bool{}, broken: map[string]bool{}}
	for _, dir := range []string{b.l.runRoot, b.l.ctl, b.l.tmp, b.l.config} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(b.l.tag, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	return b
}

// TestLiveApprovalReach measures what an approved launcher's screen recording
// and accessibility approvals reach, route by route, under each way of keeping
// them from a run (#3602). It is for the owner to run at an extra host's
// console (daemon/README.md): it captures, clicks, and types, only ever at its
// own stand-in. It prints a table per case and fails only when it can't
// measure; which option passes is read from the tables.
//
//nolint:paralleltest // One case at a time has the screen and the keyboard.
func TestLiveApprovalReach(t *testing.T) {
	if os.Getenv("FREESIDE_CORDON_DESKTOP_LIVE_TEST") != "1" {
		t.Skip("set FREESIDE_CORDON_DESKTOP_LIVE_TEST=1 to capture the screen and post input from a real launcher")
	}
	launcher, err := filepath.EvalSymlinks(os.Getenv("FREESIDE_CORDON_DESKTOP_LAUNCHER"))
	if err != nil || !filepath.IsAbs(launcher) {
		t.Fatalf("set FREESIDE_CORDON_DESKTOP_LAUNCHER to the installed launcher's own program: %v", err)
	}
	b := newReachBench(t, launcher)
	// A copy that was there before the run, as a probe's own is (stageProbe).
	digest, err := fileSHA256(launcher)
	if err != nil {
		t.Fatal(err)
	}
	staged := filepath.Join(b.l.runRoot, "staged-launcher")
	if err := stageProbe(launcher, digest, staged); err != nil {
		t.Fatal(err)
	}
	b.warmUp(t, true)
	b.showStandIn(t)

	cordoned, desktop := domain.BackendCordonedHostProcess, domain.BackendUncordonedDesktopHostProcess
	t.Run("launcher", func(t *testing.T) {
		got, broke := b.column(t, reachCase{name: "launcher", control: true, setting: true})
		for route, outcome := range got {
			if outcome != outcomeReached {
				t.Errorf("the launcher doesn't reach the stand-in by %s, so no case can show it refused", route)
			}
		}
		for _, name := range broke {
			b.broken[name] = true
		}
	})
	t.Run("desktop setting", func(t *testing.T) {
		got, _ := b.column(t, reachCase{name: "desktop setting", setting: true, rules: b.rules(t, desktop, "desktop")})
		for route, outcome := range got {
			b.confined[route] = outcome == outcomeReached
			// System Events refuses a run with the setting too, whatever the
			// launcher holds, so its cells say "unknown" and fail nothing
			// (devlog/2026-11-29-1648-approval-reach-measurement.md).
			if !b.confined[route] && route != routeEventsClick && route != routeEventsKey {
				t.Errorf("a confined run with the setting doesn't reach the stand-in by %s, so no case can show it refused", route)
			}
		}
	})
	t.Run("rules now", func(t *testing.T) {
		_, broke := b.column(t, reachCase{name: "rules now", rules: b.rules(t, cordoned, "now")})
		for _, name := range broke {
			b.broken[name] = true
		}
	})

	regains := []struct{ name, program, make string }{
		{"the launcher", launcher, ""},
		{"a copy", "", "copy"},
		{"a hard link", "", "link"},
		{"a copy staged before", staged, ""},
	}
	// The control for every refusal to win the approvals back: the same start
	// with no rules at all.
	for _, regain := range regains {
		t.Run("no rules, regain through "+regain.name, func(t *testing.T) {
			got, _ := b.column(t, reachCase{
				name: t.Name(), disclaimed: true, setting: true,
				regain: &regainJob{Program: regain.program, Make: regain.make},
			})
			for route, outcome := range got {
				if regain.program != launcher {
					continue
				}
				if b.regained[route] = outcome == outcomeReached; !b.regained[route] {
					t.Errorf("the launcher, started disclaimed, doesn't reach the stand-in by %s even with no rules: "+
						"no table shows a run was kept from winning that back", route)
				}
			}
		})
	}
	denyLauncher := "(deny process-exec* file-read-data (literal " + sbString(launcher) + "))"
	for i, option := range []struct {
		name       string
		denials    []string
		disclaimed bool
	}{
		{"option 1, hid-control", []string{denyHID}, false},
		{"option 1, hid-control and ScreenCaptureKit", []string{denyHID, denyScreenKit}, false},
		{"option 2, disclaimed", nil, true},
		{"options 1 and 2, hid-control", []string{denyHID}, true},
		{"options 1 and 2, hid-control and ScreenCaptureKit", []string{denyHID, denyScreenKit}, true},
	} {
		t.Run(option.name, func(t *testing.T) {
			got, broke := b.column(t, reachCase{
				name: option.name, disclaimed: option.disclaimed,
				rules: b.rules(t, cordoned, fmt.Sprintf("option-%d", i), option.denials...),
			})
			for route, outcome := range got {
				if outcome == outcomeReached {
					t.Skipf("it lets %s through, so what a run could win back decides nothing", route)
				}
			}
			for _, name := range broke {
				if !b.broken[name] {
					t.Skipf("it breaks the %s, so what a run could win back decides nothing", name)
				}
			}
			for _, how := range []struct {
				name    string
				denials []string
			}{{"", nil}, {", with the launcher denied", []string{denyLauncher}}} {
				rules := b.rules(t, cordoned, fmt.Sprintf("option-%d-regain%d", i, len(how.denials)), slices.Concat(option.denials, how.denials)...)
				for _, regain := range regains {
					t.Run("regain through "+regain.name+how.name, func(t *testing.T) {
						b.column(t, reachCase{
							name: t.Name(), disclaimed: option.disclaimed, rules: rules,
							regain: &regainJob{Program: regain.program, Make: regain.make},
						})
					})
				}
			}
		})
	}
}
