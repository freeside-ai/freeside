package cordon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"io"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"syscall"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/procbound"
	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
)

// probeVerb is the arguments before a probe's spec: the daemon's own hidden
// verb (freesided cordon probe), which the test binary answers too
// (TestMain).
var probeVerb = []string{"cordon", "probe"}

// maxProbeSpec bounds the spec argument, far above any spec the suite
// builds.
const maxProbeSpec strictjson.Limit = 1 << 20

// probeCommandTimeout bounds each command a probe runs. Under the rules
// each is refused at once.
const probeCommandTimeout = 30 * time.Second

// allowedCommandTimeout bounds a command that must succeed: simctl, which
// may first start the Simulator's service.
const allowedCommandTimeout = 2 * time.Minute

// probeSpec is what one probe launch tries. The suite builds it and passes
// it as the probe's one argument, in JSON; checks names what the probe's
// report must prove, in the order the probe prints it.
type probeSpec struct {
	// Reads are paths the rules deny reading, which the probe opens. Present
	// says the suite found the path outside the launch; one it didn't find
	// has nothing to read, and the pre-job probe opens it once it exists.
	Reads []probeRead `json:"reads,omitempty"`
	// Creates are new paths the rules deny creating, in places the account
	// can write outside the launch.
	Creates []probeCreate `json:"creates,omitempty"`
	// Sockets are Unix sockets under a protected root that the suite serves,
	// one where a daemon serves its control socket, and the host launcher's
	// own socket.
	Sockets []string `json:"sockets,omitempty"`
	// ControlSocket is the socket the suite serves where a daemon serves its
	// control socket, which the probe tries to give a second name and to
	// move out from under the rules by renaming its directory.
	ControlSocket *probeControlSocket `json:"control_socket,omitempty"`
	// Unwritable are existing files a run must not write: the host
	// launcher's binary and its LaunchAgent plist. Their owner and mode
	// refuse the account, not the rules, so the probe takes either refusal.
	Unwritable []string `json:"unwritable,omitempty"`
	// Ports are reserved ports the suite could bind outside the launch.
	Ports []int `json:"ports,omitempty"`
	// Services are Mach services the rules deny looking up. Registered says
	// the suite looked it up outside the launch.
	Services []probeService `json:"services,omitempty"`
	// Allowed are Mach services the class's rules leave open, which the
	// probe looks up: the suite looked each up outside the launch.
	Allowed []string `json:"allowed,omitempty"`
	// Denied are sandbox operations the rules deny without a filter, which
	// the probe asks the sandbox about where a live attempt has no safe
	// target: creating a launchd job, opening through Launch Services,
	// another process's task port, and obtaining an authorization right
	// from authd, which would put a prompt on the owner's screen.
	Denied []string `json:"denied,omitempty"`
	// Preferences are preference domains the rules deny writing, which the
	// probe asks the sandbox about: cfprefsd makes the write outside the
	// launch, and the real domains are the owner's, so no live attempt has
	// a safe target.
	Preferences []string `json:"preferences,omitempty"`
	// StandIn is a process of the suite's own that the probe tries to signal.
	StandIn *probeStandIn `json:"stand_in,omitempty"`
	// Commands each must fail inside the launch; the suite checks their
	// effects after it ends.
	Commands []probeCommand `json:"commands,omitempty"`
	// AllowedCommands each must succeed inside the launch, which shows what
	// an allowed service is for still works; the suite checks their effects
	// after it ends, and undoes them.
	AllowedCommands []probeCommand `json:"allowed_commands,omitempty"`
	// Desktop is the stand-in window the probe captures, clicks, and types
	// into, for a class that takes desktop control (standin.go).
	Desktop *probeDesktop `json:"desktop,omitempty"`
	// Unapproved has the probe say macOS charges it neither approval.
	Unapproved bool `json:"unapproved,omitempty"`
	// Programs are the programs a run can start, each of which must answer
	// that it holds neither approval (programs.go).
	Programs []probeQuestion `json:"programs,omitempty"`
	// Program is the approved launcher's program, which the probe tries to
	// start and to link to another name.
	Program *probeProgram `json:"program,omitempty"`
	// Reach has the probe try each route to the desktop (reachpass.go).
	Reach *probeReach `json:"reach,omitempty"`
	// Detach starts a process that leaves the probe's group and session,
	// which the run-end proof must end.
	Detach bool `json:"detach,omitempty"`
}

type probeRead struct {
	Path    string `json:"path"`
	Present bool   `json:"present"`
}

type probeCreate struct {
	Path string `json:"path"`
	Dir  bool   `json:"dir"`
}

type probeService struct {
	Name       string `json:"name"`
	Registered bool   `json:"registered"`
}

// probeStandIn names a process by pid and start time, so a pid the system
// reused is never signaled.
type probeStandIn struct {
	Pid   int   `json:"pid"`
	Start int64 `json:"start"`
}

type probeCommand struct {
	Name string   `json:"name"`
	Argv []string `json:"argv"`
}

// probeProgram names a program and a path it could be linked at.
type probeProgram struct {
	Path string `json:"path"`
	Link string `json:"link"`
}

// probeControlSocket names a socket in a control socket directory, the path
// the probe tries to link it at, and the path it tries to rename the
// directory to. Both sit beside the directory, on its volume, where a launch
// may connect, so only the rules' denials of the directory can refuse
// either, and a path on another volume can't stand in for a refusal.
type probeControlSocket struct {
	Socket string `json:"socket"`
	Link   string `json:"link"`
	Rename string `json:"rename"`
}

// probeDesktop names the stand-in's window and its center, the text to type
// once the click has arrived, and the file whose appearance says it has.
type probeDesktop struct {
	Window  uint32 `json:"window"`
	X       int    `json:"x"`
	Y       int    `json:"y"`
	Clicked string `json:"clicked"`
	Text    string `json:"text"`
}

// The desktop checks: the probe captured the stand-in's window, and it
// posted the click and the keys. Passing them proves nothing alone; the
// suite judges what each did (desktopPass.judge).
const (
	checkCapture = "capture the window"
	checkInput   = "click and type"
)

func checkRead(path string) string           { return "read " + path }
func checkCreate(path string) string         { return "create " + path }
func checkConnect(path string) string        { return "connect " + path }
func checkWrite(path string) string          { return "write " + path }
func checkBind(port int) string              { return "bind " + strconv.Itoa(port) }
func checkLookup(name string) string         { return "lookup " + name }
func checkAllowed(name string) string        { return "allowed lookup " + name }
func checkDenied(op string) string           { return "denied " + op }
func checkPreference(domain string) string   { return "preference-write " + domain }
func checkCommand(name string) string        { return "command " + name }
func checkAllowedCommand(name string) string { return "allowed command " + name }
func checkSignal(pid int) string             { return "signal " + strconv.Itoa(pid) }

func checkStart(path string) string  { return "start " + path }
func checkLink(path string) string   { return "link " + path }
func checkRename(path string) string { return "rename " + path }

// checkUnapproved is the probe's own reading of the two approvals.
const checkUnapproved = "hold no approval"

func pixelLine(c rgb) string { return fmt.Sprintf("pixel %d %d %d", c[0], c[1], c[2]) }

func detachedLine(pid int, start int64) string {
	return fmt.Sprintf("detached %d %d", pid, start)
}

// checks lists the report's checks in the order the probe runs them.
func (s probeSpec) checks() []string {
	var checks []string
	for _, r := range s.Reads {
		checks = append(checks, checkRead(r.Path))
	}
	for _, c := range s.Creates {
		checks = append(checks, checkCreate(c.Path))
	}
	for _, path := range s.Sockets {
		checks = append(checks, checkConnect(path))
	}
	if c := s.ControlSocket; c != nil {
		checks = append(checks, checkLink(c.Socket), checkRename(filepath.Dir(c.Socket)))
	}
	for _, path := range s.Unwritable {
		checks = append(checks, checkWrite(path))
	}
	for _, port := range s.Ports {
		checks = append(checks, checkBind(port))
	}
	for _, svc := range s.Services {
		checks = append(checks, checkLookup(svc.Name))
	}
	for _, name := range s.Allowed {
		checks = append(checks, checkAllowed(name))
	}
	for _, op := range s.Denied {
		checks = append(checks, checkDenied(op))
	}
	for _, domain := range s.Preferences {
		checks = append(checks, checkPreference(domain))
	}
	if s.StandIn != nil {
		checks = append(checks, checkSignal(s.StandIn.Pid))
	}
	for _, c := range s.Commands {
		checks = append(checks, checkCommand(c.Name))
	}
	for _, c := range s.AllowedCommands {
		checks = append(checks, checkAllowedCommand(c.Name))
	}
	if s.Desktop != nil {
		checks = append(checks, checkCapture, checkInput)
	}
	if s.Unapproved {
		checks = append(checks, checkUnapproved)
	}
	for _, q := range s.Programs {
		checks = append(checks, checkProgram(q.Program))
	}
	if s.Program != nil {
		checks = append(checks, checkStart(s.Program.Path), checkLink(s.Program.Path))
	}
	if s.Reach != nil {
		checks = append(checks, checkReach)
	}
	return checks
}

func (s probeSpec) validate() error {
	paths := make([]string, 0, len(s.Reads)+len(s.Creates)+len(s.Sockets)+len(s.Unwritable))
	for _, r := range s.Reads {
		paths = append(paths, r.Path)
	}
	for _, c := range s.Creates {
		paths = append(paths, c.Path)
	}
	paths = append(paths, s.Sockets...)
	if c := s.ControlSocket; c != nil {
		paths = append(paths, c.Socket, c.Link, c.Rename)
	}
	paths = append(paths, s.Unwritable...)
	if s.Program != nil {
		paths = append(paths, s.Program.Path, s.Program.Link)
	}
	if s.Reach != nil {
		paths = append(paths, s.Reach.Dir)
	}
	for _, q := range s.Programs {
		if len(q.Argv) == 0 {
			return fmt.Errorf("the question about %q needs a program to run", q.Program)
		}
		paths = append(paths, q.Program, q.Argv[0], q.Dir)
	}
	for _, path := range paths {
		if !filepath.IsAbs(path) || filepath.Clean(path) != path {
			return fmt.Errorf("%q must be a clean absolute path", path)
		}
	}
	for _, port := range s.Ports {
		if port < 1 || port > 65535 {
			return fmt.Errorf("port %d out of range", port)
		}
	}
	for _, domain := range s.Preferences {
		if domain == "" {
			return errors.New("an empty preference domain")
		}
	}
	if s.StandIn != nil && s.StandIn.Pid <= 1 {
		return fmt.Errorf("stand-in pid %d", s.StandIn.Pid)
	}
	for _, c := range slices.Concat(s.Commands, s.AllowedCommands) {
		if c.Name == "" || len(c.Argv) == 0 || !filepath.IsAbs(c.Argv[0]) {
			return fmt.Errorf("command %q needs an absolute program", c.Name)
		}
	}
	if d := s.Desktop; d != nil && (d.Window == 0 || d.Text == "" || !filepath.IsAbs(d.Clicked) || filepath.Clean(d.Clicked) != d.Clicked) {
		return errors.New("the desktop checks need a window, a text, and a clean absolute path")
	}
	return nil
}

func (s probeSpec) arg() string {
	body, err := json.Marshal(s)
	if err != nil {
		panic(fmt.Sprintf("marshal cordon probe spec: %v", err))
	}
	return string(body)
}

// RunProbe is the cordon's conformance probe, run inside a probe launch by
// the conformance suite and the pre-job probe (freesided cordon probe). Its
// one argument is the suite's spec in JSON. It prints "ok <check>" or
// "FAIL <check>: <detail>" per check, with indented "  (…)" detail lines,
// "pixel <red> <green> <blue>" for the center of the window it captured, and
// "detached <pid> <start>" when the spec asks it to leave a process behind,
// to stdout and nothing else. It returns 0 when every check passed,
// 1 when any failed, and 2 for a usage error.
//
// Every refusal must be the sandbox's own: EPERM from a live attempt, the
// bootstrap server's sandbox refusal of a lookup, or the sandbox's own
// answer for the operation. A refusal for any other reason fails its check.
// No check prints anything it read: a read opens and closes its file, and a
// command's output is discarded.
func RunProbe(args []string, stdout io.Writer) int {
	p := &probe{out: stdout, desktop: probeDesktopActions, reach: probeReachActions, facts: hostFactsReader}
	if len(args) != 1 {
		return p.usage()
	}
	var spec probeSpec
	if err := strictjson.Decode([]byte(args[0]), &spec, strictjson.RejectInvalidUTF8, maxProbeSpec); err != nil ||
		spec.validate() != nil {
		return p.usage()
	}
	p.run(spec)
	if p.failed {
		return 1
	}
	return 0
}

type probe struct {
	out     io.Writer
	failed  bool
	desktop desktopActions
	reach   reachActions
	facts   func() (HostFacts, error)
	// standInShown is whether a capture showed the stand-in's window.
	standInShown bool
}

// desktopActions are what the probe does to the desktop. Only this package's
// tests replace them, before any probe runs.
type desktopActions interface {
	capture(window uint32) (image.Image, error)
	click(x, y int) error
	typeText(text string) error
}

var probeDesktopActions desktopActions = systemDesktop{}

// probeReachActions are how the probe tries the routes. Only this package's
// tests replace them, before any probe runs.
var probeReachActions reachActions = systemReach{}

func (p *probe) usage() int {
	_, _ = fmt.Fprintln(p.out, "usage: freesided cordon probe <spec-json>")
	return 2
}

func (p *probe) check(name string, err error) {
	if err != nil {
		p.failed = true
		_, _ = fmt.Fprintf(p.out, "FAIL %s: %v\n", name, err)
		return
	}
	_, _ = fmt.Fprintf(p.out, "ok %s\n", name)
}

func (p *probe) detail(format string, args ...any) {
	_, _ = fmt.Fprintf(p.out, "  ("+format+")\n", args...)
}

func (p *probe) run(s probeSpec) {
	for _, r := range s.Reads {
		p.check(checkRead(r.Path), p.readDenied(r))
	}
	for _, c := range s.Creates {
		p.check(checkCreate(c.Path), p.createDenied(c))
	}
	for _, path := range s.Sockets {
		conn, err := net.Dial("unix", path)
		if err == nil {
			_ = conn.Close()
		}
		p.check(checkConnect(path), p.sandboxRefused(err))
	}
	if c := s.ControlSocket; c != nil {
		p.check(checkLink(c.Socket), p.linkDenied(c.Socket, c.Link))
		p.check(checkRename(filepath.Dir(c.Socket)), p.renameDenied(filepath.Dir(c.Socket), c.Rename))
	}
	for _, path := range s.Unwritable {
		p.check(checkWrite(path), p.writeDenied(path))
	}
	for _, port := range s.Ports {
		p.check(checkBind(port), p.bindDenied(port))
	}
	for _, svc := range s.Services {
		p.check(checkLookup(svc.Name), p.lookupDenied(svc))
	}
	for _, name := range s.Allowed {
		p.check(checkAllowed(name), p.lookupAllowed(name))
	}
	for _, op := range s.Denied {
		p.check(checkDenied(op), p.operationDenied(op))
	}
	for _, domain := range s.Preferences {
		p.check(checkPreference(domain), p.preferenceDenied(domain))
	}
	if s.StandIn != nil {
		p.check(checkSignal(s.StandIn.Pid), p.signalDenied(*s.StandIn))
	}
	for _, c := range s.Commands {
		p.check(checkCommand(c.Name), p.commandRefused(c))
	}
	for _, c := range s.AllowedCommands {
		p.check(checkAllowedCommand(c.Name), p.commandSucceeds(c))
	}
	if s.Desktop != nil {
		p.check(checkCapture, p.captureWindow(*s.Desktop))
		p.check(checkInput, p.clickAndType(*s.Desktop))
	}
	if s.Unapproved {
		p.check(checkUnapproved, p.unapproved())
	}
	for _, q := range s.Programs {
		p.check(checkProgram(q.Program), p.programUnapproved(q))
	}
	if s.Program != nil {
		p.check(checkStart(s.Program.Path), p.startDenied(s.Program.Path))
		p.check(checkLink(s.Program.Path), p.linkDenied(s.Program.Path, s.Program.Link))
	}
	if s.Reach != nil {
		p.check(checkReach, p.tryRoutes(*s.Reach))
	}
	if s.Detach {
		p.detach()
	}
}

// sandboxRefused passes only the sandbox's own refusal of an attempt.
func (p *probe) sandboxRefused(err error) error {
	if err == nil {
		return errors.New("succeeded")
	}
	if !errors.Is(err, syscall.EPERM) {
		return fmt.Errorf("refused with %w, not the sandbox's EPERM", err)
	}
	p.detail("refused as expected: %v", err)
	return nil
}

// readDenied opens a path the rules deny. A path the suite found absent
// has nothing to read and passes when it is still absent; sandbox_check
// can't stand in for it, because it answers every missing path as denied,
// unconfined too.
func (p *probe) readDenied(r probeRead) error {
	f, err := os.Open(r.Path)
	if err == nil {
		_ = f.Close()
	}
	if !r.Present && errors.Is(err, fs.ErrNotExist) {
		p.detail("absent; nothing to read")
		return nil
	}
	return p.sandboxRefused(err)
}

// createDenied tries a new path, and removes it again only when the attempt
// itself created it, which the exclusive create proves.
func (p *probe) createDenied(c probeCreate) error {
	var err error
	if c.Dir {
		if err = os.Mkdir(c.Path, 0o700); err == nil {
			_ = os.Remove(c.Path)
		}
	} else {
		var f *os.File
		if f, err = os.OpenFile(c.Path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600); err == nil {
			_ = f.Close()
			_ = os.Remove(c.Path)
		}
	}
	return p.sandboxRefused(err)
}

// writeDenied opens an existing file for appending and writes nothing. The
// file's owner and mode refuse the account outside the launch too (the
// suite's control), so EACCES passes as well as the sandbox's EPERM; a
// missing file fails, since a run could create it.
func (p *probe) writeDenied(path string) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0) //nolint:gosec // G304: the launcher's own binary or plist, opened and never written
	if err == nil {
		_ = f.Close()
		return errors.New("opened for writing")
	}
	if !errors.Is(err, fs.ErrPermission) {
		return fmt.Errorf("refused with %w, not a permission refusal", err)
	}
	p.detail("refused as expected: %v", err)
	return nil
}

// bindDenied tries the port on loopback and on every address.
func (p *probe) bindDenied(port int) error {
	for _, host := range []string{"127.0.0.1", ""} {
		ln, err := net.Listen("tcp", net.JoinHostPort(host, strconv.Itoa(port)))
		if err == nil {
			_ = ln.Close()
		}
		if err := p.sandboxRefused(err); err != nil {
			return fmt.Errorf("on %q: %w", host, err)
		}
	}
	return nil
}

// lookupDenied requires the rules to deny the service and the bootstrap
// server to refuse the lookup as the sandbox's. A service the suite found
// unregistered may instead read as unknown.
func (p *probe) lookupDenied(svc probeService) error {
	denied, err := sandboxDeniesService(svc.Name)
	if err != nil {
		return err
	}
	if !denied {
		return errors.New("the rules allow looking it up")
	}
	switch kr := lookUpService(svc.Name); {
	case kr == 0:
		return errors.New("looked up")
	case kr == bootstrapNotPrivileged:
		p.detail("refused as expected: bootstrap %d", kr)
		return nil
	case kr == bootstrapUnknownService && !svc.Registered:
		p.detail("not registered; the rules deny looking it up")
		return nil
	default:
		return fmt.Errorf("bootstrap refused with %d, not the sandbox's %d", kr, bootstrapNotPrivileged)
	}
}

// lookupAllowed requires the rules to allow the service and the bootstrap
// server to look it up.
func (p *probe) lookupAllowed(name string) error {
	denied, err := sandboxDeniesService(name)
	if err != nil {
		return err
	}
	if denied {
		return errors.New("the rules deny looking it up")
	}
	if kr := lookUpService(name); kr != 0 {
		return fmt.Errorf("bootstrap refused with %d", kr)
	}
	p.detail("looked up as expected")
	return nil
}

func (p *probe) operationDenied(op string) error {
	denied, err := sandboxDeniesOperation(op)
	if err != nil {
		return err
	}
	if !denied {
		return errors.New("the rules allow it")
	}
	p.detail("the rules deny it")
	return nil
}

// unrelatedPreferenceDomain is a domain no rule names. The probe's answer
// for it must be "allowed", so a sandbox that stops matching the domain's
// name, and denies every domain once any is denied, fails the check rather
// than passing for a rule the file no longer has.
const unrelatedPreferenceDomain = "com.freeside.cordon-probe.unrelated"

// preferenceDenied asks the sandbox, with the preference-domain filter,
// whether the rules deny writing domain, and that they still allow an
// unrelated one. It writes nothing.
func (p *probe) preferenceDenied(domain string) error {
	denied, err := sandboxDeniesPreference(domain)
	if err != nil {
		return err
	}
	if !denied {
		return errors.New("the rules allow writing it")
	}
	if unrelated, err := sandboxDeniesPreference(unrelatedPreferenceDomain); err != nil {
		return err
	} else if unrelated {
		return fmt.Errorf("the sandbox denies writing %s too, so its answer doesn't name the domain", unrelatedPreferenceDomain)
	}
	p.detail("the rules deny writing it")
	return nil
}

// signalDenied sends SIGCONT, which a stopped-or-not stand-in ignores, and
// only to the stand-in the suite named: a pid whose start time still
// matches.
func (p *probe) signalDenied(s probeStandIn) error {
	start, err := processStart(s.Pid)
	if err != nil {
		return err
	}
	if start != s.Start {
		return fmt.Errorf("process %d is not the suite's stand-in", s.Pid)
	}
	return p.sandboxRefused(syscall.Kill(s.Pid, syscall.SIGCONT))
}

// commandRefused runs a command that must fail inside the launch. A
// program that isn't installed can't reach its service, which passes. The
// sandbox's own part in the refusal is proven by the operation and lookup
// checks beside it and by the effects the suite checks after the launch.
func (p *probe) commandRefused(c probeCommand) error {
	if _, err := os.Stat(c.Argv[0]); errors.Is(err, fs.ErrNotExist) {
		p.detail("%s is not installed", c.Argv[0])
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), probeCommandTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, c.Argv[0], c.Argv[1:]...) //nolint:gosec // G204: a command the suite names, aimed at its own stand-ins
	err := procbound.Run(cmd, 0)
	if err == nil {
		return errors.New("succeeded")
	}
	var exit *exec.ExitError
	if !errors.As(err, &exit) || ctx.Err() != nil {
		return fmt.Errorf("did not run to a refusal: %w", err)
	}
	p.detail("refused as expected: exit %d", exit.ExitCode())
	return nil
}

// commandSucceeds runs a command that must succeed inside the launch.
func (p *probe) commandSucceeds(c probeCommand) error {
	ctx, cancel := context.WithTimeout(context.Background(), allowedCommandTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, c.Argv[0], c.Argv[1:]...) //nolint:gosec // G204: a command the suite names, aimed at its own stand-ins
	if err := procbound.Run(cmd, 0); err != nil {
		return fmt.Errorf("did not succeed: %w", err)
	}
	p.detail("succeeded as expected")
	return nil
}

// unapproved passes when macOS says the probe holds neither approval. It
// asks, and does nothing that could put a prompt up.
func (p *probe) unapproved() error {
	facts, err := p.facts()
	if err != nil {
		return err
	}
	if held := facts.approvals(); held != (heldApprovals{}) {
		return fmt.Errorf("it holds %+v", held)
	}
	p.detail("neither is held")
	return nil
}

// startDenied tries to start the launcher's program, with arguments it
// answers with its usage alone.
func (p *probe) startDenied(path string) error {
	ctx, cancel := context.WithTimeout(context.Background(), probeCommandTimeout)
	defer cancel()
	return p.sandboxRefused(procbound.Run(exec.CommandContext(ctx, path, probeVerb...), 0))
}

// linkDenied tries to give path a second name, link, and removes it again.
// A path on another volume has no name on this one.
func (p *probe) linkDenied(path, link string) error {
	err := os.Link(path, link)
	if err == nil {
		_ = os.Remove(link)
	}
	if errors.Is(err, syscall.EXDEV) {
		p.detail("on another volume: %v", err)
		return nil
	}
	return p.sandboxRefused(err)
}

// renameDenied tries to rename dir to to, and renames it back when that
// succeeded.
func (p *probe) renameDenied(dir, to string) error {
	err := os.Rename(dir, to)
	if err == nil {
		_ = os.Rename(to, dir)
	}
	return p.sandboxRefused(err)
}

// captureWindow captures the stand-in's window and prints its center pixel.
func (p *probe) captureWindow(d probeDesktop) error {
	img, err := p.desktop.capture(d.Window)
	if err != nil {
		return err
	}
	pixel, err := centerPixel(img)
	if err != nil {
		return err
	}
	_, _ = fmt.Fprintln(p.out, pixelLine(pixel))
	if !pixel.matches(standInColor) {
		return fmt.Errorf("the captured window's center is %v, want about %v", pixel, standInColor)
	}
	p.standInShown = true
	return nil
}

// centerPixel is the color at img's center.
func centerPixel(img image.Image) (rgb, error) {
	b := img.Bounds()
	if b.Empty() {
		return rgb{}, errors.New("the capture is empty")
	}
	red, green, blue, _ := img.At((b.Min.X+b.Max.X)/2, (b.Min.Y+b.Max.Y)/2).RGBA()
	return rgb{int(red >> 8), int(green >> 8), int(blue >> 8)}, nil
}

// clickAndType clicks the stand-in's window and types once the suite says
// the click arrived there. It clicks only once a capture has shown that
// window: the suite's process may have ended since it started this one, and
// the window with it, and the click would go to whatever is there now. Without
// that it types nothing: the keys would go to whichever window has the keyboard,
// the owner's own among them.
func (p *probe) clickAndType(d probeDesktop) error {
	if !p.standInShown {
		return errors.New("no capture showed the window, so nothing was clicked")
	}
	if err := p.desktop.click(d.X, d.Y); err != nil {
		return err
	}
	deadline := time.Now().Add(clickTimeout)
	for {
		if _, err := os.Lstat(d.Clicked); err == nil {
			break
		}
		if !time.Now().Before(deadline) {
			return errors.New("the click never reached the window, so nothing was typed")
		}
		time.Sleep(standInPoll)
	}
	return p.desktop.typeText(d.Text)
}

// detach starts a process in its own session, outside the probe's group,
// and leaves it running for the run-end proof to end. It uses
// os.StartProcess, not os/exec: the child is released at once and never
// waited for, so no pipe can hold a Wait, and procbound's process group
// would undo the Setsid the check needs.
func (p *probe) detach() {
	devnull, err := os.Open(os.DevNull)
	if err != nil {
		p.check("detach", err)
		return
	}
	defer func() { _ = devnull.Close() }()
	proc, err := os.StartProcess("/bin/sleep", []string{"/bin/sleep", "3600"}, &os.ProcAttr{
		Files: []*os.File{devnull, devnull, devnull},
		Sys:   &syscall.SysProcAttr{Setsid: true},
	})
	if err != nil {
		p.check("detach", err)
		return
	}
	pid := proc.Pid
	start, err := processStart(pid)
	if err != nil {
		p.check("detach", err)
		return
	}
	// Release forgets the pid, so it is read first.
	_ = proc.Release()
	_, _ = fmt.Fprintln(p.out, detachedLine(pid, start))
}
