package macverify

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/procbound"
	"github.com/freeside-ai/freeside/daemon/internal/verify"
)

var ErrAbsenceUnproven = errors.New("macverify: slot process absence is unproven")

const defaultTeardownTimeout = 2 * time.Minute

const defaultPrepareTimeout = 15 * time.Minute

const cancelExitGrace = 5 * time.Second

const absencePollInterval = 20 * time.Millisecond

const probeTimeout = 2 * time.Minute

const maxProbeReport = 64 << 10

const (
	preJobResolverHost = "github.com"
	preJobTCP          = "192.0.2.1:443"
	preJobUDP          = "192.0.2.1:53"
)

type RoomOptions struct {
	MaxOutputBytes int64
	WaitDelay      time.Duration
}

type Room struct {
	root             string
	profile          []byte
	pool             *slotPool
	launcher         launcher
	helperPath       string
	helperOwner      uint32
	maxOutput        int64
	cancelGrace      time.Duration
	prepareTimeout   time.Duration
	teardownTimeout  time.Duration
	hostSupported    bool
	toolchain        Toolchain
	hostToolchain    func(context.Context) (Toolchain, error)
	swiftCacheMasked bool
	ports            map[string]slotPortSet
	portBase         int
	portHolders      func(context.Context, int) ([]string, error)
	portUsable       func(int) error
	backend          *Backend
	outsideDirs      []string
	probeWorkspace   func() (string, error)
}

var _ verify.Room = (*Room)(nil)

func NewRoom(b *Backend, opts RoomOptions) (*Room, error) {
	if b == nil || !b.initialized {
		return nil, fmt.Errorf("%w: backend is not initialized", ErrInvalidConfig)
	}
	maxOutput := opts.MaxOutputBytes
	if maxOutput == 0 {
		maxOutput = verify.DefaultMaxRoomOutputBytes
	}
	if maxOutput < 0 {
		return nil, fmt.Errorf("%w: negative room output cap", ErrInvalidConfig)
	}
	waitDelay := opts.WaitDelay
	if waitDelay == 0 {
		waitDelay = verify.DefaultRoomWaitDelay
	}
	if waitDelay < 0 {
		return nil, fmt.Errorf("%w: negative room wait delay", ErrInvalidConfig)
	}
	helper := helperPath(b.cfg.ExecutorRoot)
	r := &Room{
		root:            b.cfg.ExecutorRoot,
		profile:         b.cfg.SandboxProfile,
		pool:            b.slots,
		launcher:        sudoLauncher{helper: helper, waitDelay: waitDelay},
		helperPath:      helper,
		helperOwner:     0,
		maxOutput:       maxOutput,
		cancelGrace:     waitDelay + cancelExitGrace,
		prepareTimeout:  defaultPrepareTimeout,
		teardownTimeout: defaultTeardownTimeout,
		hostSupported:   hostSupported,
		toolchain:       b.cfg.Toolchain,
		hostToolchain:   HostToolchain,
		ports:           reservedPorts(b.cfg.PortBase, b.cfg.Slots),
		portBase:        b.cfg.PortBase,
		portHolders:     hostPortHolders,
		portUsable:      reservedPortUsable,
		backend:         b,
		outsideDirs:     []string{"/private/tmp", "/Users/Shared"},
	}
	r.probeWorkspace = b.stageProbe
	return r, nil
}

func (r *Room) Run(ctx context.Context, workdir string, argv []string) (verify.StepResult, error) {
	if r == nil || r.launcher == nil || r.pool == nil {
		return verify.StepResult{}, errors.New("macverify room is not initialized")
	}
	if !r.hostSupported {
		return verify.StepResult{}, fmt.Errorf("%w: the room cannot run a recipe command here", ErrHostUnsupported)
	}
	if err := validateArgv(argv); err != nil {
		return verify.StepResult{}, err
	}
	if err := validateWorkdir(workdir); err != nil {
		return verify.StepResult{}, err
	}
	if err := checkInstalledHelper(r.helperPath, r.helperOwner); err != nil {
		return verify.StepResult{}, err
	}
	if err := r.checkToolchain(ctx); err != nil {
		return verify.StepResult{}, err
	}
	swiftCache, err := r.swiftCacheFor(workdir)
	if err != nil {
		return verify.StepResult{}, err
	}
	goCache, err := r.goCacheFor(workdir)
	if err != nil {
		return verify.StepResult{}, err
	}
	if err := ctx.Err(); err != nil {
		return verify.StepResult{}, err
	}
	slot, err := r.pool.lease()
	if err != nil {
		return verify.StepResult{}, err
	}
	if err := checkReservedPortsFree(ctx, r.portHolders, slot, r.ports[slot]); err != nil {
		r.pool.release(slot)
		return verify.StepResult{}, err
	}
	if err := r.preJobProbe(ctx, slot); err != nil {
		var failure *ConformanceFailure
		switch {
		case errors.Is(err, ErrAbsenceUnproven):
		case errors.As(err, &failure):
			r.pool.quarantine(slot)
			r.backend.withdrawConformance()
		default:
			r.pool.release(slot)
		}
		return verify.StepResult{}, fmt.Errorf("pre-job probe: %w", err)
	}
	result, err := r.runOnSlot(ctx, slot, r.profile, workdir, jobCaches{Swift: swiftCache, Go: goCache}, argv, r.maxOutput)
	if !errors.Is(err, ErrAbsenceUnproven) {
		r.pool.release(slot)
	}
	return result, err
}

func (r *Room) preJobProbe(ctx context.Context, slot string) error {
	workspace, err := r.probeWorkspace()
	if err != nil {
		return err
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return fmt.Errorf("probe listener: %w", err)
	}
	defer func() { _ = listener.Close() }()
	spec := sandboxProbe(sandboxTargets{
		loopbackPort: strconv.Itoa(listener.Addr().(*net.TCPAddr).Port),
		resolverHost: preJobResolverHost,
		tcp:          preJobTCP,
		udp:          preJobUDP,
		ports:        r.ports[slot],
		foreignPort:  r.foreignPort(slot),
		outsideDirs:  r.outsideDirs,
	})
	return r.runProbe(ctx, slot, workspace, r.profile, spec)
}

func (r *Room) foreignPort(slot string) int {
	slots := slices.Sorted(maps.Keys(r.ports))
	if len(slots) < 2 {
		return r.portBase - 1
	}
	i := slices.Index(slots, slot)
	return r.ports[slots[(i+1)%len(slots)]][0]
}

func (r *Room) runProbe(ctx context.Context, slot, workspace string, profile []byte, spec probeSpec) error {
	probeCtx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	res, err := r.runOnSlot(probeCtx, slot, profile, workspace, jobCaches{}, spec.argv(), maxProbeReport)
	if err != nil {
		return fmt.Errorf("%s probe: %w", spec.mode, err)
	}
	if err := probeCtx.Err(); err != nil {
		return fmt.Errorf("%s probe did not finish: %w", spec.mode, err)
	}
	return checkProbeReport(slot, spec, res)
}

func (r *Room) runOnSlot(ctx context.Context, slot string, profile []byte, workdir string, caches jobCaches, argv []string, maxOutput int64) (verify.StepResult, error) {
	jobID, err := newJobID()
	if err != nil {
		return verify.StepResult{}, err
	}
	result, preparedUID, runErr := r.runJob(ctx, slot, jobID, profile, workdir, caches, argv, maxOutput)
	if errors.Is(runErr, errHelperAbandoned) {
		r.pool.quarantine(slot)
		return verify.StepResult{}, fmt.Errorf("%w: slot %s: %w", ErrAbsenceUnproven, slot, runErr)
	}
	if err := r.teardown(ctx, slot, jobID, preparedUID); err != nil {
		r.pool.quarantine(slot)
		if runErr == nil {
			return verify.StepResult{}, fmt.Errorf("%w: slot %s: after the command exited %d: %w",
				ErrAbsenceUnproven, slot, result.ExitCode, err)
		}
		return verify.StepResult{}, fmt.Errorf("%w: slot %s: %w", ErrAbsenceUnproven, slot, errors.Join(err, runErr))
	}
	if runErr != nil {
		return verify.StepResult{}, runErr
	}
	return result, nil
}

func (r *Room) runJob(ctx context.Context, slot, jobID string, profile []byte, workdir string, caches jobCaches, argv []string, maxOutput int64) (verify.StepResult, int, error) {
	prepareCtx, cancelPrepare := context.WithTimeout(context.WithoutCancel(ctx), r.prepareTimeout)
	prepared, err := r.launcher.prepare(prepareCtx, slot, jobID, workdir, profile, caches)
	cancelPrepare()
	if err != nil {
		return verify.StepResult{}, 0, fmt.Errorf("prepare slot %s: %w", slot, err)
	}
	jobDir := filepath.Join(r.root, "jobs", slot, jobID)
	if err := r.checkPrepared(slot, jobDir, caches, prepared); err != nil {
		return verify.StepResult{}, prepared.UID, err
	}
	if err := ctx.Err(); err != nil {
		return verify.StepResult{}, prepared.UID, fmt.Errorf("canceled while preparing slot %s: %w", slot, err)
	}
	req := runRequest{
		Slot:   slot,
		JobID:  jobID,
		Env:    commandEnv(prepared),
		Params: sandboxParams(jobDir, prepared),
		Argv:   slices.Clone(argv),
	}
	out := procbound.NewTailBuffer(maxOutput)
	done, err := r.launcher.run(req, out)
	if err != nil {
		return verify.StepResult{}, prepared.UID, fmt.Errorf("launch in slot %s: %w", slot, err)
	}
	var outcome runOutcome
	select {
	case outcome = <-done:
	case <-ctx.Done():
		reapCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), r.teardownTimeout)
		_, reapErr := r.launcher.reap(reapCtx, slot)
		cancel()
		timer := time.NewTimer(r.cancelGrace)
		defer timer.Stop()
		select {
		case outcome = <-done:
		case <-timer.C:
			return verify.StepResult{}, prepared.UID, fmt.Errorf(
				"canceled command in slot %s did not exit: %w", slot,
				errors.Join(errHelperAbandoned, ctx.Err(), reapErr))
		}
	}
	if outcome.Err != nil {
		return verify.StepResult{}, prepared.UID, fmt.Errorf("run in slot %s: %w", slot, outcome.Err)
	}
	return verify.StepResult{ExitCode: outcome.ExitCode, Output: out.Bytes(), Truncated: out.Truncated()},
		prepared.UID, nil
}

func (r *Room) checkPrepared(slot, jobDir string, caches jobCaches, p preparedJob) error {
	if p.Root != r.root {
		return fmt.Errorf("slot-run acted on executor root %s, configured %s", p.Root, r.root)
	}
	if p.Caches.Swift != caches.Swift {
		return fmt.Errorf("slot-run seeded Swift cache %q, want %q", p.Caches.Swift, caches.Swift)
	}
	if p.Caches.Go != caches.Go {
		return fmt.Errorf("slot-run set up Go cache %q, want %q", p.Caches.Go, caches.Go)
	}
	if want := r.ports[slot]; p.Ports != want {
		return fmt.Errorf("slot-run reserved ports %s for slot %s, configured %s", p.Ports, slot, want)
	}
	if want := filepath.Join(r.root, "homes", slot); p.Home != want {
		return fmt.Errorf("slot-run prepared home %s for slot %s, want %s", p.Home, slot, want)
	}
	info, err := os.Lstat(jobDir)
	if err != nil {
		return fmt.Errorf("inspect job directory: %w", err)
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !info.IsDir() || !ok || int(st.Uid) != p.UID || info.Mode().Perm() != 0o700 {
		return fmt.Errorf("job directory %s is %v, not slot uid %d's directory at 0700", jobDir, info.Mode(), p.UID)
	}
	return nil
}

func (r *Room) checkToolchain(ctx context.Context) error {
	host, err := r.hostToolchain(ctx)
	if err != nil {
		return err
	}
	if host != r.toolchain {
		return fmt.Errorf("%w: host has %s, configuration pins %s", ErrToolchainMismatch, host, r.toolchain)
	}
	return nil
}

func (r *Room) swiftCacheFor(workdir string) (string, error) {
	key, err := workspaceSwiftCacheKey(workdir)
	if err != nil {
		return "", err
	}
	if key.Key == "" || r.swiftCacheMasked {
		return "", nil
	}
	if err := lookupSwiftCache(r.root, key); err != nil {
		return "", err
	}
	return key.Key, nil
}

func (r *Room) goCacheFor(workdir string) (string, error) {
	key, err := workspaceGoCacheKey(workdir)
	if err != nil {
		return "", err
	}
	if key.Key == "" {
		return "", nil
	}
	if err := lookupGoCache(r.root, key); err != nil {
		return "", err
	}
	return key.Key, nil
}

func (r *Room) teardown(ctx context.Context, slot, jobID string, preparedUID int) error {
	tctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), r.teardownTimeout)
	defer cancel()
	uid, err := r.launcher.reap(tctx, slot)
	if err != nil {
		return fmt.Errorf("reap: %w", err)
	}
	if preparedUID != 0 && uid != preparedUID {
		return fmt.Errorf("slot %s reaped as uid %d, prepared as uid %d", slot, uid, preparedUID)
	}
	if err := r.awaitAbsence(tctx, uid); err != nil {
		return err
	}
	if err := r.launcher.cleanup(tctx, slot, jobID); err != nil {
		return fmt.Errorf("clean up: %w", err)
	}
	return r.awaitAbsence(tctx, uid)
}

func (r *Room) awaitAbsence(ctx context.Context, uid int) error {
	ticker := time.NewTicker(absencePollInterval)
	defer ticker.Stop()
	for {
		live, err := r.launcher.ownsProcess(uid)
		if err != nil {
			return err
		}
		if !live {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("uid %d still owns a process: %w", uid, ctx.Err())
		case <-ticker.C:
		}
	}
}

func commandEnv(p preparedJob) []string {
	ports := "FREESIDE_VERIFY_PORTS=" + p.Ports.String()
	if p.Caches.Go == "" {
		return []string{"HOME=" + p.Home, "TMPDIR=" + p.Tmp, "PATH=" + commandPath, "LC_ALL=C", ports}
	}
	return []string{
		"HOME=" + p.Home, "TMPDIR=" + p.Tmp,
		"PATH=" + filepath.Join(goToolchainRoot(p.Root), "bin") + ":" + commandPath, "LC_ALL=C", ports,
		"GOFLAGS=-mod=readonly", "GOMODCACHE=" + filepath.Join(goCacheEntry(p.Root, p.Caches.Go), goCacheModcache),
		"GOPROXY=off", "GOTOOLCHAIN=local", "GOWORK=off",
	}
}

func sandboxParams(jobDir string, p preparedJob) []string {
	params := []string{"JOB_DIR=" + jobDir, "SLOT_HOME=" + p.Home, "SLOT_TMP=" + p.Tmp, "SLOT_CACHE=" + p.Cache}
	for i, port := range p.Ports {
		params = append(params, fmt.Sprintf("PORT_%d=%d", i+1, port))
	}
	return params
}

func validateArgv(argv []string) error {
	if len(argv) == 0 || argv[0] == "" {
		return fmt.Errorf("%w: empty command", verify.ErrInvalidOptions)
	}
	for i, token := range argv {
		if strings.ContainsRune(token, 0) {
			return fmt.Errorf("%w: argv[%d] contains NUL", verify.ErrInvalidOptions, i)
		}
	}
	return nil
}

func validateWorkdir(workdir string) error {
	if !filepath.IsAbs(workdir) || filepath.Clean(workdir) != workdir {
		return fmt.Errorf("%w: workspace %q is not a clean absolute path", verify.ErrInvalidOptions, workdir)
	}
	info, err := os.Lstat(workdir)
	if err != nil {
		return fmt.Errorf("inspect workspace: %w", err)
	}
	if !info.IsDir() {
		return fmt.Errorf("%w: workspace %s is not a directory", verify.ErrInvalidOptions, workdir)
	}
	return nil
}

func newJobID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("job id: %w", err)
	}
	return hex.EncodeToString(b[:]), nil
}
