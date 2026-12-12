package claudetoken

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"syscall"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
)

const (
	recordVersion    = "freeside.claude-token-record/v1"
	probeFileName    = ".probe"
	probeFileContent = "freeside claude token store cordon probe\n"

	maxTokenBytes  = 4098
	maxRecordBytes = 4096

	entryPlaceholder = "[claude token entry]"
	storePlaceholder = "[claude token store]"
)

var (
	ErrAbsent      = errors.New("claude token store: entry is absent")
	ErrDamaged     = errors.New("claude token store: entry is damaged")
	ErrInvalidName = errors.New("claude token store: invalid entry name")
)

var entryNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*$`)

type Store struct {
	dir      string
	readOnly bool
}

type Entry struct {
	Token         []byte
	TokenDigest   domain.Digest
	VolumeDigests []domain.Digest
}

type record struct {
	Version       string          `json:"version"`
	TokenDigest   domain.Digest   `json:"token_digest"`
	VolumeDigests []domain.Digest `json:"volume_digests"`
}

func (Entry) String() string   { return entryPlaceholder }
func (Entry) GoString() string { return entryPlaceholder }

func (Entry) Format(f fmt.State, _ rune) {
	io.WriteString(f, entryPlaceholder) //nolint:errcheck,gosec // fmt.State writes cannot be usefully handled
}

func (Entry) MarshalText() ([]byte, error) { return []byte(entryPlaceholder), nil }

func (Store) String() string   { return storePlaceholder }
func (Store) GoString() string { return storePlaceholder }

func (Store) Format(f fmt.State, _ rune) {
	io.WriteString(f, storePlaceholder) //nolint:errcheck,gosec // fmt.State writes cannot be usefully handled
}

func (Store) MarshalText() ([]byte, error) { return []byte(storePlaceholder), nil }

func (e Entry) Matches(recorded domain.Digest) bool {
	if !contentaddr.Valid(string(recorded)) {
		return false
	}
	return e.TokenDigest == recorded || slices.Contains(e.VolumeDigests, recorded)
}

func Open(dir string) (*Store, error) {
	if dir == "" {
		return nil, errors.New("claude token store: directory path is empty")
	}
	clean := filepath.Clean(dir)
	_, err := os.Lstat(clean)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		if err := os.MkdirAll(clean, 0o700); err != nil {
			return nil, fmt.Errorf("claude token store: create directory: %w", err)
		}
	case err != nil:
		return nil, fmt.Errorf("claude token store: stat directory: %w", err)
	}
	if err := checkDir(clean); err != nil {
		return nil, err
	}
	if err := ensureProbeFile(clean); err != nil {
		return nil, err
	}
	return &Store{dir: clean}, nil
}

func OpenReadOnly(dir string) (*Store, error) {
	if dir == "" {
		return nil, errors.New("claude token store: directory path is empty")
	}
	clean := filepath.Clean(dir)
	_, err := os.Lstat(clean)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return &Store{dir: clean, readOnly: true}, nil
	case err != nil:
		return nil, fmt.Errorf("claude token store: stat directory: %w", err)
	}
	if err := checkDir(clean); err != nil {
		return nil, err
	}
	return &Store{dir: clean, readOnly: true}, nil
}

func (s *Store) ProbeFile() string {
	if s == nil {
		return ""
	}
	return filepath.Join(s.dir, probeFileName)
}

func (s *Store) Write(name string, token []byte, volumeDigests []domain.Digest) error {
	if s == nil {
		return errors.New("claude token store: nil store")
	}
	if s.readOnly {
		return errors.New("claude token store: store is read-only")
	}
	if err := validateName(name); err != nil {
		return err
	}
	if len(token) == 0 || len(token) > maxTokenBytes {
		return fmt.Errorf("claude token store: token length must be 1 to %d bytes", maxTokenBytes)
	}
	normalizedDigests, err := normalizeDigests(volumeDigests)
	if err != nil {
		return err
	}
	if err := checkDir(s.dir); err != nil {
		return err
	}
	tokenDigest := domain.Digest(contentaddr.Sum(token))
	recordBytes, err := json.Marshal(record{
		Version:       recordVersion,
		TokenDigest:   tokenDigest,
		VolumeDigests: normalizedDigests,
	})
	if err != nil {
		return fmt.Errorf("claude token store: encode record: %w", err)
	}
	if len(recordBytes) > maxRecordBytes {
		return fmt.Errorf("claude token store: record exceeds %d bytes", maxRecordBytes)
	}
	tokenPath := filepath.Join(s.dir, name+".token")
	recordPath := filepath.Join(s.dir, name+".json")
	if err := writeAtomic(s.dir, tokenPath, token); err != nil {
		return err
	}
	if err := writeAtomic(s.dir, recordPath, recordBytes); err != nil {
		return err
	}
	entry, err := s.Read(name)
	if err != nil {
		return fmt.Errorf("claude token store: verify written entry: %w", err)
	}
	if entry.TokenDigest != tokenDigest || domain.Digest(contentaddr.Sum(entry.Token)) != tokenDigest {
		return errors.New("claude token store: written entry digest does not match token")
	}
	return nil
}

func (s *Store) Read(name string) (Entry, error) {
	if s == nil {
		return Entry{}, errors.New("claude token store: nil store")
	}
	if err := validateName(name); err != nil {
		return Entry{}, err
	}
	if err := checkDir(s.dir); err != nil {
		if s.readOnly && errors.Is(err, fs.ErrNotExist) {
			return Entry{}, ErrAbsent
		}
		return Entry{}, err
	}
	tokenBytes, err := readPrivateFile(filepath.Join(s.dir, name+".token"), maxTokenBytes)
	if err != nil {
		return Entry{}, err
	}
	recordBytes, err := readPrivateFile(filepath.Join(s.dir, name+".json"), maxRecordBytes)
	if err != nil {
		return Entry{}, err
	}
	var rec record
	if err := strictjson.Decode(recordBytes, &rec, strictjson.RejectInvalidUTF8, maxRecordBytes); err != nil {
		return Entry{}, fmt.Errorf("%w: decode record: %w", ErrDamaged, err)
	}
	if err := validateRecord(rec); err != nil {
		return Entry{}, err
	}
	if len(tokenBytes) == 0 || domain.Digest(contentaddr.Sum(tokenBytes)) != rec.TokenDigest {
		return Entry{}, fmt.Errorf("%w: token digest does not match record", ErrDamaged)
	}
	return Entry{
		Token:         bytes.Clone(tokenBytes),
		TokenDigest:   rec.TokenDigest,
		VolumeDigests: slices.Clone(rec.VolumeDigests),
	}, nil
}

func validateName(name string) error {
	if !entryNamePattern.MatchString(name) {
		return fmt.Errorf("%w: %q", ErrInvalidName, name)
	}
	return nil
}

func normalizeDigests(digests []domain.Digest) ([]domain.Digest, error) {
	out := make([]domain.Digest, 0, len(digests))
	for _, digest := range digests {
		if digest == "" {
			continue
		}
		if !contentaddr.Valid(string(digest)) {
			return nil, fmt.Errorf("claude token store: invalid volume digest %q", digest)
		}
		if !slices.Contains(out, digest) {
			out = append(out, digest)
		}
	}
	return out, nil
}

func validateRecord(rec record) error {
	if rec.Version != recordVersion {
		return fmt.Errorf("%w: unsupported record version %q", ErrDamaged, rec.Version)
	}
	if !contentaddr.Valid(string(rec.TokenDigest)) {
		return fmt.Errorf("%w: invalid token digest", ErrDamaged)
	}
	for _, digest := range rec.VolumeDigests {
		if !contentaddr.Valid(string(digest)) {
			return fmt.Errorf("%w: invalid volume digest", ErrDamaged)
		}
	}
	return nil
}

func checkDir(dir string) error {
	info, err := os.Lstat(dir)
	if err != nil {
		return fmt.Errorf("claude token store: directory: %w", err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return errors.New("claude token store: directory is a symlink")
	}
	if !info.IsDir() {
		return errors.New("claude token store: path is not a directory")
	}
	if info.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("claude token store: directory has mode %04o; only its owner may enter it", info.Mode().Perm())
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return errors.New("claude token store: directory owner could not be checked")
	}
	if int64(st.Uid) != int64(os.Geteuid()) {
		return fmt.Errorf("claude token store: directory is owned by uid %d, not this account", st.Uid)
	}
	return nil
}

func checkPrivateRegularInfo(info fs.FileInfo, label string) error {
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("claude token store: %s is a symlink", label)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("claude token store: %s is not a regular file", label)
	}
	if info.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("claude token store: %s has mode %04o; only its owner may read it", label, info.Mode().Perm())
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return fmt.Errorf("claude token store: %s owner could not be checked", label)
	}
	if int64(st.Uid) != int64(os.Geteuid()) {
		return fmt.Errorf("claude token store: %s is owned by uid %d, not this account", label, st.Uid)
	}
	return nil
}

func ensureProbeFile(dir string) error {
	probePath := filepath.Join(dir, probeFileName)
	if info, err := os.Lstat(probePath); err == nil {
		return checkPrivateRegularInfo(info, "probe file")
	} else if !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("claude token store: stat probe file: %w", err)
	}
	tmp, err := writeTempFile(dir, []byte(probeFileContent))
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp) }()
	if err := os.Link(tmp, probePath); err != nil && !errors.Is(err, fs.ErrExist) {
		return fmt.Errorf("claude token store: install probe file: %w", err)
	}
	info, err := os.Lstat(probePath)
	if err != nil {
		return fmt.Errorf("claude token store: stat probe file: %w", err)
	}
	return checkPrivateRegularInfo(info, "probe file")
}

func writeAtomic(dir, target string, data []byte) error {
	tmp, err := writeTempFile(dir, data)
	if err != nil {
		return err
	}
	renamed := false
	defer func() {
		if !renamed {
			_ = os.Remove(tmp)
		}
	}()
	if err := os.Rename(tmp, target); err != nil {
		return fmt.Errorf("claude token store: rename into place: %w", err)
	}
	renamed = true
	return nil
}

func writeTempFile(dir string, data []byte) (string, error) {
	f, err := os.CreateTemp(dir, ".tmp-")
	if err != nil {
		return "", fmt.Errorf("claude token store: create temporary file: %w", err)
	}
	tmp := f.Name()
	ok := false
	defer func() {
		if !ok {
			_ = os.Remove(tmp)
		}
	}()
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		return "", fmt.Errorf("claude token store: set file mode: %w", err)
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return "", fmt.Errorf("claude token store: write temporary file: %w", err)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return "", fmt.Errorf("claude token store: sync temporary file: %w", err)
	}
	if err := f.Close(); err != nil {
		return "", fmt.Errorf("claude token store: close temporary file: %w", err)
	}
	ok = true
	return tmp, nil
}

func readPrivateFile(path string, maxBytes int64) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0) //nolint:gosec // G304: validated entry path inside store directory, opened with O_NOFOLLOW
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, ErrAbsent
		}
		if errors.Is(err, syscall.ELOOP) {
			return nil, fmt.Errorf("claude token store: symlink refused: %w", err)
		}
		return nil, fmt.Errorf("claude token store: open file: %w", err)
	}
	defer f.Close() //nolint:errcheck // read-only file descriptor
	info, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("claude token store: stat file: %w", err)
	}
	if err := checkPrivateRegularInfo(info, "entry file"); err != nil {
		return nil, err
	}
	if info.Size() > maxBytes {
		return nil, fmt.Errorf("%w: file exceeds %d bytes", ErrDamaged, maxBytes)
	}
	data, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, fmt.Errorf("claude token store: read file: %w", err)
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("%w: file exceeds %d bytes", ErrDamaged, maxBytes)
	}
	return data, nil
}
