package cordon

import (
	"bytes"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
)

const (
	antigravityHomesDir      = "antigravity-homes"
	antigravityLocatorPrefix = "cordon/"

	antigravityCLIDir       = "antigravity-cli"
	antigravityConfigDir    = "config"
	antigravityTokenFile    = antigravityCLIDir + "/antigravity-oauth-token"
	antigravitySettingsFile = antigravityCLIDir + "/settings.json"
	antigravityInstallation = antigravityCLIDir + "/installation_id"
	antigravityProjectCache = antigravityCLIDir + "/cache/default_project_id.txt"

	maxAntigravityHomeFile  = 1 << 20
	maxAntigravityHomeFiles = 256
)

var (
	ErrAntigravityHome             = errors.New("cordon: the Antigravity home can't be used")
	ErrAntigravityHomeNotSetUp     = errors.New("cordon: the Antigravity home lacks the files a run needs; sign in again to set it up")
	ErrAntigravitySignedOut        = errors.New("cordon: the Antigravity CLI is not signed in")
	ErrAntigravityTrustedWorkspace = errors.New(
		"cordon: the Antigravity home's settings.json names trustedWorkspaces, which would trust every later workspace; " +
			"sign in again without opening the full-screen interface on this home")
	ErrAntigravityCreditsOn = errors.New(
		"cordon: the Antigravity home's settings.json names useG1Credits, which lets the CLI spend paid credits; " +
			"turn credits off on this home before a run uses it")
)

type AntigravityHome struct{ name string }

var antigravityHomeName = regexp.MustCompile(`^agy-[a-z0-9]{26}$`)

func NewAntigravityHome() AntigravityHome {
	return AntigravityHome{name: "agy-" + strings.ToLower(rand.Text())}
}

func (h AntigravityHome) Locator() string { return antigravityLocatorPrefix + h.name }

func ParseAntigravityHome(locator string) (AntigravityHome, error) {
	name, ok := strings.CutPrefix(locator, antigravityLocatorPrefix)
	if !ok || !antigravityHomeName.MatchString(name) {
		return AntigravityHome{}, fmt.Errorf("%w: %q doesn't name a home a cordoned run can use; sign in again on this host",
			ErrAntigravityHome, locator)
	}
	return AntigravityHome{name: name}, nil
}

func (h AntigravityHome) dir(state string) string {
	return filepath.Join(state, antigravityHomesDir, h.name)
}

func openAntigravityHome(dir string) (*os.Root, error) {
	info, err := os.Lstat(dir)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrAntigravityHome, err)
	}
	if !info.IsDir() || info.Mode().Perm() != 0o700 {
		return nil, fmt.Errorf("%w: %s must be a directory only its owner can open", ErrAntigravityHome, dir)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrAntigravityHome, err)
	}
	return root, nil
}

func readHomeFile(root *os.Root, name string) ([]byte, error) {
	f, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > maxAntigravityHomeFile {
		return nil, fmt.Errorf("%s is not a regular file of at most %d bytes", name, maxAntigravityHomeFile)
	}
	body, err := io.ReadAll(io.LimitReader(f, maxAntigravityHomeFile+1))
	if err == nil && len(body) > maxAntigravityHomeFile {
		err = fmt.Errorf("%s grew past %d bytes", name, maxAntigravityHomeFile)
	}
	return body, err
}

func antigravityRunSettings(root *os.Root) ([]byte, error) {
	body, err := readHomeFile(root, antigravitySettingsFile)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil, nil
	case err != nil:
		return nil, fmt.Errorf("%w: read its settings: %w", ErrAntigravityHome, err)
	case bytes.Contains(body, []byte("trustedWorkspaces")):
		return nil, ErrAntigravityTrustedWorkspace
	case bytes.Contains(body, []byte("useG1Credits")):
		return nil, ErrAntigravityCreditsOn
	}
	return body, nil
}

func stageAntigravityHome(home, runHome string) error {
	from, err := openAntigravityHome(home)
	if err != nil {
		return err
	}
	defer func() { _ = from.Close() }()
	settings, err := antigravityRunSettings(from)
	if err != nil {
		return err
	}
	token, err := from.Lstat(antigravityTokenFile)
	if errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("%w: its home holds no sign-in", ErrAntigravitySignedOut)
	}
	if err != nil || !token.Mode().IsRegular() {
		return fmt.Errorf("%w: its sign-in is not a regular file", ErrAntigravityHome)
	}
	gemini := filepath.Join(runHome, ".gemini")
	for _, dir := range []string{runHome, gemini} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			return fmt.Errorf("cordon: create the run's Antigravity home: %w", err)
		}
	}
	to, err := os.OpenRoot(gemini)
	if err != nil {
		return fmt.Errorf("cordon: open the run's Antigravity home: %w", err)
	}
	defer func() { _ = to.Close() }()
	if err := to.MkdirAll(filepath.Dir(antigravityProjectCache), 0o700); err != nil {
		return fmt.Errorf("cordon: create the run's Antigravity home: %w", err)
	}
	if settings != nil {
		if err := writeHomeFile(to, antigravitySettingsFile, settings); err != nil {
			return err
		}
	}
	if err := copyAntigravitySetup(from, to); errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("%w: %w", ErrAntigravityHomeNotSetUp, err)
	} else if err != nil {
		return err
	}
	if err := to.Symlink(filepath.Join(home, antigravityTokenFile), antigravityTokenFile); err != nil {
		return fmt.Errorf("cordon: link the Antigravity sign-in: %w", err)
	}
	return nil
}

func copyAntigravitySetup(from, to *os.Root) error {
	for _, name := range []string{antigravityInstallation, antigravityProjectCache} {
		if err := copyHomeFile(from, to, name); err != nil {
			return err
		}
	}
	files := 0
	err := fs.WalkDir(from.FS(), antigravityConfigDir, func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return to.MkdirAll(name, 0o700)
		}
		if files++; files > maxAntigravityHomeFiles {
			return fmt.Errorf("%w: its configuration holds over %d files", ErrAntigravityHome, maxAntigravityHomeFiles)
		}
		return copyHomeFile(from, to, name)
	})
	if err != nil {
		return fmt.Errorf("cordon: copy the Antigravity configuration: %w", err)
	}
	return nil
}

func copyHomeFile(from, to *os.Root, name string) error {
	body, err := readHomeFile(from, name)
	if err != nil {
		return fmt.Errorf("cordon: read the Antigravity home: %w", err)
	}
	return writeHomeFile(to, name, body)
}

func writeHomeFile(root *os.Root, name string, body []byte) error {
	f, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("cordon: write the Antigravity home: %w", err)
	}
	_, err = f.Write(body)
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return fmt.Errorf("cordon: write the Antigravity home: %w", err)
	}
	return nil
}
