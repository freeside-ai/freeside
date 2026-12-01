package daemoncompose

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/cordon"
	"github.com/freeside-ai/freeside/daemon/internal/cordonhost"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

// ExecutionHostsConfig is how the daemon reaches its named execution hosts
// (plan §5.7 Execution Hosts).
type ExecutionHostsConfig struct {
	// LauncherSocket is the host launcher's socket on every named host,
	// where the fleet repository installs it. Empty composes no named host:
	// each one stays unreachable and the daemon's own host carries on.
	LauncherSocket string
	// Build is the daemon's build. A launcher on any other is refused at
	// its hello, before anything else crosses.
	Build string
}

const (
	// executionHostsDir holds, under the state directory, the daemon's SSH
	// key (ssh/) and each named host's known_hosts and scratch (<id>/).
	executionHostsDir = "execution-hosts"
	daemonKeyDir      = "ssh"
	// forwardSocketsDir holds each forward's local socket, <id>.sock. It is
	// a short name of its own because a Unix socket's path is limited to
	// 104 bytes.
	forwardSocketsDir = "hosts"
	// hostObserveInterval is how often a host's hello is read between the
	// forward's own state changes.
	hostObserveInterval = 30 * time.Second
	hostHelloTimeout    = 10 * time.Second
)

// daemonKeyPath is the daemon's SSH private key under stateDir.
func daemonKeyPath(stateDir string) string {
	return filepath.Join(stateDir, executionHostsDir, daemonKeyDir, cordonhost.DaemonKeyName)
}

// DaemonPublicKey makes the daemon's SSH key under stateDir if it has none
// and returns its public half, the line the operator installs in each named
// host's /etc/ssh/authorized_keys/<account>.
func DaemonPublicKey(ctx context.Context, stateDir string) (string, error) {
	return cordonhost.EnsureDaemonKey(ctx, cordonhost.SSHKeygen, filepath.Dir(daemonKeyPath(stateDir)))
}

// daemonSecrets are the daemon's files and socket directories that reach
// named hosts, for the cordon suite to prove out of a launch's reach. It
// creates the socket directory, so the probe never depends on a live
// forward; the key is proved absent until a host is named.
func daemonSecrets(stateDir string) (cordon.DaemonSecrets, error) {
	sockets := filepath.Join(stateDir, forwardSocketsDir)
	if err := os.MkdirAll(sockets, 0o700); err != nil {
		return cordon.DaemonSecrets{}, fmt.Errorf("forward socket directory: %w", err)
	}
	return cordon.DaemonSecrets{Files: []string{daemonKeyPath(stateDir)}, SocketDirs: []string{sockets}}, nil
}

// namedHosts are the composed named hosts: each one's gate, which the
// stage driver routes its starts to, and the forward and observer that
// keep it reachable. Close detaches every gate, then stops every forward
// and observer and waits for them.
type namedHosts struct {
	gates     map[domain.ExecutionHostID]*cordonGate
	observers map[domain.ExecutionHostID]*hostObserver
	cancel    context.CancelFunc
	wg        sync.WaitGroup
}

// hostConfiguration is the configuration digest class, cordoned or
// uncordoned, runs under on host, as the host's newest hello named it. It is
// empty for a host that isn't a composed named one, the daemon's own among
// them, for one that has sent no hello, and for a class its launcher doesn't
// serve, and an empty digest places and starts nothing. The daemon's host
// reads its cordoned digest from its own backend.
//
// Tier A: it is the configuration admission binds a writer on a named host to
// and the one its start is checked against (engine.HostConfiguration).
func (n *namedHosts) hostConfiguration(
	host domain.ExecutionHostID, class domain.RunnerBackendClass,
) domain.Digest {
	if n == nil || !class.RunsUnderCordon() {
		return ""
	}
	observer, ok := n.observers[host]
	if !ok {
		return ""
	}
	return observer.configurationDigest(class)
}

// ids are the hosts a gate is composed for, in id order.
func (n *namedHosts) ids() []domain.ExecutionHostID {
	if n == nil {
		return nil
	}
	return slices.Sorted(maps.Keys(n.gates))
}

// Close detaches the gates and stops the forwards and observers.
func (n *namedHosts) Close(context.Context) error {
	if n == nil {
		return nil
	}
	for _, gate := range n.gates {
		gate.Detach()
	}
	n.cancel()
	n.wg.Wait()
	return nil
}

// composeNamedHosts composes every named host the store records: a forward
// from a local socket under the state directory to the host's launcher
// socket, a launcher client over that socket, and a gate over the client
// whose proofs are the host's. Each host's forward and observer start on
// ctx; the observer joins the host's suite to proofs after its first good
// hello, so startup never waits on the network. Each host is set under
// memory_pressure before its observer starts, so it takes no new launch until
// this run's first hello carries a normal level.
//
// A host that can't be composed (no launcher socket configured, a path too
// long, a key the daemon can't make) is logged, set unreachable, since an
// earlier start may have cleared that, and left out; the daemon's own host
// carries on. Only the store's read fails it.
//
// Tier A: it builds the forward that carries a launch's token to a host,
// pinned to the host's recorded key, and the gate that sends it.
func composeNamedHosts(
	ctx context.Context, cfg ClaudeDriverConfig, proofs *cordonProofs, seeder cordon.Seeder,
	gates cordonGateConfig, exportRoot string, logger *slog.Logger,
) (*namedHosts, error) {
	var hosts []domain.ExecutionHost
	if err := gates.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		hosts, err = tx.ListExecutionHosts(ctx)
		return err
	}); err != nil {
		return nil, fmt.Errorf("read the execution hosts: %w", err)
	}
	var named []domain.ExecutionHost
	for _, host := range hosts {
		if host.Reach != nil {
			named = append(named, host)
		}
	}
	if len(named) == 0 {
		return nil, nil
	}
	refuse := func(host domain.ExecutionHost, err error) {
		logger.Error("execution host not composed; it stays unreachable",
			"host", string(host.ID), "name", host.Name, "error", err)
		if _, err := applyHostConditions(ctx, gates.store, host.ID, time.Now().UTC(),
			[]hostConditionWant{{domain.ExecutionHostUnreachable, true}}); err != nil {
			logger.Error("execution host not composed: set it unreachable", "host", string(host.ID), "error", err)
		}
	}
	if cfg.ExecutionHosts.LauncherSocket == "" {
		for _, host := range named {
			refuse(host, errors.New("no -execution-host-launcher-socket is configured"))
		}
		return nil, nil
	}
	if cfg.ExecutionHosts.Build == "" {
		return nil, errors.New("compose the execution hosts: the daemon's build is required")
	}
	// The forward reads the private file; the public half is the
	// operator's to install (freesided execution-host public-key).
	if _, err := DaemonPublicKey(ctx, cfg.StateDir); err != nil {
		for _, host := range named {
			refuse(host, err)
		}
		return nil, nil
	}
	runCtx, cancel := context.WithCancel(ctx)
	n := &namedHosts{
		gates: map[domain.ExecutionHostID]*cordonGate{}, observers: map[domain.ExecutionHostID]*hostObserver{}, cancel: cancel,
	}
	for _, host := range named {
		h, err := composeNamedHost(cfg, host, proofs, seeder, gates, exportRoot, logger)
		if err != nil {
			refuse(host, err)
			continue
		}
		if _, err := applyHostConditions(ctx, gates.store, host.ID, time.Now().UTC(),
			[]hostConditionWant{{domain.ExecutionHostMemoryPressure, true}}); err != nil {
			refuse(host, fmt.Errorf("close the host until its first memory pressure reading: %w", err))
			continue
		}
		n.gates[host.ID], n.observers[host.ID] = h.gate, h.observer
		n.wg.Add(2)
		go func() {
			defer n.wg.Done()
			h.forward.Run(runCtx)
		}()
		go func() {
			defer n.wg.Done()
			h.observer.run(runCtx)
		}()
	}
	return n, nil
}

// namedHost is one composed host before it runs.
type namedHost struct {
	gate     *cordonGate
	forward  *cordonhost.Forward
	observer *hostObserver
}

func composeNamedHost(
	cfg ClaudeDriverConfig, host domain.ExecutionHost, proofs *cordonProofs, seeder cordon.Seeder,
	gates cordonGateConfig, exportRoot string, logger *slog.Logger,
) (namedHost, error) {
	if host.RunAccount.Name == nil {
		return namedHost{}, errors.New("a named host's record names no run account")
	}
	dir := filepath.Join(cfg.StateDir, executionHostsDir, string(host.ID))
	scratch := filepath.Join(dir, "scratch")
	if err := os.MkdirAll(scratch, 0o700); err != nil {
		return namedHost{}, fmt.Errorf("host directory: %w", err)
	}
	knownHosts := filepath.Join(dir, "known_hosts")
	// Written from the record on every start, so the pinned key is the only
	// one ssh accepts, whatever an earlier start left.
	if err := cordonhost.WriteKnownHosts(knownHosts, string(host.ID), host.Reach.HostKey); err != nil {
		return namedHost{}, err
	}
	sockets := filepath.Join(cfg.StateDir, forwardSocketsDir)
	if err := os.MkdirAll(sockets, 0o700); err != nil {
		return namedHost{}, fmt.Errorf("forward socket directory: %w", err)
	}
	socket := filepath.Join(sockets, string(host.ID)+".sock")
	client, err := cordonhost.NewClient(cordonhost.ClientConfig{
		Socket: socket, Build: cfg.ExecutionHosts.Build, Seeder: seeder,
		Recorder: proofs.Recorder(host.ID), ScratchRoot: scratch, ExportRoot: exportRoot,
	})
	if err != nil {
		return namedHost{}, err
	}
	proofs.Desktop(host.ID).started = client.Started
	observer := newHostObserver(host.ID, client.Hello, client, gates.store, logger,
		func() { proofs.ForgetDesktop(host.ID) },
		func(ctx context.Context, class domain.RunnerBackendClass, digest func() domain.Digest, launcher string) {
			err := proofs.Join(ctx, host.ID, class, client.Suite(class), digest, launcher)
			if err != nil && ctx.Err() == nil {
				logger.Error("execution host's conformance pass", "host", string(host.ID), "class", string(class), "error", err)
			}
		})
	proofs.Desktop(host.ID).facts = observer.facts
	if gates.hostsChanged != nil {
		observer.changed = gates.hostsChanged
	}
	forward, err := cordonhost.NewForward(cordonhost.ForwardConfig{
		SSH: cordonhost.SSH, Address: host.Reach.Address, Account: *host.RunAccount.Name,
		HostKeyAlias: string(host.ID), KnownHosts: knownHosts,
		Identity:    daemonKeyPath(cfg.StateDir),
		LocalSocket: socket, RemoteSocket: cfg.ExecutionHosts.LauncherSocket, Home: dir,
	}, observer.forwardChanged, logger.With("host", string(host.ID)))
	if err != nil {
		return namedHost{}, err
	}
	gate := newCordonGate(client, host.ID, proofs, gates)
	gate.facts = observer.facts
	return namedHost{gate: gate, forward: forward, observer: observer}, nil
}

// cordonGates are every composed host's gate. Close detaches them all and
// then stops the named hosts' forwards and the daemon host's pressure watcher,
// so no session the driver cancels afterwards reaches a launch.
type cordonGates struct {
	gates    []*cordonGate
	named    *namedHosts
	pressure *hostPressureWatcher
	trouble  *hostTrouble
}

func (c cordonGates) detach() {
	for _, gate := range c.gates {
		gate.Detach()
	}
}

// Close detaches every gate and stops the named hosts, the pressure watcher,
// and the notices of the hosts' trouble.
func (c cordonGates) Close(ctx context.Context) error {
	c.detach()
	err := c.named.Close(ctx)
	c.pressure.Close()
	c.trouble.stop()
	return err
}

// hostConditionStore is the part of the store a host observer uses.
type hostConditionStore interface {
	Read(context.Context, func(*store.ReadTx) error) error
	Write(context.Context, func(*store.WriteTx) error) error
}

// hostObserver keeps a named host's reach and pressure conditions in line
// with its launcher's hello, read after each forward state change and every
// hostObserveInterval:
//
//   - A hello with host facts clears unreachable, sets or clears
//     no_desktop_session and no_desktop_control from the facts, the second
//     being set unless the host holds both approvals and the console, and sets
//     or clears memory_pressure from the level: one that isn't normal, or
//     none, sets it.
//   - A hello the two builds refuse sets other_build and clears unreachable,
//     since the launcher answered. It isn't a reach: nothing is joined, and
//     a lost host stays lost. Any hello that isn't refused clears
//     other_build, since it names the daemon's build.
//   - A hello that fails otherwise, the forward being down, sets unreachable
//     and leaves other_build as it was, since only a hello tells. One with its
//     facts unreadable (which refuses every launch) sets unreachable too.
//   - Until the host is reached, no_desktop_session, no_desktop_control, and
//     memory_pressure stay as they were: unreachable or other_build closes
//     the host meanwhile, and the hello that clears it records the others in
//     the same write.
//   - A hello with host facts from a host declared lost has the observer read
//     what is left there, which is what clears lost (settleLost).
//
// It reads the host before it writes and opens a Write only on a change,
// because every Write moves the server revision. After the first good
// hello, and each one after, it calls join for each class that hello names,
// in the hello's order, the cordoned class first, with a reader of the newest
// hello's configuration digest for the class and the launcher process that
// answered. join decides whether the class needs a pass. When
// no_desktop_control clears, it calls desktopRegained before those joins, so
// the host's desktop classes are proved without waiting for the doctor.
type hostObserver struct {
	host   domain.ExecutionHostID
	hello  func(context.Context) (cordonhost.Hello, error)
	left   hostLeftovers
	store  hostConditionStore
	now    func() time.Time
	logger *slog.Logger
	// desktopRegained forgets what the host's desktop classes were proved
	// under. It may wait out a pass, so only the joins' goroutine calls it.
	desktopRegained func()
	join            hostJoin
	// changed is told of each change to the host's conditions.
	changed func()
	newest  atomic.Pointer[cordonhost.Hello]
	// launcherBuild is the build the launcher's newest refused hello named,
	// empty when it named none. It's nil before one, and after a hello of the
	// daemon's build. It's kept only here, since every hello tells it again.
	launcherBuild atomic.Pointer[string]
	// regained is set when no_desktop_control clears, for the next joins.
	regained atomic.Bool
	wake     chan struct{}
	// leftSaid is the last thing settleLost logged, so it repeats nothing.
	leftSaid string
	// leftEmpty is when the first of a lost host's unbroken empty reports was
	// asked for, zero before one.
	leftEmpty time.Time
}

// hostJoin joins a class to its host's proofs: the class, a reader of its
// configuration digest there, and the launcher process that answered.
type hostJoin func(context.Context, domain.RunnerBackendClass, func() domain.Digest, string)

func newHostObserver(
	host domain.ExecutionHostID, hello func(context.Context) (cordonhost.Hello, error), left hostLeftovers,
	st hostConditionStore, logger *slog.Logger, desktopRegained func(), join hostJoin,
) *hostObserver {
	return &hostObserver{
		host: host, hello: hello, left: left, store: st, now: func() time.Time { return time.Now().UTC() },
		logger: logger, desktopRegained: desktopRegained, join: join, changed: func() {}, wake: make(chan struct{}, 1),
	}
}

// forwardChanged is the forward's state callback: either change is read
// at once.
func (o *hostObserver) forwardChanged(bool) {
	select {
	case o.wake <- struct{}{}:
	default:
	}
}

// configurationDigest is the one the newest hello names for class, empty
// before a hello and for a class it doesn't name.
func (o *hostObserver) configurationDigest(class domain.RunnerBackendClass) domain.Digest {
	if hello := o.newest.Load(); hello != nil {
		return hello.ConfigurationDigest(class)
	}
	return ""
}

// otherBuild is the build the host's launcher named when the daemon's refused
// it, empty when it named none, and whether one has been heard from since the
// daemon started.
func (n *namedHosts) otherBuild(id domain.ExecutionHostID) (string, bool) {
	if n == nil {
		return "", false
	}
	if o := n.observers[id]; o != nil {
		if build := o.launcherBuild.Load(); build != nil {
			return *build, true
		}
	}
	return "", false
}

// facts are the newest hello's, or nil.
func (o *hostObserver) facts() *cordon.HostFacts {
	if hello := o.newest.Load(); hello != nil {
		return hello.Facts
	}
	return nil
}

// joinClasses first has the classes that need it proved again if the host
// regained desktop control, then joins each class the newest hello names, one
// after another, but a desktop class only while that hello has desktop control:
// without it the pass would only record its refusal, at every hello.
// A later pass of one class may overlap another's; each names its stand-ins
// with a nonce of its own.
func (o *hostObserver) joinClasses(ctx context.Context) {
	if o.regained.Swap(false) {
		o.desktopRegained()
	}
	hello := o.newest.Load()
	for _, configuration := range hello.Configurations {
		class := configuration.Class
		if facts := o.facts(); class.NeedsDesktopControl() && (facts == nil || !facts.DesktopControl()) {
			continue
		}
		o.join(ctx, class, func() domain.Digest { return o.configurationDigest(class) }, hello.Launcher)
	}
}

func (o *hostObserver) run(ctx context.Context) {
	// The joins run apart from the hellos, since a pass takes minutes, and
	// one at a time. A hello that arrives during one is joined after it.
	joins := make(chan struct{}, 1)
	var wg sync.WaitGroup
	defer wg.Wait()
	defer close(joins)
	wg.Go(func() {
		for range joins {
			o.joinClasses(ctx)
		}
	})
	timer := time.NewTimer(hostObserveInterval)
	defer timer.Stop()
	for {
		reached, err := o.observe(ctx)
		if errors.Is(err, store.ErrNotFound) {
			o.logger.Warn("execution host was removed; no longer observing it", "host", string(o.host))
			return
		}
		if err != nil && ctx.Err() == nil {
			o.logger.Error("record execution host conditions", "host", string(o.host), "error", err)
		}
		if reached {
			select {
			case joins <- struct{}{}:
			default:
			}
		}
		timer.Reset(hostObserveInterval)
		select {
		case <-ctx.Done():
			return
		case <-o.wake:
		case <-timer.C:
		}
	}
}

// observe reads the host's hello and records what it says, reporting
// whether the host was reached with readable facts. A hello cut short by
// ctx's end, or refused because shutdown detached the client before it
// canceled ctx, records nothing, so a shutdown never marks a host
// unreachable.
func (o *hostObserver) observe(ctx context.Context) (bool, error) {
	helloCtx, cancel := context.WithTimeout(ctx, hostHelloTimeout)
	hello, err := o.hello(helloCtx)
	cancel()
	if ctx.Err() != nil || errors.Is(err, cordon.ErrDetached) {
		return false, nil
	}
	reached := err == nil && hello.Facts != nil
	if err == nil {
		o.newest.Store(&hello)
	}
	otherBuild := errors.Is(err, cordonhost.ErrBuildMismatch)
	want := []hostConditionWant{{domain.ExecutionHostUnreachable, !reached && !otherBuild}}
	if otherBuild || err == nil {
		want = append(want, hostConditionWant{domain.ExecutionHostOtherBuild, otherBuild})
	}
	newBuild := false
	if otherBuild {
		// Kept before the condition is written, so the notice it raises can
		// name the build.
		var launcher string
		var mismatch *cordonhost.BuildMismatchError
		if errors.As(err, &mismatch) {
			launcher = mismatch.Launcher
		}
		was := o.launcherBuild.Swap(&launcher)
		newBuild = was == nil || *was != launcher
	}
	if reached {
		want = append(want,
			hostConditionWant{domain.ExecutionHostNoDesktopSession, !hello.Facts.DesktopSession},
			hostConditionWant{domain.ExecutionHostNoDesktopControl, !hello.Facts.DesktopControl()},
			hostConditionWant{domain.ExecutionHostMemoryPressure, withholdsLaunches(hello.MemoryPressure)})
	}
	changed, writeErr := applyHostConditions(ctx, o.store, o.host, o.now(), want)
	if writeErr == nil && slices.Contains(changed, hostConditionWant{domain.ExecutionHostNoDesktopControl, false}) {
		o.regained.Store(true)
	}
	if writeErr == nil && err == nil {
		o.launcherBuild.Store(nil)
	}
	if newBuild || len(changed) > 0 {
		o.changed()
	}
	if len(changed) > 0 {
		switch {
		case reached:
			o.logger.Info("execution host reached", "host", string(o.host), "desktop_session", hello.Facts.DesktopSession,
				"desktop_control", hello.Facts.DesktopControl(), "memory_pressure", pressureLevel(hello.MemoryPressure))
		case otherBuild:
			o.logger.Warn("execution host on another build", "host", string(o.host), "error", err)
		case err == nil:
			o.logger.Warn("execution host unreachable: its launcher can't read its host facts", "host", string(o.host))
		default:
			o.logger.Warn("execution host unreachable", "host", string(o.host), "error", err)
		}
	}
	if !reached || writeErr != nil {
		o.leftEmpty = time.Time{}
		return reached, writeErr
	}
	return reached, o.settleLost(ctx)
}

type hostConditionWant struct {
	condition domain.ExecutionHostCondition
	in        bool
}

// applyHostConditions brings the host's conditions to want, opening a
// Write only when the host as read differs, and returns what it changed.
func applyHostConditions(
	ctx context.Context, st hostConditionStore, id domain.ExecutionHostID, now time.Time, want []hostConditionWant,
) ([]hostConditionWant, error) {
	var host domain.ExecutionHost
	if err := st.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		host, err = tx.ExecutionHost(ctx, id)
		return err
	}); err != nil {
		return nil, err
	}
	var changes []hostConditionWant
	for _, w := range want {
		in := slices.ContainsFunc(host.Conditions, func(o domain.HostObservedCondition) bool { return o.Condition == w.condition })
		if in != w.in {
			changes = append(changes, w)
		}
	}
	if len(changes) == 0 {
		return nil, nil
	}
	return changes, st.Write(ctx, func(tx *store.WriteTx) error {
		for _, c := range changes {
			var err error
			if c.in {
				_, err = tx.SetExecutionHostCondition(ctx, id, c.condition, now)
			} else {
				_, err = tx.ClearExecutionHostCondition(ctx, id, c.condition)
			}
			if err != nil {
				return err
			}
		}
		return nil
	})
}
