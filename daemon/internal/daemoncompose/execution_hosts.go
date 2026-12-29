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

type ExecutionHostsConfig struct {
	LauncherSocket string
	LauncherBuild  string
}

const (
	executionHostsDir   = "execution-hosts"
	daemonKeyDir        = "ssh"
	forwardSocketsDir   = "hosts"
	hostObserveInterval = 30 * time.Second
	hostHelloTimeout    = 10 * time.Second
)

func daemonKeyPath(stateDir string) string {
	return filepath.Join(stateDir, executionHostsDir, daemonKeyDir, cordonhost.DaemonKeyName)
}

func DaemonPublicKey(ctx context.Context, stateDir string) (string, error) {
	return cordonhost.EnsureDaemonKey(ctx, cordonhost.SSHKeygen, filepath.Dir(daemonKeyPath(stateDir)))
}

func daemonSecrets(stateDir string) (cordon.DaemonSecrets, error) {
	sockets := filepath.Join(stateDir, forwardSocketsDir)
	if err := os.MkdirAll(sockets, 0o700); err != nil {
		return cordon.DaemonSecrets{}, fmt.Errorf("forward socket directory: %w", err)
	}
	files := []string{daemonKeyPath(stateDir)}
	tokens, err := openClaudeTokenStore(stateDir)
	if err != nil {
		return cordon.DaemonSecrets{}, fmt.Errorf("claude token store: %w", err)
	}
	if tokens != nil {
		files = append(files, tokens.ProbeFile())
	}
	return cordon.DaemonSecrets{Files: files, SocketDirs: []string{sockets}}, nil
}

type namedHosts struct {
	maintenanceReady chan struct{}
	gates            map[domain.ExecutionHostID]*cordonGate
	observers        map[domain.ExecutionHostID]*hostObserver
	cancel           context.CancelFunc
	wg               sync.WaitGroup
}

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

func (n *namedHosts) ids() []domain.ExecutionHostID {
	if n == nil {
		return nil
	}
	return slices.Sorted(maps.Keys(n.gates))
}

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
	if cfg.ExecutionHosts.LauncherBuild == "" {
		return nil, errors.New("compose the execution hosts: the daemon's launcher build is required")
	}
	if _, err := DaemonPublicKey(ctx, cfg.StateDir); err != nil {
		for _, host := range named {
			refuse(host, err)
		}
		return nil, nil
	}
	runCtx, cancel := context.WithCancel(ctx)
	n := &namedHosts{
		maintenanceReady: make(chan struct{}, 1),
		gates:            map[domain.ExecutionHostID]*cordonGate{}, observers: map[domain.ExecutionHostID]*hostObserver{}, cancel: cancel,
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
		h.observer.maintenanceReady = n.maintenanceReady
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
	if err := cordonhost.WriteKnownHosts(knownHosts, string(host.ID), host.Reach.HostKey); err != nil {
		return namedHost{}, err
	}
	sockets := filepath.Join(cfg.StateDir, forwardSocketsDir)
	if err := os.MkdirAll(sockets, 0o700); err != nil {
		return namedHost{}, fmt.Errorf("forward socket directory: %w", err)
	}
	socket := filepath.Join(sockets, string(host.ID)+".sock")
	client, err := cordonhost.NewClient(cordonhost.ClientConfig{
		Socket: socket, LauncherBuild: cfg.ExecutionHosts.LauncherBuild, Seeder: seeder,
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
	observer.maintenance = namedMaintenance(host, client.Maintenance)
	observer.maintenanceReach = host.Reach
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

func (c cordonGates) Close(ctx context.Context) error {
	c.detach()
	err := c.named.Close(ctx)
	c.pressure.Close()
	c.trouble.stop()
	return err
}

type hostConditionStore interface {
	Read(context.Context, func(*store.ReadTx) error) error
	Write(context.Context, func(*store.WriteTx) error) error
}

type hostObserver struct {
	maintenanceReach *domain.HostReach
	maintenanceReady chan<- struct{}
	maintenance      maintenanceCall
	host             domain.ExecutionHostID
	hello            func(context.Context) (cordonhost.Hello, error)
	left             hostLeftovers
	store            hostConditionStore
	now              func() time.Time
	logger           *slog.Logger
	desktopRegained  func()
	join             hostJoin
	changed          func()
	newest           atomic.Pointer[cordonhost.Hello]
	launcherBuild    atomic.Pointer[string]
	regained         atomic.Bool
	wake             chan struct{}
	leftSaid         string
	leftEmpty        time.Time
}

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

func (o *hostObserver) forwardChanged(bool) {
	select {
	case o.wake <- struct{}{}:
	default:
	}
}

func (o *hostObserver) configurationDigest(class domain.RunnerBackendClass) domain.Digest {
	if hello := o.newest.Load(); hello != nil {
		return hello.ConfigurationDigest(class)
	}
	return ""
}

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

func (o *hostObserver) facts() *cordon.HostFacts {
	if hello := o.newest.Load(); hello != nil {
		return hello.Facts
	}
	return nil
}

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
	select {
	case o.maintenanceReady <- struct{}{}:
	default:
	}
	return reached, o.settleLost(ctx)
}

type hostConditionWant struct {
	condition domain.ExecutionHostCondition
	in        bool
}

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
