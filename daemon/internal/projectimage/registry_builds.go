package projectimage

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/freeside-ai/freeside/daemon/internal/atomicfile"
)

const registryBuildsVersion = 1

type registryBuildRecord struct {
	Version   int      `json:"version"`
	Owner     string   `json:"owner"`
	Databases []string `json:"databases"`
}

func registryBuildRecordPath(lockDir string, port int) string {
	return filepath.Join(lockDir, strconv.Itoa(port)+".builds.json")
}

func validateCleanAbsolutePath(path string) error {
	if path == "" || !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return fmt.Errorf("database path %q must be absolute and clean", path)
	}
	return nil
}

func (r registryBuildRecord) validate() error {
	if r.Version != registryBuildsVersion {
		return fmt.Errorf("unsupported registry build record version %d", r.Version)
	}
	if r.Owner == "" {
		return errors.New("registry build record has an empty owner")
	}
	if len(r.Databases) == 0 {
		return errors.New("registry build record lists no databases")
	}
	for _, db := range r.Databases {
		if err := validateCleanAbsolutePath(db); err != nil {
			return fmt.Errorf("registry build record: %w", err)
		}
	}
	return nil
}

func readRegistryBuildRecord(lockDir string, port int) (registryBuildRecord, error) {
	path := registryBuildRecordPath(lockDir, port)
	body, err := os.ReadFile(path) //nolint:gosec // fixed name under the owner-private lease directory
	if err != nil {
		return registryBuildRecord{}, err
	}
	var record registryBuildRecord
	if err := decodeStrictJSON(body, &record); err != nil {
		return registryBuildRecord{}, fmt.Errorf("decode registry build record %q: %w", path, err)
	}
	if err := record.validate(); err != nil {
		return registryBuildRecord{}, fmt.Errorf("validate registry build record %q: %w", path, err)
	}
	return record, nil
}

func writeRegistryBuildRecord(lockDir string, port int, record registryBuildRecord) error {
	if err := record.validate(); err != nil {
		return err
	}
	body, err := json.Marshal(record)
	if err != nil {
		return fmt.Errorf("encode registry build record: %w", err)
	}
	body = append(body, '\n')
	if err := atomicfile.WriteFile(registryBuildRecordPath(lockDir, port), body, 0o600); err != nil {
		return fmt.Errorf("write registry build record: %w", err)
	}
	return nil
}

func recordRegistryBuild(lockDir string, port int, owner, databasePath string, started bool) error {
	if owner == "" {
		return errors.New("record registry build: empty registry owner")
	}
	if err := validateCleanAbsolutePath(databasePath); err != nil {
		return fmt.Errorf("record registry build: %w", err)
	}
	if started {
		return writeRegistryBuildRecord(lockDir, port, registryBuildRecord{
			Version:   registryBuildsVersion,
			Owner:     owner,
			Databases: []string{databasePath},
		})
	}
	record, err := readRegistryBuildRecord(lockDir, port)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read registry build record for port %d: %w", port, err)
	}
	if record.Owner != owner {
		return nil
	}
	if slices.Contains(record.Databases, databasePath) {
		return nil
	}
	record.Databases = append(record.Databases, databasePath)
	return writeRegistryBuildRecord(lockDir, port, record)
}

func resolveDatabasePath(path string) (string, error) {
	if strings.TrimSpace(path) == "" {
		return "", fmt.Errorf("database path is required: %w", ErrInvalidRequest)
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", fmt.Errorf("resolve database path %q: %w: %w", path, err, ErrInvalidRequest)
	}
	resolved, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", fmt.Errorf("resolve database path %q: %w: %w", path, err, ErrInvalidRequest)
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return "", fmt.Errorf("stat database path %q: %w: %w", resolved, err, ErrInvalidRequest)
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("database path %q is not a regular file: %w", resolved, ErrInvalidRequest)
	}
	return filepath.Clean(resolved), nil
}
