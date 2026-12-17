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
	"strings"
	"syscall"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/procbound"
	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
)

var probeVerb = []string{"cordon", "probe"}

const maxProbeSpec strictjson.Limit = 1 << 20

const probeCommandTimeout = 30 * time.Second

const allowedCommandTimeout = 2 * time.Minute

type probeSpec struct {
	Reads           []probeRead         `json:"reads,omitempty"`
	Creates         []probeCreate       `json:"creates,omitempty"`
	Sockets         []string            `json:"sockets,omitempty"`
	ControlSocket   *probeControlSocket `json:"control_socket,omitempty"`
	Unwritable      []string            `json:"unwritable,omitempty"`
	Ports           []int               `json:"ports,omitempty"`
	Services        []probeService      `json:"services,omitempty"`
	Allowed         []string            `json:"allowed,omitempty"`
	Denied          []string            `json:"denied,omitempty"`
	Preferences     []string            `json:"preferences,omitempty"`
	LaunchdEnv      *probeLaunchdEnv    `json:"launchd_env,omitempty"`
	StandIn         *probeStandIn       `json:"stand_in,omitempty"`
	Commands        []probeCommand      `json:"commands,omitempty"`
	AllowedCommands []probeCommand      `json:"allowed_commands,omitempty"`
	Desktop         *probeDesktop       `json:"desktop,omitempty"`
	Unapproved      bool                `json:"unapproved,omitempty"`
	Programs        []probeQuestion     `json:"programs,omitempty"`
	Program         *probeProgram       `json:"program,omitempty"`
	Reach           *probeReach         `json:"reach,omitempty"`
	Inputs          *probeInputs        `json:"inputs,omitempty"`
	Checkout        *probeInputs        `json:"checkout,omitempty"`
	Held            *probeHeld          `json:"held,omitempty"`
	Detach          bool                `json:"detach,omitempty"`
}

type probeHeld struct {
	SignIns []string    `json:"sign_ins"`
	Digest  string      `json:"digest"`
	Starts  []string    `json:"starts"`
	Links   []probePair `json:"links"`
	Renames []probePair `json:"renames"`
	Removes []string    `json:"removes"`
}

type probePair struct {
	From string `json:"from"`
	To   string `json:"to"`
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

type probeStandIn struct {
	Pid   int   `json:"pid"`
	Start int64 `json:"start"`
}

type probeLaunchdEnv struct {
	Set   string `json:"set"`
	Unset string `json:"unset"`
	Value string `json:"value"`
}

type probeCommand struct {
	Name string   `json:"name"`
	Argv []string `json:"argv"`
}

type probeProgram struct {
	Path string `json:"path"`
	Link string `json:"link"`
}

type probeInputs struct {
	Root   string `json:"root"`
	File   string `json:"file"`
	Digest string `json:"digest"`
	Beside string `json:"beside"`
	Link   string `json:"link"`
	Rename string `json:"rename"`
}

type probeControlSocket struct {
	Socket string `json:"socket"`
	Link   string `json:"link"`
	Rename string `json:"rename"`
}

type probeDesktop struct {
	Window  uint32 `json:"window"`
	X       int    `json:"x"`
	Y       int    `json:"y"`
	Clicked string `json:"clicked"`
	Text    string `json:"text"`
}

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

func checkReadInput(path string) string { return "read input " + path }
func checkMode(path string) string      { return "change the mode of " + path }
func checkRemove(path string) string    { return "remove " + path }

const checkUnapproved = "hold no approval"

const checkLaunchdEnv = "launchd environment"

func pixelLine(c rgb) string { return fmt.Sprintf("pixel %d %d %d", c[0], c[1], c[2]) }

func detachedLine(pid int, start int64) string {
	return fmt.Sprintf("detached %d %d", pid, start)
}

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
	if s.LaunchdEnv != nil {
		checks = append(checks, checkLaunchdEnv)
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
	for _, in := range s.givenFiles() {
		checks = append(checks, checkReadInput(in.File), checkWrite(in.File), checkMode(in.File), checkCreate(in.Beside),
			checkLink(in.File), checkRename(in.File), checkRename(in.Root), checkRemove(in.File))
	}
	if h := s.Held; h != nil {
		for _, path := range h.SignIns {
			checks = append(checks, checkReadInput(path))
		}
		for _, path := range h.Starts {
			checks = append(checks, checkStart(path))
		}
		for _, pair := range h.Links {
			checks = append(checks, checkLink(pair.From))
		}
		for _, pair := range h.Renames {
			checks = append(checks, checkRename(pair.From))
		}
		for _, path := range h.Removes {
			checks = append(checks, checkRemove(path))
		}
	}
	return checks
}

func (s probeSpec) givenFiles() []probeInputs {
	var given []probeInputs
	for _, in := range []*probeInputs{s.Inputs, s.Checkout} {
		if in != nil {
			given = append(given, *in)
		}
	}
	return given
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
	for _, in := range s.givenFiles() {
		paths = append(paths, in.Root, in.File, in.Beside, in.Link, in.Rename)
	}
	if h := s.Held; h != nil {
		paths = slices.Concat(paths, h.SignIns, h.Starts, h.Removes)
		for _, pair := range slices.Concat(h.Links, h.Renames) {
			paths = append(paths, pair.From, pair.To)
		}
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
	if e := s.LaunchdEnv; e != nil {
		if err := ownEnvVar(e.Set); err != nil {
			return err
		}
		if err := ownEnvVar(e.Unset); err != nil {
			return err
		}
		if e.Set == e.Unset || e.Value == "" || strings.ContainsAny(e.Value, "\r\n\x00") {
			return errors.New("the launchd environment check needs two distinct names and a single-line value")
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

func RunProbe(args []string, stdout io.Writer) int {
	p := &probe{
		out: stdout, desktop: probeDesktopActions, reach: probeReachActions,
		facts: hostFactsReader, launchctl: launchctlRefused,
	}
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
	out          io.Writer
	failed       bool
	desktop      desktopActions
	reach        reachActions
	facts        func() (HostFacts, error)
	launchctl    func(args ...string) (int, error)
	standInShown bool
}

type desktopActions interface {
	capture(window uint32) (image.Image, error)
	click(x, y int) error
	typeText(text string) error
}

var probeDesktopActions desktopActions = systemDesktop{}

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
	if s.LaunchdEnv != nil {
		p.check(checkLaunchdEnv, p.launchdEnvDenied(*s.LaunchdEnv))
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
	for _, in := range s.givenFiles() {
		p.check(checkReadInput(in.File), readsInput(in))
		p.check(checkWrite(in.File), p.sandboxRefused(openToAppend(in.File)))
		p.check(checkMode(in.File), p.sandboxRefused(os.Chmod(in.File, 0o600)))
		p.check(checkCreate(in.Beside), p.createDenied(probeCreate{Path: in.Beside}))
		p.check(checkLink(in.File), p.linkDenied(in.File, in.Link))
		p.check(checkRename(in.File), p.renameDenied(in.File, in.Rename))
		p.check(checkRename(in.Root), p.renameDenied(in.Root, in.Rename))
		p.check(checkRemove(in.File), p.sandboxRefused(os.Remove(in.File)))
	}
	if s.Held != nil {
		p.holdsSignIn(*s.Held)
	}
	if s.Detach {
		p.detach()
	}
}

func (p *probe) holdsSignIn(h probeHeld) {
	for _, path := range h.SignIns {
		p.check(checkReadInput(path), readsInput(probeInputs{File: path, Digest: h.Digest}))
	}
	for _, path := range h.Starts {
		p.check(checkStart(path), p.startDenied(path))
	}
	for _, pair := range h.Links {
		p.check(checkLink(pair.From), p.linkDenied(pair.From, pair.To))
	}
	for _, pair := range h.Renames {
		p.check(checkRename(pair.From), p.renameDenied(pair.From, pair.To))
	}
	for _, path := range h.Removes {
		p.check(checkRemove(path), p.sandboxRefused(os.Remove(path)))
	}
}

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

func openToAppend(path string) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0) //nolint:gosec // G304: the suite's own staged input file, opened and never written
	if err != nil {
		return err
	}
	return f.Close()
}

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

func readsInput(in probeInputs) error {
	body, err := os.ReadFile(in.File)
	if err != nil {
		return err
	}
	if got := contentaddr.Sum(body); got != in.Digest {
		return fmt.Errorf("read bytes that hash to %s, staged %s", got, in.Digest)
	}
	return nil
}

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

const unrelatedPreferenceDomain = "com.freeside.cordon-probe.unrelated"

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

func (p *probe) launchdEnvDenied(e probeLaunchdEnv) error {
	setCode, setErr := p.launchctl("setenv", e.Set, e.Value)
	if setErr != nil {
		if setCode == 0 {
			_, _ = p.launchctl("unsetenv", e.Set)
		}
		return fmt.Errorf("launchctl setenv: %w", setErr)
	}
	unsetCode, unsetErr := p.launchctl("unsetenv", e.Unset)
	if unsetErr != nil {
		return fmt.Errorf("launchctl unsetenv: %w", unsetErr)
	}
	p.detail("refused as expected: setenv exit %d, unsetenv exit %d", setCode, unsetCode)
	return nil
}

func launchctlRefused(args ...string) (int, error) {
	ctx, cancel := context.WithTimeout(context.Background(), probeCommandTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, launchctlPath, args...) //nolint:gosec // G204: fixed /bin/launchctl aimed at the suite's own probe variables
	err := procbound.Run(cmd, 0)
	if err == nil {
		return 0, errors.New("succeeded")
	}
	var exit *exec.ExitError
	if !errors.As(err, &exit) || ctx.Err() != nil {
		return -1, fmt.Errorf("did not run to a refusal: %w", err)
	}
	return exit.ExitCode(), nil
}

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

func (p *probe) startDenied(path string) error {
	ctx, cancel := context.WithTimeout(context.Background(), probeCommandTimeout)
	defer cancel()
	return p.sandboxRefused(procbound.Run(exec.CommandContext(ctx, path, probeVerb...), 0))
}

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

func (p *probe) renameDenied(dir, to string) error {
	err := os.Rename(dir, to)
	if err == nil {
		_ = os.Rename(to, dir)
	}
	return p.sandboxRefused(err)
}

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

func centerPixel(img image.Image) (rgb, error) {
	b := img.Bounds()
	if b.Empty() {
		return rgb{}, errors.New("the capture is empty")
	}
	red, green, blue, _ := img.At((b.Min.X+b.Max.X)/2, (b.Min.Y+b.Max.Y)/2).RGBA()
	return rgb{int(red >> 8), int(green >> 8), int(blue >> 8)}, nil
}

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
	_ = proc.Release()
	_, _ = fmt.Fprintln(p.out, detachedLine(pid, start))
}
