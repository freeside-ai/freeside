package projectimage

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

var (
	ErrRegistryLeaseHeld           = errors.New("local registry port lease is held by a build")
	ErrRegistryBuildRecord         = errors.New("local registry has no matching build record")
	ErrRegistryDatabaseUncheckable = errors.New("listed database could not be checked")
	ErrRegistryStillReferenced     = errors.New("listed database still references the registry")
)

type RetireRefusedError struct {
	Port       int
	Err        error
	Detail     string
	Database   string
	References []string
	Cause      error
}

func (e *RetireRefusedError) Error() string {
	var b strings.Builder
	fmt.Fprintf(&b, "refuse to retire registry on port %d: %v", e.Port, e.Err)
	if e.Database != "" {
		b.WriteString(": ")
		b.WriteString(e.Database)
	}
	if e.Detail != "" {
		b.WriteString(": ")
		b.WriteString(e.Detail)
	}
	if len(e.References) > 0 {
		b.WriteString(": ")
		b.WriteString(strings.Join(e.References, "; "))
	}
	if e.Cause != nil {
		b.WriteString(": ")
		b.WriteString(e.Cause.Error())
	}
	return b.String()
}

func (e *RetireRefusedError) Unwrap() []error {
	var errs []error
	if e.Err != nil {
		errs = append(errs, e.Err)
	}
	if e.Cause != nil {
		errs = append(errs, e.Cause)
	}
	return errs
}

type RetireOptions struct {
	ContainerPath string
	Port          int
	DryRun        bool
	References    func(ctx context.Context, databasePath, registry string) ([]string, error)
	UndoPending   func(databasePath string) (bool, error)
}

type RetireResult struct {
	Port          int
	ContainerID   string
	DryRun        bool
	GoneDatabases []string
}

func RetireRegistry(ctx context.Context, opts RetireOptions) (RetireResult, error) {
	path, err := resolveExecutable(opts.ContainerPath, "container")
	if err != nil {
		return RetireResult{Port: opts.Port}, err
	}
	return (appleBackend{containerPath: path, runner: execRunner{}}).retireRegistry(ctx, opts)
}

func validateRetireOptions(opts RetireOptions) error {
	if opts.Port < 1 || opts.Port > 65535 {
		return fmt.Errorf("local registry port %d: %w", opts.Port, ErrInvalidRequest)
	}
	if opts.References == nil {
		return fmt.Errorf("registry reference checker is required: %w", ErrInvalidRequest)
	}
	if opts.UndoPending == nil {
		return fmt.Errorf("registry update-undo checker is required: %w", ErrInvalidRequest)
	}
	return nil
}

func tryAcquireLocalRegistryLease(
	ctx context.Context,
	lockDir string,
	port int,
) (func() error, error) {
	return acquireHostLease(
		ctx,
		filepath.Join(lockDir, strconv.Itoa(port)+".lock"),
		"local registry port "+strconv.Itoa(port),
		func() (func(), error) { return nil, ErrRegistryLeaseHeld },
	)
}

func (a appleBackend) retireRegistry(
	ctx context.Context,
	opts RetireOptions,
) (result RetireResult, err error) {
	result = RetireResult{Port: opts.Port, DryRun: opts.DryRun}
	if err := validateRetireOptions(opts); err != nil {
		return result, err
	}
	lockDir, err := a.leaseDir()
	if err != nil {
		return result, err
	}
	releaseLease, leaseErr := tryAcquireLocalRegistryLease(ctx, lockDir, opts.Port)
	if leaseErr != nil {
		if errors.Is(leaseErr, ErrRegistryLeaseHeld) {
			return result, &RetireRefusedError{
				Port: opts.Port,
				Err:  ErrRegistryLeaseHeld,
			}
		}
		return result, leaseErr
	}
	defer func() {
		if releaseErr := releaseLease(); releaseErr != nil {
			err = errors.Join(err, fmt.Errorf("release local registry lease: %w", releaseErr))
		}
	}()

	reg, found, err := a.inspectRetainedRegistry(ctx, opts.Port)
	if err != nil {
		return result, err
	}
	if !found {
		return result, nil
	}

	record, recordErr := readRegistryBuildRecord(lockDir, opts.Port)
	if recordErr != nil {
		detail := "build record cannot be read or decoded"
		if errors.Is(recordErr, os.ErrNotExist) {
			detail = "no build record exists for this port (hand-clear with container delete)"
		}
		return result, &RetireRefusedError{
			Port:   opts.Port,
			Err:    ErrRegistryBuildRecord,
			Detail: detail,
			Cause:  recordErr,
		}
	}
	if record.Owner != reg.token {
		return result, &RetireRefusedError{
			Port:   opts.Port,
			Err:    ErrRegistryBuildRecord,
			Detail: "build record names a different owner than the registry's label",
		}
	}

	registry := "127.0.0.1:" + strconv.Itoa(opts.Port)
	var gone []string
	for _, dbPath := range record.Databases {
		missing, checkErr := checkListedDatabase(ctx, opts, registry, dbPath)
		if checkErr != nil {
			return result, checkErr
		}
		if missing {
			gone = append(gone, dbPath)
		}
	}

	result.ContainerID = reg.id
	result.GoneDatabases = gone
	if opts.DryRun {
		return result, nil
	}
	if err := ctx.Err(); err != nil {
		return RetireResult{Port: opts.Port}, err
	}
	if err := a.deleteOwnedContainer(ctx, reg.id, reg.token); err != nil {
		return RetireResult{Port: opts.Port}, fmt.Errorf(
			"delete retained project-image registry %q on port %d: %w", reg.id, opts.Port, err)
	}
	if removeErr := os.Remove(registryBuildRecordPath(lockDir, opts.Port)); removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
		return result, fmt.Errorf("remove registry build record after deleting %s: %w", reg.id, removeErr)
	}
	return result, nil
}

func checkListedDatabase(
	ctx context.Context,
	opts RetireOptions,
	registry, dbPath string,
) (gone bool, err error) {
	uncheckable := func(detail string, cause error) error {
		return &RetireRefusedError{
			Port:     opts.Port,
			Err:      ErrRegistryDatabaseUncheckable,
			Database: dbPath,
			Detail:   detail,
			Cause:    cause,
		}
	}
	info, statErr := os.Lstat(dbPath)
	pending, undoErr := opts.UndoPending(dbPath)
	if undoErr != nil {
		return false, uncheckable("", undoErr)
	}
	if pending {
		return false, uncheckable("interrupted update undo files exist beside database path", nil)
	}
	if errors.Is(statErr, os.ErrNotExist) {
		return true, nil
	}
	if statErr != nil {
		return false, uncheckable("", statErr)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return false, uncheckable("path is a symlink", nil)
	}
	if !info.Mode().IsRegular() {
		return false, uncheckable("path is not a regular file", nil)
	}
	refs, refErr := opts.References(ctx, dbPath, registry)
	if refErr != nil {
		return false, uncheckable("", refErr)
	}
	if len(refs) > 0 {
		return false, &RetireRefusedError{
			Port:       opts.Port,
			Err:        ErrRegistryStillReferenced,
			Database:   dbPath,
			References: slices.Clone(refs),
		}
	}
	return false, nil
}
