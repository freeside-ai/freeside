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

const VerificationCleanupTimeout = 2 * time.Minute

var errVerificationProcessUnproven = procbound.ErrQuiescenceUnproven

var ErrVerificationAbsenceUnproven = errors.New("verification container absence is unproven")

func confirmVerificationProcessExit(cmd *exec.Cmd, err error) error {
	return errors.Join(err, procbound.ConfirmExit(cmd, procbound.DefaultWaitDelay))
}

const ProjectRecipePath = "/usr/local/share/freeside/project-recipe.json"

const buildCacheMount = "/freeside-build-cache"

var buildCacheEnv = []string{
	"GOCACHE=" + buildCacheMount + "/" + buildcache.GoBuildDir,
	"GOLANGCI_LINT_CACHE=" + buildCacheMount + "/" + buildcache.LintDir,
}

type ProjectImageRoom struct {
	containerPath string
	image         domain.ProjectImage
	runtime       Runtime
	runCommand    verificationCommand
	readCommand   verificationCommand
	maxOutput     int64
	ownership     *VerificationOwnership
	ownerBinding  verificationOwner
	size          ContainerSize
	scratchParent string
	logger        *slog.Logger
}

func NewProjectImageRoom(
	containerPath string, image domain.ProjectImage, size ContainerSize, scratchParent string, logger *slog.Logger,
) (*ProjectImageRoom, error) {
	if err := image.Validate(); err != nil {
		return nil, fmt.Errorf("project-image verification room: %w", err)
	}
	if err := size.Validate(); err != nil {
		return nil, fmt.Errorf("project-image verification room: %w", err)
	}
	if err := validScratchParent(scratchParent); err != nil {
		return nil, fmt.Errorf("project-image verification room: scratch parent %w", err)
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
	room.scratchParent = scratchParent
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
		size: size, scratchParent: filepath.Clean(os.TempDir()),
	}
}

var _ verify.BuildCacheRoom = (*ProjectImageRoom)(nil)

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

func (r *ProjectImageRoom) Run(
	ctx context.Context,
	workdir string,
	argv []string,
) (verify.StepResult, error) {
	return r.RunEnv(ctx, workdir, argv, nil)
}

func (r *ProjectImageRoom) RunEnv(
	ctx context.Context,
	workdir string,
	argv, env []string,
) (verify.StepResult, error) {
	return r.run(ctx, workdir, "", argv, env)
}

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
	var cidPath string
	var finish func(bool) error
	if r.ownership != nil {
		ctx, cidPath, finish, err = r.ownership.begin(ctx, r.ownerBinding, owner)
	} else {
		var removeScratch func()
		cidPath, removeScratch, err = newVerificationCIDPath(r.scratchParent)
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
		err = finish(!errors.Is(runErr, errVerificationProcessUnproven))
	}
	id, identityErr := readVerificationContainerID(cidPath)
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

const maxVerificationCIDFileBytes = 4 << 10

func newVerificationCIDPath(scratchParent string) (string, func(), error) {
	dir, err := os.MkdirTemp(scratchParent, "freeside-verification-cid-*")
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
