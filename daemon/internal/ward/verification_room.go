package ward

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/buildcache"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/procbound"
	"github.com/freeside-ai/freeside/daemon/internal/verify"
)

type verificationCommand func(
	context.Context, string, []string, int64,
) (verify.StepResult, error)

// VerificationCleanupTimeout bounds a verification call's owned cleanup,
// which runs detached from the call's context so a canceled call is still
// reaped. ProveInvocationAbsent's callers bound its retried cleanup the same
// way.
const VerificationCleanupTimeout = 2 * time.Minute

var errVerificationProcessUnproven = procbound.ErrQuiescenceUnproven

// ErrVerificationAbsenceUnproven marks a verification call whose container
// or runner process was not proved gone. Every other return, an error
// included, proves the call left nothing running. A verification job's
// memory reservation ends only once every call of the job is so proved
// (plan §5.4); ProveInvocationAbsent re-checks that across rooms.
var ErrVerificationAbsenceUnproven = errors.New("verification container absence is unproven")

func confirmVerificationProcessExit(cmd *exec.Cmd, err error) error {
	return errors.Join(err, procbound.ConfirmExit(cmd, procbound.DefaultWaitDelay))
}

// ProjectRecipePath is the fixed location where the project-image builder
// embeds the exact verification-recipe bytes approved during onboarding.
const ProjectRecipePath = "/usr/local/share/freeside/project-recipe.json"

// buildCacheMount is where a seeded command's own build cache is mounted:
// outside /workspace, so a recipe that reads its tree never sees it, and
// outside the room's HOME.
const buildCacheMount = "/freeside-build-cache"

// buildCacheEnv points the toolchain at the mounted cache. The image's Go
// launcher keeps a caller's GOCACHE, and scripts/check.sh passes a set
// GOLANGCI_LINT_CACHE through.
var buildCacheEnv = []string{
	"GOCACHE=" + buildCacheMount + "/" + buildcache.GoBuildDir,
	"GOLANGCI_LINT_CACHE=" + buildCacheMount + "/" + buildcache.LintDir,
}

// ProjectImageRoom runs trusted verification commands in the admitted
// project image with no network. Every one-shot container carries an
// unpredictable ownership label and is reaped through fresh ownership
// evidence after success, failure, or cancellation.
type ProjectImageRoom struct {
	containerPath string
	image         domain.ProjectImage
	runtime       Runtime
	runCommand    verificationCommand
	readCommand   verificationCommand
	maxOutput     int64
	ownership     *VerificationOwnership
	ownerBinding  verificationOwner
	// size is every room container's declared CPU cap and memory limit;
	// logger receives one launch record per container (nil discards).
	size   ContainerSize
	logger *slog.Logger
}

// NewProjectImageRoom constructs the production verification room. size is the
// run's resolved verification size; every room container declares it.
func NewProjectImageRoom(
	containerPath string, image domain.ProjectImage, size ContainerSize, logger *slog.Logger,
) (*ProjectImageRoom, error) {
	if err := image.Validate(); err != nil {
		return nil, fmt.Errorf("project-image verification room: %w", err)
	}
	if err := size.validate(); err != nil {
		return nil, fmt.Errorf("project-image verification room: %w", err)
	}
	if containerPath == "" {
		containerPath = "container"
	}
	resolved, err := exec.LookPath(containerPath)
	if err != nil {
		return nil, fmt.Errorf("resolve container executable %q: %w", containerPath, err)
	}
	room := newProjectImageRoom(
		resolved, image, NewCLIRuntime(resolved), runVerificationCommand, runRecipeReadCommand,
		verify.DefaultMaxRoomOutputBytes, size,
	)
	room.logger = logger
	return room, nil
}

func newProjectImageRoom(
	containerPath string,
	image domain.ProjectImage,
	runtime Runtime,
	runCommand verificationCommand,
	readCommand verificationCommand,
	maxOutput int64,
	size ContainerSize,
) *ProjectImageRoom {
	return &ProjectImageRoom{
		containerPath: containerPath, image: image, runtime: runtime,
		runCommand: runCommand, readCommand: readCommand, maxOutput: maxOutput,
		size: size,
	}
}

var _ verify.BuildCacheRoom = (*ProjectImageRoom)(nil)

// ReadRecipe extracts the onboarding-bound recipe from the admitted image.
// The extraction gets no workspace mount, credentials, or network, and the
// bytes must match the recipe digest carried by the durable ProjectImage
// before the caller may execute them.
func (r *ProjectImageRoom) ReadRecipe(ctx context.Context) ([]byte, error) {
	if r == nil || r.runtime == nil || r.readCommand == nil || r.containerPath == "" {
		return nil, errors.New("project-image verification room is not initialized")
	}
	result, err := r.runImageCommand(
		ctx, "", "", []string{"/bin/cat", ProjectRecipePath}, nil, verify.DefaultMaxRecipeBytes,
		r.readCommand,
	)
	if err != nil {
		return nil, fmt.Errorf("extract project-image verification recipe: %w", err)
	}
	if result.ExitCode != 0 {
		return nil, fmt.Errorf("extract project-image verification recipe: container exited %d", result.ExitCode)
	}
	if result.Truncated {
		return nil, fmt.Errorf("project-image verification recipe exceeds the %d-byte cap",
			verify.DefaultMaxRecipeBytes)
	}
	if got := verify.RecipeDigest(result.Output); got != r.image.RecipeDigest {
		return nil, fmt.Errorf("project-image verification recipe digest %s, want %s: %w",
			got, r.image.RecipeDigest, domain.ErrParentKeyMismatch)
	}
	return bytes.Clone(result.Output), nil
}

// Run executes image-owned preparation and then the recipe argv in separate
// networkless containers over the same fresh verifier workspace.
func (r *ProjectImageRoom) Run(
	ctx context.Context,
	workdir string,
	argv []string,
) (verify.StepResult, error) {
	return r.RunEnv(ctx, workdir, argv, nil)
}

// RunEnv is Run with extra KEY=VALUE entries passed to the recipe
// command's container, one --env each, after the room's own HOME and
// LC_ALL, which no entry may replace. The preparation command gets none.
func (r *ProjectImageRoom) RunEnv(
	ctx context.Context,
	workdir string,
	argv, env []string,
) (verify.StepResult, error) {
	return r.run(ctx, workdir, "", argv, env)
}

// RunWithBuildCache is RunEnv with cacheDir, a host directory only this
// command uses, mounted read-write as the recipe command's Go and
// golangci-lint caches. env may not name the two variables that point at
// them. The preparation command gets neither the mount nor the variables:
// it runs image-owned code and needs no build cache.
func (r *ProjectImageRoom) RunWithBuildCache(
	ctx context.Context, workdir, cacheDir string, argv, env []string,
) (verify.StepResult, error) {
	cache, err := authenticateVerificationDirectory("build cache", cacheDir)
	if err != nil {
		return verify.StepResult{}, err
	}
	if err := verify.CheckRoomEnv(env, "GOCACHE", "GOLANGCI_LINT_CACHE"); err != nil {
		return verify.StepResult{}, err
	}
	return r.run(ctx, workdir, cache, argv, env)
}

// run is RunEnv and RunWithBuildCache; cache is an authenticated directory,
// or empty for a command that starts cold.
func (r *ProjectImageRoom) run(
	ctx context.Context, workdir, cache string, argv, env []string,
) (verify.StepResult, error) {
	if r == nil || r.runtime == nil || r.runCommand == nil || r.containerPath == "" {
		return verify.StepResult{}, errors.New("project-image verification room is not initialized")
	}
	workspace, err := authenticateVerificationDirectory("workspace", workdir)
	if err != nil {
		return verify.StepResult{}, err
	}
	if err := validateVerificationArgv(argv); err != nil {
		return verify.StepResult{}, err
	}
	if err := verify.CheckRoomEnv(env, "HOME", "LC_ALL"); err != nil {
		return verify.StepResult{}, err
	}
	prepared, err := r.runContainer(ctx, workspace, "", r.image.PreparationCommand, nil)
	if err != nil || prepared.ExitCode != 0 {
		return prepared, err
	}
	return r.runContainer(ctx, workspace, cache, argv, env)
}

func (r *ProjectImageRoom) runContainer(
	ctx context.Context,
	workspace, cache string,
	argv, env []string,
) (result verify.StepResult, err error) {
	return r.runImageCommand(ctx, workspace, cache, argv, env, r.maxOutput, r.runCommand)
}

func (r *ProjectImageRoom) runImageCommand(
	ctx context.Context,
	workspace, cache string,
	argv, env []string,
	maxOutput int64,
	command verificationCommand,
) (result verify.StepResult, err error) {
	owner, err := newOwnershipLabel()
	if err != nil {
		return verify.StepResult{}, err
	}
	// A bound room's cidfile lives in its run's ownership directory, which
	// keeps it for a later absence proof; an unbound room's lives in scratch
	// this call owns. Each source refuses a path that already exists.
	var cidPath string
	var finish func(bool) error
	if r.ownership != nil {
		ctx, cidPath, finish, err = r.ownership.begin(ctx, r.ownerBinding, owner)
	} else {
		var removeScratch func()
		cidPath, removeScratch, err = newVerificationCIDPath()
		if removeScratch != nil {
			defer removeScratch()
		}
	}
	if err != nil {
		return verify.StepResult{}, err
	}
	args := []string{
		"run", "--cidfile", cidPath,
		"--label", owner.Key + "=" + owner.Value,
		"--network", "none",
	}
	args = append(args, ReservationLabelArgs(ctx)...)
	args = append(args, SizeArgs(r.size)...)
	if workspace != "" {
		args = append(args,
			"--volume", workspace+":/workspace",
			"--workdir", "/workspace",
			"--env", "HOME=/tmp/freeside-home",
			"--env", "LC_ALL=C",
		)
		if cache != "" {
			args = append(args, "--volume", cache+":"+buildCacheMount)
			for _, entry := range buildCacheEnv {
				args = append(args, "--env", entry)
			}
		}
		for _, entry := range env {
			args = append(args, "--env", entry)
		}
	}
	args = append(args, "--", string(r.image.ImageRef))
	args = append(args, argv...)
	result, runErr := command(ctx, r.containerPath, args, maxOutput)
	if finish != nil {
		// The production command checks process-group absence before returning.
		err = finish(!errors.Is(runErr, errVerificationProcessUnproven))
	}
	id, identityErr := readVerificationContainerID(cidPath)
	// The boot log goes with the container, so read it before cleanup, for
	// every container the runtime identified, a runner error included. A
	// failure at the memory limit is the room failing, not the recipe: it
	// returns an error instead of a failed step. A bound room's finish has
	// already canceled ctx, so the read runs detached and bounded, like
	// cleanup.
	if id != "" && identityErr == nil {
		readCtx, cancelRead := context.WithTimeout(context.WithoutCancel(ctx), bootLogReadTimeout)
		observed := runtimeOps{rt: r.runtime}.memoryLimitKilled(readCtx, id)
		cancelRead()
		failure := runErr
		if failure == nil && result.ExitCode != 0 {
			failure = fmt.Errorf("verification container exited %d", result.ExitCode)
		}
		failure = observed.nameFailure(LaunchVerification, r.size, failure)
		recordLaunch(r.logger, string(r.ownerBinding.RunID), LaunchVerification, r.size, failure, observed)
		if errors.Is(failure, ErrMemoryLimit) {
			result, runErr = verify.StepResult{}, failure
		}
	}
	cleanupCtx, cancelCleanup := context.WithTimeout(
		context.WithoutCancel(ctx), VerificationCleanupTimeout,
	)
	cleanupErr := r.cleanupOwnedContainers(cleanupCtx, id, owner)
	cancelCleanup()
	if cleanupErr != nil {
		result = verify.StepResult{}
		cleanupErr = errors.Join(ErrVerificationAbsenceUnproven, cleanupErr)
	} else if errors.Is(runErr, errVerificationProcessUnproven) {
		cleanupErr = ErrVerificationAbsenceUnproven
	}
	if identityErr != nil && runErr == nil {
		return verify.StepResult{}, errors.Join(identityErr, cleanupErr)
	}
	return result, errors.Join(runErr, cleanupErr, err)
}

func (r *ProjectImageRoom) cleanupOwnedContainers(
	ctx context.Context,
	id string,
	owner Label,
) error {
	containers, err := r.runtime.ListContainers(ctx)
	if err != nil {
		if id == "" {
			return fmt.Errorf("list verification containers for ownership recovery: %w", err)
		}
		ops := runtimeOps{rt: r.runtime}
		return ops.reapUnlistedContainer(ctx, id, objectClaim{attempted: true}, owner)
	}
	ops := runtimeOps{rt: r.runtime}
	var cleanupErr error
	for _, candidate := range containers {
		if !validVerificationContainerID(candidate.ID) {
			cleanupErr = errors.Join(cleanupErr,
				errors.New("verification ownership recovery observed an invalid container identity"))
			continue
		}
		if candidate.LabelsObserved && !slices.Contains(candidate.Labels, owner) && candidate.ID != id {
			continue
		}
		evidence, evidenceErr := ops.containerEvidence(
			ctx, candidate, objectClaim{attempted: true}, owner,
		)
		if evidenceErr != nil {
			cleanupErr = errors.Join(cleanupErr, evidenceErr)
			continue
		}
		switch evidence {
		case evidenceOurs:
			cleanupErr = errors.Join(cleanupErr, ops.reapContainer(ctx, candidate))
		case evidenceForeign:
			if candidate.ID == id {
				cleanupErr = errors.Join(cleanupErr,
					errors.New("runtime identity file names a foreign verification container"))
			}
		case evidenceUnprovable:
			cleanupErr = errors.Join(cleanupErr,
				errors.New("verification container ownership is unprovable; not deleting"))
		}
	}
	return cleanupErr
}

func runVerificationCommand(
	ctx context.Context,
	path string,
	args []string,
	maxOutput int64,
) (verify.StepResult, error) {
	cmd := exec.CommandContext(ctx, path, args...) //nolint:gosec // executable resolved at construction; argv is trusted recipe/project-image data
	output := procbound.NewTailBuffer(maxOutput)
	cmd.Stdout, cmd.Stderr = output, output
	err := confirmVerificationProcessExit(cmd, procbound.Run(cmd, procbound.DefaultWaitDelay))
	result := verify.StepResult{Output: output.Bytes(), Truncated: output.Truncated()}
	if errors.Is(err, errVerificationProcessUnproven) {
		return result, err
	}
	if err == nil {
		return result, nil
	}
	if errors.Is(err, exec.ErrWaitDelay) {
		// The room's own classification (internal/verify/procroom.go): a
		// container that exited cleanly while something still holds the
		// output pipe is not a clean verification, so the step fails
		// rather than letting a lingering descendant read as passed.
		result.ExitCode = -1
		return result, nil
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		result.ExitCode = exit.ExitCode()
		if ctx.Err() != nil || result.ExitCode < 0 {
			result.ExitCode = -1
		}
		return result, nil
	}
	if ctx.Err() != nil {
		result.ExitCode = -1
		return result, nil
	}
	return verify.StepResult{}, err
}

// runRecipeReadCommand keeps Apple container's progress diagnostics on stderr
// out of the recipe byte stream. Verification commands intentionally combine
// stdout and stderr into their transcript; recipe authentication requires the
// exact file bytes from stdout alone.
func runRecipeReadCommand(
	ctx context.Context,
	path string,
	args []string,
	maxOutput int64,
) (verify.StepResult, error) {
	cmd := exec.CommandContext(ctx, path, args...) //nolint:gosec // executable and fixed extraction argv are resolved by the room
	stdout := procbound.NewTailBuffer(maxOutput)
	stderr := procbound.NewTailBuffer(maxOutput)
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	err := confirmVerificationProcessExit(cmd, procbound.Run(cmd, procbound.DefaultWaitDelay))
	if errors.Is(err, errVerificationProcessUnproven) {
		return verify.StepResult{}, err
	}
	if stderr.Truncated() {
		return verify.StepResult{}, fmt.Errorf("recipe extraction diagnostics exceeded the %d-byte cap", maxOutput)
	}
	result := verify.StepResult{Output: stdout.Bytes(), Truncated: stdout.Truncated()}
	if err == nil {
		return result, nil
	}
	if errors.Is(err, exec.ErrWaitDelay) {
		// An extraction whose pipes outlived the process may have lost
		// recipe bytes still in flight; ReadRecipe rejects a non-zero
		// exit, so the truncated read can never reach the digest check.
		result.ExitCode = -1
		return result, nil
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		result.ExitCode = exit.ExitCode()
		if ctx.Err() != nil || result.ExitCode < 0 {
			result.ExitCode = -1
		}
		return result, nil
	}
	if ctx.Err() != nil {
		result.ExitCode = -1
		return result, nil
	}
	return verify.StepResult{}, err
}

// authenticateVerificationDirectory resolves a host directory a room may
// mount: the command's workspace or its build cache, as what names it.
func authenticateVerificationDirectory(what, workdir string) (string, error) {
	if workdir == "" || !filepath.IsAbs(workdir) || filepath.Clean(workdir) != workdir ||
		strings.ContainsAny(workdir, ":\x00\r\n") {
		return "", fmt.Errorf("verification %s is not a clean absolute container-volume source", what)
	}
	info, err := os.Lstat(workdir)
	if err != nil {
		return "", fmt.Errorf("inspect verification %s: %w", what, err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return "", fmt.Errorf("verification %s is not a real directory", what)
	}
	resolved, err := filepath.EvalSymlinks(workdir)
	if err != nil {
		return "", fmt.Errorf("resolve verification %s: %w", what, err)
	}
	resolvedInfo, err := os.Stat(resolved)
	if err != nil || !os.SameFile(info, resolvedInfo) {
		return "", fmt.Errorf("verification %s identity changed: %w", what,
			errors.Join(err, domain.ErrParentKeyMismatch))
	}
	return resolved, nil
}

func validateVerificationArgv(argv []string) error {
	if len(argv) == 0 || argv[0] == "" {
		return errors.New("project-image verification command is empty")
	}
	for index, token := range argv {
		if strings.ContainsRune(token, 0) {
			return fmt.Errorf("verification argv[%d] contains NUL", index)
		}
	}
	return nil
}

// maxVerificationCIDFileBytes bounds a cidfile read. A valid identity is at
// most 128 bytes; the slack allows a trailing newline and nothing more.
const maxVerificationCIDFileBytes = 4 << 10

// newVerificationCIDPath returns the cidfile path for one unbound call, in a
// fresh 0700 directory that only this call uses, and a cleanup that removes
// both. The CLI creates the file by name, so the name must sit where no other
// local user can plant or swap an entry before it does. The cleanup removes
// the cidfile entry and then the directory with os.Remove, which never
// follows a symlink and leaves a directory the CLI put more in; a leftover
// private directory is harmless. The cleanup is non-nil whenever the
// directory was made, error or not.
func newVerificationCIDPath() (string, func(), error) {
	dir, err := os.MkdirTemp("", "freeside-verification-cid-*")
	if err != nil {
		return "", nil, err
	}
	path := filepath.Join(dir, "container.cid")
	cleanup := func() {
		_ = os.Remove(path)
		_ = os.Remove(dir)
	}
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() || info.Mode().Perm()&0o077 != 0 {
		return "", cleanup, errors.Join(err, errors.New("verification cidfile scratch must be a private directory"))
	}
	if err := refuseExistingCIDFile(path); err != nil {
		return "", cleanup, err
	}
	return path, cleanup, nil
}

// refuseExistingCIDFile fails unless nothing, not even a dangling symlink,
// sits at path, so the room never hands the CLI a name someone else chose
// the target of.
func refuseExistingCIDFile(path string) error {
	_, err := os.Lstat(path)
	switch {
	case err == nil:
		return fmt.Errorf("verification cidfile %s already exists", path)
	case errors.Is(err, os.ErrNotExist):
		return nil
	default:
		return err
	}
}

// readVerificationContainerID reads the identity the CLI wrote, without
// following a symlink and only from a regular file of bounded size. A missing
// file keeps os.ErrNotExist in its chain, which proveRecordsAbsent reads as
// "no identity recorded"; any other failure, a symlink included, is an
// identity error.
func readVerificationContainerID(path string) (string, error) {
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0) //nolint:gosec // G304: a cidfile path this package chose; the type is checked below
	if err != nil {
		return "", fmt.Errorf("read verification container identity: %w", err)
	}
	defer file.Close() //nolint:errcheck // read-only
	info, err := file.Stat()
	if err != nil {
		return "", fmt.Errorf("read verification container identity: %w", err)
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("verification container identity %s is not a regular file (mode %s)", path, info.Mode().Type())
	}
	body, err := io.ReadAll(io.LimitReader(file, maxVerificationCIDFileBytes+1))
	if err != nil {
		return "", fmt.Errorf("read verification container identity: %w", err)
	}
	if len(body) > maxVerificationCIDFileBytes {
		return "", errors.New("verification container identity file is too large")
	}
	id := strings.TrimSpace(string(body))
	if !validVerificationContainerID(id) {
		return "", errors.New("runtime returned an invalid verification container identity")
	}
	return id, nil
}

func validVerificationContainerID(id string) bool {
	return len(id) > 0 && len(id) <= 128 &&
		((id[0] >= 'a' && id[0] <= 'z') ||
			(id[0] >= 'A' && id[0] <= 'Z') ||
			(id[0] >= '0' && id[0] <= '9')) &&
		strings.IndexFunc(id, func(r rune) bool {
			return (r < 'a' || r > 'z') &&
				(r < 'A' || r > 'Z') &&
				(r < '0' || r > '9') && r != '-' && r != '_' && r != '.'
		}) == -1
}
