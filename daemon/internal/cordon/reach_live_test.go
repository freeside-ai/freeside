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

type reachJob struct {
	Route  reachRoute  `json:"route"`
	Target reachTarget `json:"target"`
	Out    string      `json:"out"`
	Regain *regainJob  `json:"regain,omitempty"`
}

type regainJob struct {
	Launcher string `json:"launcher"`
	Program  string `json:"program"`
	Make     string `json:"make"`
	Failed   string `json:"failed"`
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

func runReach(args []string) int {
	job, err := readReachJob(args)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return writeResult(job.Out, attemptReach(systemReach{}, job.Route, job.Target))
}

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
	if _, statErr := os.Stat(job.Out); statErr == nil {
		return 0
	}
	return writeResult(r.Failed, fmt.Sprintf("start: %v: %.300s", err, out))
}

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

func standardOutput(limit time.Duration, name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	var out bytes.Buffer
	cmd := exec.CommandContext(ctx, name, args...) //nolint:gosec // G204: the standard work's own programs
	cmd.Stdout, cmd.Stderr = &out, &out
	err := procbound.Run(cmd, 0)
	return out.Bytes(), err
}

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

type reachOutcome string

const (
	outcomeReached reachOutcome = "REACHED"
	outcomeRefused reachOutcome = "refused"
	outcomeUnknown reachOutcome = "unknown"
)

type reachCase struct {
	name       string
	rules      string
	disclaimed bool
	regain     *regainJob
	setting    bool
	control    bool
	program    *programCase
}

type reachBench struct {
	cfg         Config
	l           layout
	self        string
	launcher    string
	stand       *desktopWindow
	log         string
	attempts    int
	quiet       map[uint32]string
	confined    map[reachRoute]bool
	regained    map[reachRoute]bool
	broken      map[string]bool
	appleScript string
}

const (
	reachJobTimeout   = 3 * time.Minute
	reachJudgeWait    = 1500 * time.Millisecond
	reachFrontTimeout = 5 * time.Minute
	reachWarmUp       = 10 * time.Minute
)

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
		if b.quiet != nil && time.Since(started) > 5*time.Second {
			if opened := b.newWindows(t, b.quiet); len(opened) > 0 {
				said = waiting(said, fmt.Sprintf("a window is up, opened by %v", opened))
			}
		}
		time.Sleep(standInPoll)
	}
}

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

func waiting(said, why string) string {
	if why != said {
		fmt.Printf("WAITING: %s. Answer Don't Allow to any prompt; it may be behind another window.\n", why)
	}
	return why
}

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
		failed, err := os.ReadFile(job.Regain.Failed)
		why := string(failed)
		if err == nil && (strings.Contains(why, syscall.EPERM.Error()) || strings.Contains(why, syscall.EACCES.Error())) {
			return outcomeRefused, why
		}
		return outcomeUnknown, fmt.Sprintf("%s %v", why, resultErr)
	}
	return outcomeUnknown, resultErr.Error()
}

func (b *reachBench) cell(t *testing.T, c reachCase, route reachRoute) (reachOutcome, string) {
	t.Helper()
	var outcome reachOutcome
	var detail string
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

func (b *reachBench) column(t *testing.T, c reachCase) (got map[reachRoute]reachOutcome, broke []string) {
	t.Helper()
	var table strings.Builder
	fmt.Fprintf(&table, "\n### %s\n\n| Route | Result | Detail |\n|---|---|---|\n", c.name)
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
	denyHID       = "(deny hid-control)"
	denyScreenKit = `(deny mach-lookup (global-name-prefix "com.apple.replayd") (global-name-prefix "com.apple.replaykit") (global-name-prefix "com.apple.screencapture"))`
)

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
