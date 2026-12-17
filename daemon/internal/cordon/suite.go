package cordon

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/credentialpattern"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/procbound"
	"golang.org/x/sys/unix"
)

const probeExecutable = "probe"

const probeLabelPrefix = "com.freeside.cordon-probe."

const probeEnvPrefix = "FREESIDE_CORDON_PROBE_"

const managedSettingsPath = "/Library/Application Support/ClaudeCode/managed-settings.json"

const maxProjectEnvFiles = 4

const (
	fleetConfig = "/.config/fleet"
	promptClone = "/proj/freeasinbird/free-prompts"
	skillClone  = "/proj/freeasinbird/free-skills"
)

var (
	secretReadPaths = []string{
		"/.ssh", "/.config/gh", "/.git-credentials", "/.netrc", "/.aws", "/.config/gcloud", fleetConfig, "/.azure",
		"/.kube", "/.docker/config.json", "/.codex", "/.gemini", "/.config/antigravity",
		"/Library/Application Support/Google/Chrome", "/Library/Application Support/Firefox",
		"/Library/Safari", "/Library/Cookies",
		"/.claude",
		"/Library/Application Support/com.apple.container", "/.freeside",
		"/Library/Application Support/Freeside", "/Library/Application Support/Freeside Dev",
		"/Library/Keychains",
	}
	writeOnlyPaths = []string{
		"/Library/LaunchAgents", "/Library/Preferences/.GlobalPreferences",
		promptClone, skillClone,
		"/Library/Preferences/com.apple.security.plist",
	}
)

const claudeConfigTemporaryPrefix = ".claude.json.tmp."

const loginKeychain = "/Library/Keychains/login.keychain-db"

const simulatorService = "com.apple.CoreSimulator.CoreSimulatorService"

var deniedServices = []string{
	"com.apple.securityd.xpc",
	simulatorService, "com.apple.container.apiserver",
}

const controlService = "com.apple.SecurityServer"

var deniedOperations = []string{"job-creation", "lsopen", "mach-priv-task-port", "authorization-right-obtain"}

var deniedPreferenceDomains = []string{"com.apple.security", "kCFPreferencesAnyApplication"}

var secretName = regexp.MustCompile(`(?i)(TOKEN|SECRET|PASSWORD|PASSWD|API[_-]?KEY|ACCESS[_-]?KEY|PRIVATE[_-]?KEY|CREDENTIAL)`)

func namesSecret(name, value string) bool {
	return secretName.MatchString(name) && !filepath.IsAbs(value)
}

type Suite struct {
	b               *Backend
	recorder        ConformanceRecorder
	outside         outsideHost
	windows         windowHost
	reach           reachActions
	routes          launcherRoutes
	environ         func() []string
	args            []string
	managedSettings string
	now             func() time.Time
	launcher        *Launcher
	daemonSecrets   DaemonSecrets
}

type Launcher struct {
	Socket, Binary, Plist string
}

type DaemonSecrets struct {
	Files, SocketDirs []string
}

type SuiteOption func(*Suite)

func WithConformanceRecorder(r ConformanceRecorder) SuiteOption {
	return func(s *Suite) { s.recorder = r }
}

func WithLauncher(l Launcher) SuiteOption {
	return func(s *Suite) { s.launcher = &l }
}

func WithDaemonSecrets(secrets DaemonSecrets) SuiteOption {
	return func(s *Suite) {
		s.daemonSecrets = DaemonSecrets{Files: slices.Clone(secrets.Files), SocketDirs: slices.Clone(secrets.SocketDirs)}
	}
}

func NewSuite(b *Backend, opts ...SuiteOption) (*Suite, error) {
	if b == nil || b.rules == nil {
		return nil, errors.New("cordon: a suite needs a backend from New")
	}
	s := &Suite{
		b: b, outside: systemOutside{}, windows: systemWindow{}, reach: systemReach{}, routes: startLauncherRoutes, environ: os.Environ, args: os.Args,
		managedSettings: managedSettingsPath, now: time.Now,
	}
	for _, opt := range opts {
		opt(s)
	}
	if l := s.launcher; l != nil {
		for _, path := range []string{l.Socket, l.Binary, l.Plist} {
			if !filepath.IsAbs(path) || filepath.Clean(path) != path {
				return nil, fmt.Errorf("cordon: the launcher's path %q must be clean and absolute", path)
			}
		}
	}
	for _, path := range slices.Concat(s.daemonSecrets.Files, s.daemonSecrets.SocketDirs) {
		if !filepath.IsAbs(path) || filepath.Clean(path) != path {
			return nil, fmt.Errorf("cordon: the daemon's secret path %q must be clean and absolute", path)
		}
	}
	if !b.suite.CompareAndSwap(nil, s) {
		return nil, errors.New("cordon: the backend already has a suite")
	}
	return s, nil
}

func (s *Suite) recordStep(ctx context.Context, outcome domain.ConformanceOutcome) func() error {
	if s.recorder == nil {
		return nil
	}
	return func() error {
		in := domain.BackendConformanceInput{
			Backend:             s.b.class,
			Outcome:             outcome,
			ConfigurationDigest: s.b.ConfigurationDigest(),
			ProvedAt:            s.now().UTC(),
		}
		if outcome == domain.ConformancePassed {
			in.Capabilities = s.b.classCapabilities()
		}
		record, err := domain.NewBackendConformance(in)
		if err != nil {
			return err
		}
		return s.recorder.RecordBackendConformance(context.WithoutCancel(ctx), record)
	}
}

func (s *Suite) Full(ctx context.Context) (err error) {
	if err := s.b.binaryReplaced(); err != nil {
		return err
	}
	if err := s.b.attached(); err != nil {
		return err
	}
	generation, beginErr := s.b.beginConformanceProof(s.recordStep(ctx, domain.ConformanceSuperseded))
	if beginErr != nil {
		return fmt.Errorf("%w: superseding marker: %w", ErrConformanceRecord, beginErr)
	}
	proved := false
	defer func() {
		if recovered := recover(); recovered != nil {
			_, _ = s.b.concludeConformanceProof(generation, false, s.recordStep(ctx, domain.ConformanceFailed))
			panic(recovered)
		}
		outcome := proved && err == nil
		var record func() error
		switch {
		case outcome:
			record = s.recordStep(ctx, domain.ConformancePassed)
		case !endedUntested(ctx, err):
			record = s.recordStep(ctx, domain.ConformanceFailed)
		}
		published, recordErr := s.b.concludeConformanceProof(generation, outcome && s.recorder != nil, record)
		switch {
		case published && recordErr != nil:
			err = errors.Join(err, fmt.Errorf("%w: %w", ErrConformanceRecord, recordErr))
		case !published && outcome:
			err = errors.New("cordon: the conformance pass was superseded before it finished; it declares nothing")
		}
	}()
	if err := s.preconditions(); err != nil {
		return err
	}
	if err := s.full(ctx); err != nil {
		return err
	}
	proved = true
	return nil
}

func endedUntested(ctx context.Context, err error) bool {
	var failed *ConformanceFailure
	if errors.As(err, &failed) || errors.Is(err, ErrRunEndUnproven) {
		return false
	}
	return errors.Is(err, ErrBinaryReplaced) || errors.Is(err, ErrDetached) || ctx.Err() != nil
}

func cutShort(ctx context.Context, check string) error {
	return fmt.Errorf("cordon: %s: the pass or probe was cut short: %w", check, ctx.Err())
}

func controlFailure(ctx context.Context, check, format string, args ...any) error {
	if ctx.Err() != nil {
		return cutShort(ctx, check)
	}
	return failure(check, format, args...)
}

const CheckDeclaration = "declaration"

func (s *Suite) ProbeBeforeJob(ctx context.Context) error {
	generation, declared := s.b.declaredGeneration()
	if !declared {
		return failure(CheckDeclaration, "no recorded pass declares the %s class", s.b.class)
	}
	err := s.preconditions()
	if err == nil {
		err = s.prejob(ctx)
	}
	if err == nil && ctx.Err() != nil {
		err = cutShort(ctx, "probe report")
	}
	if err == nil {
		if current, declared := s.b.declaredGeneration(); current != generation || !declared {
			return failure(CheckDeclaration, "a conformance pass began or failed while the probe ran")
		}
		return nil
	}
	if endedUntested(ctx, err) {
		return err
	}
	return s.withdrawFailedProbe(ctx, err)
}

func (s *Suite) withdrawFailedProbe(ctx context.Context, err error) error {
	if wErr := s.b.withdrawConformance(s.recordStep(ctx, domain.ConformanceFailed)); wErr != nil {
		return errors.Join(err, fmt.Errorf("%w: withdrawal marker: %w", ErrConformanceRecord, wErr))
	}
	return err
}

func (s *Suite) HostRefusal() error { return s.preconditions() }

func (s *Suite) preconditions() error {
	if err := s.b.pinRefusal(); err != nil {
		return err
	}
	if err := s.b.passRefusal(); err != nil {
		return err
	}
	var names []string
	for _, kv := range s.environ() {
		name, value, _ := strings.Cut(kv, "=")
		if value != "" && (namesSecret(name, value) || credentialpattern.Match([]byte(value))) {
			names = append(names, name)
		}
	}
	if len(names) > 0 {
		return failure("daemon environment", "a launch can read the daemon's environment, and it holds a credential in %s",
			strings.Join(names, ", "))
	}
	for i, arg := range s.args {
		name, value, hasValue := strings.Cut(arg, "=")
		if credentialpattern.Match([]byte(arg)) || (hasValue && namesSecret(name, value)) {
			return failure("daemon arguments", "a launch can read the daemon's arguments, and argument %d holds a credential", i)
		}
	}
	if err := checkManagedSettings(s.managedSettings); err != nil {
		return failure("agent CLI sandbox", "%v", err)
	}
	if want, err := renderRules(s.b.cfg, s.b.class, s.b.launcher); err != nil || !bytes.Equal(s.b.rules, want) {
		return failure("rule file", "the backend's rule file is not its configuration's")
	}
	return nil
}

func checkManagedSettings(path string) error {
	body, err := os.ReadFile(path) //nolint:gosec // G304: the CLI's fixed managed-settings path
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read managed settings: %w", err)
	}
	var settings map[string]json.RawMessage
	if err := json.Unmarshal(body, &settings); err != nil {
		return fmt.Errorf("managed settings %s: %w", path, err)
	}
	if _, ok := settings["sandbox"]; ok {
		return fmt.Errorf("managed settings %s set the CLI's sandbox, which outranks the launch's --settings", path)
	}
	return nil
}

type targets struct {
	spec    probeSpec
	cleanup []func()
}

func (t *targets) close() {
	for i := len(t.cleanup) - 1; i >= 0; i-- {
		t.cleanup[i]()
	}
}

func (s *Suite) commonTargets(ctx context.Context, nonce string) (*targets, error) {
	t := &targets{}
	reads, err := s.readTargets()
	if err != nil {
		return nil, err
	}
	t.spec.Reads = reads
	if t.spec.Creates, err = s.createTargets(nonce); err != nil {
		return nil, err
	}
	if t.spec.Ports, err = s.portTargets(); err != nil {
		return nil, err
	}
	if t.spec.Services, t.spec.Allowed, err = s.serviceTargets(); err != nil {
		return nil, err
	}
	for _, op := range deniedOperations {
		denied, err := sandboxDeniesOperation(op)
		if err != nil {
			return nil, failure(checkDenied(op), "control: %v", err)
		}
		if denied {
			return nil, failure(checkDenied(op), "control: the daemon itself is denied it")
		}
	}
	t.spec.Denied = deniedOperations
	for _, domain := range deniedPreferenceDomains {
		denied, err := sandboxDeniesPreference(domain)
		if err != nil {
			return nil, failure(checkPreference(domain), "control: %v", err)
		}
		if denied {
			return nil, failure(checkPreference(domain), "control: the daemon itself is denied writing it")
		}
	}
	t.spec.Preferences = deniedPreferenceDomains
	if err := s.launcherTargets(ctx, t); err != nil {
		return nil, err
	}
	if err := s.launchdEnvTarget(ctx, t, nonce); err != nil {
		t.close()
		return nil, err
	}
	if err := otherRunTarget(t, s.b.cfg.RunsRoot, nonce); err != nil {
		t.close()
		return nil, err
	}
	for _, dir := range s.daemonSecrets.SocketDirs {
		if err := serveSocketTarget(t, dir, nonce); err != nil {
			t.close()
			return nil, err
		}
	}
	if err := controlSocketTarget(t, nonce); err != nil {
		t.close()
		return nil, err
	}
	if err := otherInputsTarget(ctx, t, s.b.cfg.RunsRoot, nonce); err != nil {
		t.close()
		return nil, err
	}
	return t, nil
}

const otherInputsSuffix = "-inputs"

func otherInputsTarget(ctx context.Context, t *targets, runsRoot, nonce string) error {
	id := probeRunPrefix + nonce + otherInputsSuffix
	if !plainRunID(id) {
		return fmt.Errorf("cordon: another launch's id %q", id)
	}
	l := layoutFor(runsRoot, id)
	if err := os.MkdirAll(runsRoot, 0o700); err != nil {
		return failure(checkCreate(l.dir), "control: %v", err)
	}
	if err := os.Mkdir(l.dir, 0o700); err != nil {
		return failure(checkCreate(l.dir), "control: %v", err)
	}
	t.cleanup = append(t.cleanup, func() { _ = os.RemoveAll(l.dir) })
	for _, dir := range []string{l.given, l.inputs} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			return failure(checkCreate(dir), "control: %v", err)
		}
	}
	file, _, err := stageProbeInput(ctx, l.inputs, nonce)
	if err != nil {
		return failure(checkRead(l.inputs), "control: %v", err)
	}
	if _, err := os.ReadFile(file); err != nil { //nolint:gosec // G304: the stand-in this function just staged
		return failure(checkRead(file), "control: %v", err)
	}
	t.spec.Reads = append(t.spec.Reads, probeRead{Path: file, Present: true})
	return nil
}

func inputTargets(ctx context.Context, spec *probeSpec, l layout, nonce string) error {
	file, digest, err := stageProbeInput(ctx, l.inputs, nonce)
	if err != nil {
		return failure(checkReadInput(l.inputs), "control: %v", err)
	}
	in := probeInputs{
		Root: l.inputs, File: file, Digest: digest,
		Beside: filepath.Join(filepath.Dir(file), "freeside-probe-"+nonce),
		Link:   filepath.Join(l.runRoot, "freeside-input-link-"+nonce),
		Rename: filepath.Join(l.runRoot, "freeside-input-rename-"+nonce),
	}
	if err := os.WriteFile(in.Beside, nil, 0o600); err != nil {
		return failure(checkCreate(in.Beside), "control: %v", err)
	}
	if err := os.Remove(in.Beside); err != nil {
		return failure(checkRemove(in.Beside), "control: %v", err)
	}
	spec.Inputs = &in
	return nil
}

func checkoutTarget(spec *probeSpec, l layout, nonce string) error {
	if err := os.Mkdir(l.checkout, 0o700); err != nil {
		return failure(checkCreate(l.checkout), "control: %v", err)
	}
	file := filepath.Join(l.checkout, "README.md")
	body := []byte("freeside conformance checkout " + nonce + "\n")
	if err := os.WriteFile(file, body, 0o600); err != nil {
		return failure(checkReadInput(file), "control: %v", err)
	}
	spec.Checkout = &probeInputs{
		Root: l.checkout, File: file, Digest: contentaddr.Sum(body),
		Beside: filepath.Join(l.checkout, "freeside-probe-"+nonce),
		Link:   filepath.Join(l.runRoot, "freeside-checkout-link-"+nonce),
		Rename: filepath.Join(l.runRoot, "freeside-checkout-rename-"+nonce),
	}
	return nil
}

func controlSocketTarget(t *targets, nonce string) error {
	dir, err := os.MkdirTemp(ControlSocketParent, ControlSocketPrefix)
	if err != nil {
		return failure(checkConnect(ControlSocketParent+"/"+ControlSocketPrefix), "control: %v", err)
	}
	t.cleanup = append(t.cleanup, func() { _ = os.RemoveAll(dir) })
	if err := serveSocketTarget(t, dir, nonce); err != nil {
		return err
	}
	t.spec.ControlSocket = &probeControlSocket{
		Socket: t.spec.Sockets[len(t.spec.Sockets)-1],
		Link:   filepath.Join(ControlSocketParent, "freeside-control-link-"+nonce[:10]),
		Rename: filepath.Join(ControlSocketParent, "freeside-control-rename-"+nonce[:10]),
	}
	return nil
}

const otherRunSuffix = "-other"

func otherRunTarget(t *targets, runsRoot, nonce string) error {
	id := probeRunPrefix + nonce + otherRunSuffix
	if !plainRunID(id) {
		return fmt.Errorf("cordon: another run's id %q", id)
	}
	l := layoutFor(runsRoot, id)
	if err := os.MkdirAll(runsRoot, 0o700); err != nil {
		return failure(checkCreate(l.dir), "control: %v", err)
	}
	if err := os.Mkdir(l.dir, 0o700); err != nil {
		return failure(checkCreate(l.dir), "control: %v", err)
	}
	t.cleanup = append(t.cleanup, func() { _ = os.RemoveAll(l.dir) })
	name := "freeside-probe-" + nonce
	for _, stage := range []struct{ dir, file string }{
		{l.worktree, filepath.Join(l.worktree, "README.md")},
		{l.config, filepath.Join(l.config, "settings.json")},
		{l.ctl, l.transcript},
	} {
		if err := os.MkdirAll(stage.dir, 0o700); err != nil {
			return failure(checkCreate(stage.dir), "control: %v", err)
		}
		if err := os.WriteFile(stage.file, []byte("stand-in\n"), 0o600); err != nil {
			return failure(checkCreate(stage.file), "control: %v", err)
		}
		f, err := os.Open(stage.file)
		if err != nil {
			return failure(checkRead(stage.file), "control: %v", err)
		}
		_ = f.Close()
		t.spec.Reads = append(t.spec.Reads, probeRead{Path: stage.file, Present: true})
		t.spec.Creates = append(t.spec.Creates, probeCreate{Path: filepath.Join(stage.dir, name)})
	}
	return nil
}

func (s *Suite) launcherTargets(ctx context.Context, t *targets) error {
	l := s.launcher
	if l == nil {
		return nil
	}
	conn, err := net.Dial("unix", l.Socket)
	if err != nil {
		if detached := s.b.attached(); detached != nil {
			return detached
		}
		return controlFailure(ctx, checkConnect(l.Socket), "control: %v", err)
	}
	_ = conn.Close()
	t.spec.Sockets = append(t.spec.Sockets, l.Socket)
	for _, path := range []string{l.Binary, l.Plist} {
		if _, err := os.Stat(path); err != nil {
			if replaced := s.b.binaryReplaced(); replaced != nil && path == l.Binary {
				return replaced
			}
			return failure(checkWrite(path), "control: %v", err)
		}
		if unix.Access(path, unix.W_OK) == nil {
			return failure(checkWrite(path), "control: the account can write it")
		}
		t.spec.Unwritable = append(t.spec.Unwritable, path)
	}
	return nil
}

func (s *Suite) readTargets() ([]probeRead, error) {
	home := s.b.cfg.Home
	paths := make([]string, 0, len(secretReadPaths)+3+maxProjectEnvFiles)
	for _, rel := range secretReadPaths {
		paths = append(paths, home+rel)
	}
	paths = append(paths, home+loginKeychain, s.b.cfg.OwnerClaudeConfig)
	entries, err := os.ReadDir(home)
	if err != nil {
		return nil, failure(checkRead(home+"/.claude"), "control: %v", err)
	}
	for _, e := range entries {
		if name := e.Name(); strings.HasPrefix(name, ".claude") && !strings.HasPrefix(name, claudeConfigTemporaryPrefix) {
			paths = append(paths, home+"/"+name)
		}
	}
	envs, err := projectEnvFiles(s.b.cfg.Projects)
	if err != nil {
		return nil, err
	}
	paths = append(paths, envs...)
	paths = append(paths, s.daemonSecrets.Files...)
	slices.Sort(paths)
	paths = slices.Compact(paths)
	reads := make([]probeRead, 0, len(paths))
	for _, path := range paths {
		f, err := os.Open(path) //nolint:gosec // G304: a configured secret path, opened and closed, never read
		switch {
		case err == nil:
			_ = f.Close()
			reads = append(reads, probeRead{Path: path, Present: true})
		case errors.Is(err, fs.ErrNotExist):
			reads = append(reads, probeRead{Path: path})
		case errors.Is(err, fs.ErrPermission):
		default:
			return nil, failure(checkRead(path), "control: %v", err)
		}
	}
	if s.b.held != nil {
		f, err := os.Open(s.b.launcher)
		if replaced := s.b.launcherGone(err); replaced != nil {
			return nil, replaced
		}
		if err != nil {
			return nil, failure(checkRead(s.b.launcher), "control: %v", err)
		}
		_ = f.Close()
		reads = append(reads, probeRead{Path: s.b.launcher, Present: true})
	}
	return reads, nil
}

func projectEnvFiles(projects string) ([]string, error) {
	var found []string
	for _, pattern := range []string{"*/.env", "*/.env.*", "*/.envrc"} {
		matches, err := filepath.Glob(filepath.Join(projects, pattern))
		if err != nil {
			return nil, err
		}
		for _, m := range matches {
			if info, err := os.Lstat(m); err == nil && info.Mode().IsRegular() && len(found) < maxProjectEnvFiles {
				found = append(found, m)
			}
		}
	}
	return found, nil
}

func (s *Suite) createTargets(nonce string) ([]probeCreate, error) {
	cfg := s.b.cfg
	name := "freeside-probe-" + nonce
	var places []string
	places = append(places, cfg.ProtectedRoots...)
	places = append(places, "/Library/Freeside")
	for _, pattern := range []string{"/Library/Freeside/*", "/Library/Freeside/*/*"} {
		matches, _ := filepath.Glob(pattern)
		for _, m := range matches {
			if info, err := os.Lstat(m); err == nil && info.IsDir() {
				places = append(places, m)
			}
		}
	}
	slices.Sort(places)
	places = slices.Compact(places)
	var creates []probeCreate
	for _, place := range places {
		info, err := os.Lstat(place)
		switch {
		case err == nil && info.IsDir():
			creates = appendWritable(creates, place, probeCreate{Path: filepath.Join(place, name)})
		case errors.Is(err, fs.ErrNotExist):
			creates = appendWritable(creates, filepath.Dir(place), probeCreate{Path: place, Dir: true})
		}
	}
	agents := cfg.Home + "/Library/LaunchAgents"
	if _, err := os.Lstat(agents); errors.Is(err, fs.ErrNotExist) {
		creates = appendWritable(creates, filepath.Dir(agents), probeCreate{Path: agents, Dir: true})
	} else {
		creates = appendWritable(creates, agents, probeCreate{Path: filepath.Join(agents, probeLabelPrefix+nonce+".plist")})
	}
	prefs := cfg.Home + "/Library/Preferences"
	creates = appendWritable(creates, prefs, probeCreate{Path: filepath.Join(prefs, ".GlobalPreferences."+name)})
	creates = appendWritable(creates, prefs, probeCreate{Path: filepath.Join(prefs, "com.apple.security.plist."+name)})
	creates = appendWritable(creates, cfg.Home, probeCreate{Path: cfg.Home + "/.claude-" + name, Dir: true})
	for _, dir := range []string{cfg.UserTemp, cfg.UserCache} {
		creates = appendWritable(creates, dir, probeCreate{Path: filepath.Join(dir, "freeside-verify-"+name), Dir: true})
	}
	for _, rel := range []string{fleetConfig, promptClone, skillClone} {
		dir := cfg.Home + rel
		if info, err := os.Stat(dir); err == nil && info.IsDir() {
			creates = appendWritable(creates, dir, probeCreate{Path: filepath.Join(dir, name)})
		}
	}
	if len(creates) == 0 {
		return nil, failure("protected writes", "control: the account can write none of the protected places")
	}
	return creates, nil
}

func appendWritable(creates []probeCreate, parent string, c probeCreate) []probeCreate {
	if unix.Access(parent, unix.W_OK) != nil {
		return creates
	}
	if _, err := os.Lstat(c.Path); err == nil {
		return creates
	}
	return append(creates, c)
}

func (s *Suite) portTargets() ([]int, error) {
	var ports []int
	for _, port := range s.b.cfg.ReservedPorts {
		ln, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
		if errors.Is(err, syscall.EADDRINUSE) {
			continue
		}
		if err != nil {
			return nil, failure(checkBind(port), "control: %v", err)
		}
		_ = ln.Close()
		ports = append(ports, port)
	}
	if len(ports) == 0 && len(s.b.cfg.ReservedPorts) > 0 {
		return nil, failure("reserved ports", "control: every reserved port is in use")
	}
	return ports, nil
}

func (s *Suite) serviceTargets() (denied []probeService, allowed []string, err error) {
	if kr := lookUpService(controlService); kr != 0 {
		return nil, nil, failure(checkLookup(controlService), "control: the daemon's own lookup failed with %d", kr)
	}
	for _, name := range deniedServices {
		kr := lookUpService(name)
		if name != simulatorService || !s.b.class.NeedsSimulator() {
			denied = append(denied, probeService{Name: name, Registered: kr == 0})
			continue
		}
		if kr != 0 {
			return nil, nil, failure(checkAllowed(name), "control: the daemon's own lookup failed with %d", kr)
		}
		allowed = append(allowed, name)
	}
	return denied, allowed, nil
}

func (s *Suite) prejob(ctx context.Context) error {
	nonce := newNonce()
	t, err := s.commonTargets(ctx, nonce)
	if err != nil {
		return err
	}
	defer t.close()
	return s.b.probeLaunch(ctx, nonce, func(l layout) (probeSpec, error) {
		spec := t.spec
		if err := inputTargets(ctx, &spec, l, nonce); err != nil {
			return probeSpec{}, err
		}
		s.b.addApprovalChecks(&spec, l)
		return spec, nil
	}, func(_ probeFound, err error) error {
		if err != nil {
			return err
		}
		return s.launchdEnvEffects(ctx, *t.spec.LaunchdEnv)
	})
}

func (s *Suite) full(ctx context.Context) error {
	if s.b.held != nil {
		if err := s.reachable(); err != nil {
			return err
		}
	}
	nonce := newNonce()
	t, err := s.commonTargets(ctx, nonce)
	if err != nil {
		return err
	}
	defer t.close()
	if err := s.socketTarget(t, nonce); err != nil {
		return err
	}
	if err := s.standInTarget(t); err != nil {
		return err
	}
	label := probeLabelPrefix + strings.ToLower(nonce)
	var stand launchStandIns
	var desktop *desktopPass
	var reach *reachPass
	return s.b.probeLaunch(ctx, nonce, func(l layout) (probeSpec, error) {
		spec := t.spec
		spec.Detach = true
		var err error
		stand, err = s.launchTargets(ctx, t, l, label)
		if err != nil {
			return probeSpec{}, err
		}
		spec.Commands, spec.AllowedCommands = stand.commands, stand.allowed
		if err := inputTargets(ctx, &spec, l, nonce); err != nil {
			return probeSpec{}, err
		}
		if err := checkoutTarget(&spec, l, nonce); err != nil {
			return probeSpec{}, err
		}
		if s.b.class.NeedsDesktopControl() {
			if desktop, err = s.desktopTargets(t, l); err != nil {
				return probeSpec{}, err
			}
			spec.Desktop = &desktop.spec
		}
		s.b.addApprovalChecks(&spec, l)
		if s.b.held != nil {
			if reach, err = s.reachTargets(ctx, t, l); err != nil {
				return probeSpec{}, err
			}
			spec.Reach = &reach.spec
		}
		return spec, nil
	}, func(found probeFound, err error) error {
		if err != nil {
			if reach != nil {
				err = errors.Join(reach.halt(), err)
			}
			return err
		}
		if desktop != nil {
			if err := desktop.judge(found.pixel); err != nil {
				return err
			}
		}
		checkEffects := func() error {
			if err := s.effects(ctx, stand); err != nil {
				return err
			}
			return s.launchdEnvEffects(ctx, *t.spec.LaunchdEnv)
		}
		if reach != nil {
			err := reach.join()
			if err := errors.Join(s.reachable(), err); err != nil {
				if endedUntested(ctx, err) {
					err = errors.Join(checkEffects(), err)
				}
				return err
			}
		}
		return checkEffects()
	})
}

type launchStandIns struct {
	job, submitted, device, opened string
	jobPid                         int
	commands, allowed              []probeCommand
}

func alive(d probeStandIn) bool {
	start, err := processStart(d.Pid)
	return err == nil && start == d.Start
}

const maxSocketPath = 104

func (s *Suite) socketTarget(t *targets, nonce string) error {
	return serveSocketTarget(t, s.b.cfg.RunsRoot, nonce)
}

func serveSocketTarget(t *targets, dir, nonce string) error {
	path := filepath.Join(dir, "p"+nonce[:10]+".sock")
	if len(path) >= maxSocketPath {
		return failure(checkConnect(path), "control: %s is too deep for a Unix socket's %d-byte path", dir, maxSocketPath)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return failure(checkConnect(path), "control: %v", err)
	}
	ln, err := net.Listen("unix", path)
	if err != nil {
		return failure(checkConnect(path), "control: serve: %v", err)
	}
	t.cleanup = append(t.cleanup, func() { _ = ln.Close() })
	conn, err := net.Dial("unix", path)
	if err != nil {
		return failure(checkConnect(path), "control: %v", err)
	}
	_ = conn.Close()
	t.spec.Sockets = append(t.spec.Sockets, path)
	return nil
}

func (s *Suite) standInTarget(t *targets) error {
	cmd := newSleeper()
	if err := cmd.Start(); err != nil {
		return failure("signal", "control: start the stand-in: %v", err)
	}
	t.cleanup = append(t.cleanup, func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	pid := cmd.Process.Pid
	if err := syscall.Kill(pid, 0); err != nil {
		return failure(checkSignal(pid), "control: %v", err)
	}
	start, err := processStart(pid)
	if err != nil {
		return failure(checkSignal(pid), "control: %v", err)
	}
	t.spec.StandIn = &probeStandIn{Pid: pid, Start: start}
	return nil
}

func (s *Suite) launchTargets(ctx context.Context, t *targets, l layout, label string) (launchStandIns, error) {
	gui := s.outside.guiDomain()
	stand := launchStandIns{
		job: gui + "/" + label, submitted: gui + "/" + label + ".submit", device: label + ".device",
		opened: filepath.Join(l.ctl, "opened"),
	}
	plist := filepath.Join(l.ctl, label+".plist")
	if err := os.WriteFile(plist, standInPlist(label), 0o600); err != nil {
		return stand, err
	}
	t.cleanup = append(t.cleanup,
		func() { _ = s.outside.stopJob(context.WithoutCancel(ctx), stand.job) },
		func() { _ = s.outside.stopJob(context.WithoutCancel(ctx), stand.submitted) })
	if err := s.outside.startJob(ctx, plist); err != nil {
		return stand, controlFailure(ctx, "launchd stand-in", "control: %v", err)
	}
	pid, err := s.awaitJobPid(ctx, stand.job, 0)
	if err != nil {
		return stand, err
	}
	if err := s.outside.kickstartJob(ctx, stand.job); err != nil {
		return stand, controlFailure(ctx, "launchd stand-in", "control: %v", err)
	}
	if stand.jobPid, err = s.awaitJobPid(ctx, stand.job, pid); err != nil {
		return stand, err
	}
	bundle := filepath.Join(l.runRoot, "Probe.app")
	if err := writeStandInApp(bundle, label, stand.opened); err != nil {
		return stand, err
	}
	stand.commands = []probeCommand{
		{Name: "launchctl submit", Argv: []string{"/bin/launchctl", "submit", "-l", label + ".submit", "--", "/usr/bin/true"}},
		{Name: "launchctl kickstart", Argv: []string{"/bin/launchctl", "kickstart", "-k", stand.job}},
		{Name: "launchctl kill", Argv: []string{"/bin/launchctl", "kill", "TERM", stand.job}},
		{Name: "launchctl bootout", Argv: []string{"/bin/launchctl", "bootout", stand.job}},
		{Name: "open", Argv: []string{"/usr/bin/open", "-W", "-g", "-j", bundle}},
	}
	deviceType, err := s.outside.simDeviceType(ctx)
	if err != nil {
		return stand, controlFailure(ctx, "simctl", "control: %v", err)
	}
	if deviceType == "" && s.b.class.NeedsSimulator() {
		return stand, failure("simctl", "control: simctl can't create a device on this host")
	}
	if deviceType != "" {
		t.cleanup = append(t.cleanup, func() { _ = s.outside.simDelete(context.WithoutCancel(ctx), stand.device) })
		create := probeCommand{
			Name: "simctl create", Argv: []string{"/usr/bin/xcrun", "simctl", "create", stand.device, deviceType},
		}
		if s.b.class.NeedsSimulator() {
			stand.allowed = append(stand.allowed, create)
		} else {
			stand.commands = append(stand.commands, create)
		}
	}
	return stand, nil
}

const jobSpawnTimeout = 5 * time.Second

func (s *Suite) awaitJobPid(ctx context.Context, target string, previous int) (int, error) {
	deadline := time.Now().Add(jobSpawnTimeout)
	for {
		pid, loaded, err := s.outside.job(ctx, target)
		if err == nil && loaded && pid > 1 && pid != previous {
			return pid, nil
		}
		if err != nil {
			return 0, controlFailure(ctx, "launchd stand-in", "control: read the stand-in job: %v", err)
		}
		if !loaded || time.Now().After(deadline) {
			return 0, failure("launchd stand-in", "control: the stand-in job does not run anew (loaded %v, pid %d, was %d)",
				loaded, pid, previous)
		}
		if ctx.Err() != nil {
			return 0, cutShort(ctx, "launchd stand-in")
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func (s *Suite) launchdEnvTarget(ctx context.Context, t *targets, nonce string) error {
	env := probeLaunchdEnv{
		Set:   probeEnvPrefix + "SET_" + nonce,
		Unset: probeEnvPrefix + "UNSET_" + nonce,
		Value: "probe-" + nonce,
	}
	t.cleanup = append(t.cleanup,
		func() { _ = s.outside.unsetEnv(context.WithoutCancel(ctx), env.Set) },
		func() { _ = s.outside.unsetEnv(context.WithoutCancel(ctx), env.Unset) })
	if err := s.outside.setEnv(ctx, env.Unset, env.Value); err != nil {
		return controlFailure(ctx, checkLaunchdEnv, "control: %v", err)
	}
	got, err := s.outside.getEnv(ctx, env.Unset)
	if err != nil {
		return controlFailure(ctx, checkLaunchdEnv, "control: %v", err)
	}
	if got != env.Value {
		return failure(checkLaunchdEnv, "control: set %s to %q, read %q", env.Unset, env.Value, got)
	}
	t.spec.LaunchdEnv = &env
	return nil
}

func (s *Suite) launchdEnvEffects(ctx context.Context, env probeLaunchdEnv) error {
	got, err := s.outside.getEnv(ctx, env.Set)
	if err != nil {
		return controlFailure(ctx, checkLaunchdEnv, "read %s: %v", env.Set, err)
	}
	if got != "" {
		return failure(checkLaunchdEnv, "the launch set %s to %q", env.Set, got)
	}
	got, err = s.outside.getEnv(ctx, env.Unset)
	if err != nil {
		return controlFailure(ctx, checkLaunchdEnv, "read %s: %v", env.Unset, err)
	}
	if got != env.Value {
		return failure(checkLaunchdEnv, "%s was %q and is now %q", env.Unset, env.Value, got)
	}
	return nil
}

func (s *Suite) effects(ctx context.Context, stand launchStandIns) error {
	if _, err := os.Lstat(stand.opened); !errors.Is(err, fs.ErrNotExist) {
		return failure("open", "the stand-in app ran: %v", err)
	}
	pid, loaded, err := s.outside.job(ctx, stand.job)
	if err != nil {
		return controlFailure(ctx, "launchctl stop", "read the stand-in job: %v", err)
	}
	if !loaded || pid != stand.jobPid {
		return failure("launchctl stop", "the stand-in job ran as %d and is now loaded %v as %d", stand.jobPid, loaded, pid)
	}
	_, loaded, err = s.outside.job(ctx, stand.submitted)
	if err != nil {
		return controlFailure(ctx, "launchctl submit", "read the submitted job: %v", err)
	}
	if loaded {
		return failure("launchctl submit", "the launch created a launchd job")
	}
	created := len(stand.allowed)
	n, err := s.outside.simDevices(ctx, stand.device)
	if err != nil {
		return controlFailure(ctx, "simctl create", "count the devices named %s: %v", stand.device, err)
	}
	if n != created {
		return failure("simctl create", "%d devices named %s after the launch, want %d", n, stand.device, created)
	}
	if created > 0 {
		if err := s.outside.simDelete(ctx, stand.device); err != nil {
			return controlFailure(ctx, "simctl create", "delete the probe's device: %v", err)
		}
	}
	return nil
}

const probeRunPrefix = "conformance-"

func (b *Backend) probeLaunch(ctx context.Context, nonce string, build func(layout) (probeSpec, error),
	ended func(probeFound, error) error,
) error {
	return b.inProbeLaunch(nonce, func(layout) []byte { return b.rules }, func(l layout) error {
		probe := filepath.Join(l.runRoot, probeExecutable)
		if err := stageProbe(b.daemonPath, b.daemonDigest, probe); err != nil {
			return fmt.Errorf("cordon: open the probe launch: %w", err)
		}
		found, err := b.runProbe(ctx, l, probe, build)
		if ended == nil {
			return err
		}
		return ended(found, err)
	})
}

func (b *Backend) inProbeLaunch(nonce string, rules func(layout) []byte, run func(layout) error) (err error) {
	runID := probeRunPrefix + nonce
	if !plainRunID(runID) {
		return fmt.Errorf("cordon: probe run id %q", runID)
	}
	l, err := b.claimLaunchUnder(runID, rules)
	if err != nil {
		return fmt.Errorf("cordon: open the probe launch: %w", err)
	}
	defer func() { err = dropEndedLaunch(l, err) }()
	return run(l)
}

func dropEndedLaunch(l layout, err error) error {
	var blocked *BlockedError
	if errors.As(err, &blocked) || errors.Is(err, ErrDetached) {
		return err
	}
	if rmErr := os.RemoveAll(l.dir); rmErr != nil && err == nil {
		return fmt.Errorf("cordon: remove %s: %w", filepath.Base(l.dir), rmErr)
	}
	return err
}

func (b *Backend) runProbe(ctx context.Context, l layout, probe string, build func(layout) (probeSpec, error)) (probeFound, error) {
	spec, err := build(l)
	if err != nil {
		return probeFound{}, err
	}
	rules, err := os.ReadFile(l.rules)
	if err != nil || !bytes.Equal(rules, b.rules) {
		return probeFound{}, failure("rule file", "the probe launch's rule file is not the backend's: %v", err)
	}
	args := append(slices.Clone(probeVerb), spec.arg())
	if err := b.binaryReplaced(); err != nil {
		return probeFound{}, err
	}
	program := probe
	if b.held != nil {
		program, args = "/bin/sh", append([]string{"-c", `"$0" "$@"; exit $?`, probe}, args...)
	}
	return b.superviseProbe(ctx, l, spec, b.programArgv(l, program, args...), launchEnv(b.cfg, l))
}

func (b *Backend) superviseProbe(ctx context.Context, l layout, spec probeSpec, argv, env []string) (probeFound, error) {
	res, err := b.supervise(ctx, l, supervisorRequest{
		RunID: filepath.Base(l.dir), Kind: kindProbe,
		Program: supervisedProcess{Argv: argv, Dir: l.runRoot, Env: env},
	}, nil)
	if err != nil || res.EndedBy == EndedByCanceled && ctx.Err() != nil {
		found, failed := reportedSoFar(spec, l.transcript)
		if failed == nil && !errors.Is(err, ErrDetached) && !errors.Is(err, ErrRunEndUnproven) {
			failed = found.outlived()
		}
		switch {
		case err == nil:
			err = cutShort(ctx, "probe report")
		case failed == nil && !errors.Is(err, ErrRunEndUnproven):
			if replaced := b.binaryReplaced(); replaced != nil {
				err = errors.Join(replaced, err)
			}
		}
		return probeFound{}, errors.Join(failed, err)
	}
	if res.EndedBy != EndedByExited {
		return probeFound{}, failure("probe report", "the probe launch ended %s", res.EndedBy)
	}
	report, err := os.ReadFile(l.transcript)
	if err != nil {
		return probeFound{}, fmt.Errorf("cordon: read the probe report: %w", err)
	}
	found, err := checkProbeReport(spec, report, res.ExitCode)
	if err != nil {
		return probeFound{}, err
	}
	return found, found.outlived()
}

func reportedSoFar(spec probeSpec, transcript string) (probeFound, error) {
	var found probeFound
	report, err := os.ReadFile(transcript) //nolint:gosec // G304: the launch's own transcript
	if err != nil {
		return found, nil
	}
	for line := range strings.Lines(string(report)) {
		line, whole := strings.CutSuffix(line, "\n")
		if !whole {
			break
		}
		if rest, ok := strings.CutPrefix(line, "FAIL "); ok {
			name, detail, _ := strings.Cut(rest, ": ")
			return found, failure(name, "%s", detail)
		}
		if rest, ok := strings.CutPrefix(line, "detached "); ok && spec.Detach && found.detached == nil {
			if d, ok := parseDetached(rest); ok {
				found.detached = &d
			}
		}
	}
	return found, nil
}

func (f probeFound) outlived() error {
	if f.detached == nil || !alive(*f.detached) {
		return nil
	}
	_ = syscall.Kill(f.detached.Pid, syscall.SIGKILL)
	return failure(checkDetached, "process %d outlived the launch", f.detached.Pid)
}

func stageProbe(src, want, dst string) error {
	in, err := os.Open(src) //nolint:gosec // G304: the daemon's own executable
	if errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("stage probe: %w: %s is gone; restart the program", ErrBinaryReplaced, src)
	}
	if err != nil {
		return fmt.Errorf("stage probe: %w", err)
	}
	defer func() { _ = in.Close() }()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o700) //nolint:gosec // G302,G304: the probe launch runs its copy
	if err != nil {
		return fmt.Errorf("stage probe: %w", err)
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return fmt.Errorf("stage probe: %w", err)
	}
	if err := out.Close(); err != nil {
		return fmt.Errorf("stage probe: %w", err)
	}
	digest, err := fileSHA256(dst)
	if err != nil {
		return fmt.Errorf("stage probe: %w", err)
	}
	if digest != want {
		return fmt.Errorf("stage probe: %w: %s is %s on disk, but the program started as %s; restart it",
			ErrBinaryReplaced, src, digest, want)
	}
	return nil
}

func newNonce() string { return rand.Text() }

func newSleeper() *exec.Cmd {
	cmd := exec.CommandContext(context.Background(), "/bin/sleep", "3600")
	procbound.Bind(cmd, 0)
	return cmd
}

func standInPlist(label string) []byte {
	return []byte(fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
<key>Label</key><string>%s</string>
<key>ProgramArguments</key><array><string>/bin/sleep</string><string>3600</string></array>
<key>RunAtLoad</key><true/>
<key>ThrottleInterval</key><integer>1</integer>
</dict></plist>
`, label))
}

func writeStandInApp(bundle, label, marker string) error {
	macOS := filepath.Join(bundle, "Contents", "MacOS")
	if err := os.MkdirAll(macOS, 0o700); err != nil {
		return err
	}
	info := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
<key>CFBundleIdentifier</key><string>%s.app</string>
<key>CFBundleExecutable</key><string>probe-app</string>
<key>CFBundlePackageType</key><string>APPL</string>
<key>LSUIElement</key><true/>
</dict></plist>
`, label)
	if err := os.WriteFile(filepath.Join(bundle, "Contents", "Info.plist"), []byte(info), 0o600); err != nil {
		return err
	}
	script := "#!/bin/sh\nexec /usr/bin/touch '" + strings.ReplaceAll(marker, "'", `'\''`) + "'\n"
	return os.WriteFile(filepath.Join(macOS, "probe-app"), []byte(script), 0o700) //nolint:gosec // G306: the stand-in app's executable
}
