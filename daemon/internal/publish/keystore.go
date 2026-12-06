package publish

import (
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/freeside-ai/freeside/daemon/internal/atomicfile"
)

const (
	appDirName               = "github-app"
	keyFileName              = "app.pem"
	metaFileName             = "app.json"
	authorityPendingFileName = "authority.pending"

	quarantineDirSuffix = ".quarantine"
)

type UnreadableRegistrationError struct {
	OwnerID int64
	Err     error
}

func (e *UnreadableRegistrationError) Error() string {
	return fmt.Sprintf("keystore: registration for owner %d is unreadable: %v", e.OwnerID, e.Err)
}

func (e *UnreadableRegistrationError) Unwrap() []error {
	return []error{ErrUnreadableRegistration, e.Err}
}

type Keystore struct {
	root string
	dir  string
	mu   *sync.Mutex
}

func NewKeystore(lock *AuthorityWriterLock, credentialsDir string) (*Keystore, error) {
	stateDir, err := lock.requireHeld()
	if err != nil {
		return nil, fmt.Errorf("keystore: %w", err)
	}
	if credentialsDir == "" {
		return nil, fmt.Errorf("keystore: empty directory: %w", ErrCredentialsInsideStateDir)
	}
	cred, err := resolveExisting(credentialsDir)
	if err != nil {
		return nil, fmt.Errorf("keystore: resolve credentials dir: %w", err)
	}
	state, err := resolveExisting(stateDir)
	if err != nil {
		return nil, fmt.Errorf("keystore: resolve state dir: %w", err)
	}
	credFold, stateFold := strings.ToLower(cred), strings.ToLower(state)
	if pathContains(credFold, stateFold) || pathContains(stateFold, credFold) {
		return nil, fmt.Errorf("keystore: credentials dir %s and state dir %s: %w",
			credentialsDir, stateDir, ErrCredentialsInsideStateDir)
	}
	return &Keystore{root: cred, dir: filepath.Join(cred, appDirName), mu: &sync.Mutex{}}, nil
}

func (k *Keystore) Dir() string { return k.root }

func (k *Keystore) SaveApp(creds AppCredentials) error {
	k.mu.Lock()
	defer k.mu.Unlock()

	return k.saveAppLocked(creds, false, false)
}

func (k *Keystore) SaveAppPendingAuthority(creds AppCredentials) error {
	k.mu.Lock()
	defer k.mu.Unlock()

	return k.saveAppLocked(creds, false, true)
}

func (k *Keystore) saveAppLocked(
	creds AppCredentials,
	allowLegacy, authorityPending bool,
) error {
	if creds.Key == nil {
		return errors.New("keystore: refusing to save credentials without a private key")
	}
	if creds.AppID <= 0 {
		return fmt.Errorf("keystore: refusing to save credentials with app id %d", creds.AppID)
	}
	if err := validateOwnerLogin(creds.Owner); err != nil {
		return err
	}
	ownerKey, err := appOwnerKey(creds.OwnerID)
	if err != nil {
		return err
	}
	if !creds.Visibility.valid() {
		return fmt.Errorf("keystore: refusing to save credentials with visibility %q", creds.Visibility)
	}
	creds.KeyID, err = appKeyID(creds.Key)
	if err != nil {
		return err
	}
	if err := rejectNonDir(k.root); err != nil {
		return err
	}
	if err := mkdirAllSync(k.root); err != nil {
		return fmt.Errorf("keystore: create %s: %w", k.root, err)
	}
	if err := narrowDir(k.root); err != nil {
		return err
	}
	if err := rejectNonDir(k.dir); err != nil {
		return err
	}
	if err := mkdirAllSync(k.dir); err != nil {
		return fmt.Errorf("keystore: create %s: %w", k.dir, err)
	}
	if err := narrowDir(k.dir); err != nil {
		return err
	}
	if !allowLegacy {
		legacy, err := k.hasLegacyLayout()
		if err != nil {
			return err
		}
		if legacy {
			return ErrLegacyAppMigrationRequired
		}
	}

	appDir := filepath.Join(k.dir, ownerKey)
	if err := k.recoverSwap(appDir, false); err != nil {
		return err
	}
	if err := rejectNonDir(appDir); err != nil {
		return err
	}

	staging, old := appDir+".staging", appDir+".old"
	for _, leftover := range []string{staging, old} {
		if _, err := removeSwapLeftover(leftover); err != nil {
			return fmt.Errorf("keystore: clear leftover %s: %w", leftover, err)
		}
	}
	if err := os.Mkdir(staging, 0o700); err != nil {
		return fmt.Errorf("keystore: create staging: %w", err)
	}
	if err := atomicfile.SyncDir(k.dir); err != nil {
		return fmt.Errorf("keystore: sync staging entry: %w", err)
	}

	if authorityPending {
		if err := writeFileExclSync(
			filepath.Join(staging, authorityPendingFileName), nil,
		); err != nil {
			return fmt.Errorf("keystore: write pending authority marker: %w", err)
		}
	}

	keyPEM := pem.EncodeToMemory(&pem.Block{
		Type:  "RSA PRIVATE KEY",
		Bytes: x509.MarshalPKCS1PrivateKey(creds.Key),
	})
	if err := writeFileExclSync(filepath.Join(staging, keyFileName), keyPEM); err != nil {
		return fmt.Errorf("keystore: write key: %w", err)
	}

	meta, err := json.MarshalIndent(struct { //nolint:gosec // the keystore's protected-storage write is the one sanctioned secret persistence
		Owner         string        `json:"owner"`
		OwnerID       int64         `json:"owner_id"`
		Visibility    AppVisibility `json:"visibility"`
		KeyID         string        `json:"key_id"`
		AppID         int64         `json:"app_id"`
		Name          string        `json:"name"`
		Slug          string        `json:"slug"`
		ClientID      string        `json:"client_id"`
		WebhookSecret string        `json:"webhook_secret"`
		ClientSecret  string        `json:"client_secret"`
	}{
		creds.Owner,
		creds.OwnerID,
		creds.Visibility,
		creds.KeyID,
		creds.AppID,
		creds.Name,
		creds.Slug,
		creds.ClientID,
		creds.WebhookSecret.Reveal(),
		creds.ClientSecret.Reveal(),
	}, "", "  ")
	if err != nil {
		return fmt.Errorf("keystore: encode metadata: %w", err)
	}
	if err := writeFileExclSync(filepath.Join(staging, metaFileName), meta); err != nil {
		return fmt.Errorf("keystore: write metadata: %w", err)
	}
	hadOld := false
	if _, err := os.Lstat(appDir); err == nil {
		if err := os.Rename(appDir, old); err != nil {
			return fmt.Errorf("keystore: set aside previous credentials: %w", err)
		}
		hadOld = true
	} else if !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("keystore: lstat %s: %w", appDir, err)
	}
	if err := os.Rename(staging, appDir); err != nil {
		activateErr := fmt.Errorf("keystore: activate credentials: %w", err)
		if !hadOld {
			return activateErr
		}
		if rollbackErr := os.Rename(old, appDir); rollbackErr != nil {
			return errors.Join(activateErr, fmt.Errorf("keystore: restore previous credentials: %w", rollbackErr))
		}
		if rollbackErr := atomicfile.SyncDir(k.dir); rollbackErr != nil {
			return errors.Join(activateErr, fmt.Errorf("keystore: sync restored credentials: %w", rollbackErr))
		}
		return activateErr
	}
	if err := atomicfile.SyncDir(k.dir); err != nil {
		return fmt.Errorf("keystore: sync %s: %w", k.dir, err)
	}
	if _, err := removeSwapLeftover(old); err != nil {
		return fmt.Errorf("keystore: remove previous credentials: %w", err)
	}
	if err := atomicfile.SyncDir(k.dir); err != nil {
		return fmt.Errorf("keystore: sync previous-credential removal: %w", err)
	}

	return k.assertPermissionsAt(appDir)
}

func (k *Keystore) LoadApp(ownerID int64) (AppCredentials, error) {
	k.mu.Lock()
	defer k.mu.Unlock()

	legacy, err := k.hasLegacyLayout()
	if err != nil {
		return AppCredentials{}, err
	}
	if legacy {
		return AppCredentials{}, ErrLegacyAppMigrationRequired
	}
	ownerKey, err := appOwnerKey(ownerID)
	if err != nil {
		return AppCredentials{}, err
	}
	appDir := filepath.Join(k.dir, ownerKey)
	exists, err := realDirExists(appDir)
	if err != nil {
		return AppCredentials{}, err
	}
	if !exists {
		staged, stageErr := realDirExists(appDir + ".staging")
		old, oldErr := realDirExists(appDir + ".old")
		if stageErr != nil {
			return AppCredentials{}, stageErr
		}
		if oldErr != nil {
			return AppCredentials{}, oldErr
		}
		if !staged && !old {
			return AppCredentials{}, ErrNoAppRegistration
		}
	}
	if err := k.recoverSwap(appDir, true); err != nil {
		return AppCredentials{}, err
	}
	creds, err := k.loadAppFrom(appDir)
	if err != nil {
		if errors.Is(err, ErrNoAppCredentials) {
			active, existsErr := realDirExists(appDir)
			if existsErr != nil {
				return AppCredentials{}, existsErr
			}
			if active {
				return AppCredentials{}, fmt.Errorf("keystore: registration %q is incomplete: %w", ownerKey, err)
			}
			return AppCredentials{}, ErrNoAppRegistration
		}
		return AppCredentials{}, err
	}
	if creds.OwnerID != ownerID {
		return AppCredentials{}, fmt.Errorf("keystore: registration owner id %d does not match lookup %d", creds.OwnerID, ownerID)
	}
	if creds.AuthorityPending {
		return AppCredentials{}, fmt.Errorf(
			"keystore: registration %d: %w", creds.AppID, ErrPendingAppAuthority,
		)
	}
	if err := k.clearSwapLeftovers(appDir); err != nil {
		return AppCredentials{}, err
	}
	return creds, nil
}

func (k *Keystore) ListApps() ([]AppCredentials, error) {
	apps, err := k.listApps()
	if err != nil {
		return nil, err
	}
	for _, app := range apps {
		if app.AuthorityPending {
			return nil, fmt.Errorf(
				"keystore: registration %d: %w", app.AppID, ErrPendingAppAuthority,
			)
		}
	}
	return apps, nil
}

func (k *Keystore) ListAppsIncludingPendingAuthority() ([]AppCredentials, error) {
	return k.listApps()
}

func (k *Keystore) FinalizeAppAuthority(registration AppRegistration) error {
	if err := registration.validate(); err != nil {
		return err
	}
	k.mu.Lock()
	defer k.mu.Unlock()

	ownerKey, err := appOwnerKey(registration.OwnerID)
	if err != nil {
		return err
	}
	appDir := filepath.Join(k.dir, ownerKey)
	if err := k.recoverSwap(appDir, true); err != nil {
		return err
	}
	creds, err := k.loadRegistrationAt(appDir, registration.OwnerID)
	if err != nil {
		return err
	}
	if creds.Registration() != registration {
		return errors.New("keystore: pending authority registration identity changed")
	}
	if !creds.AuthorityPending {
		return nil
	}
	if err := os.Remove(filepath.Join(appDir, authorityPendingFileName)); err != nil {
		return fmt.Errorf("keystore: finalize pending authority: %w", err)
	}
	if err := atomicfile.SyncDir(appDir); err != nil {
		return fmt.Errorf("keystore: sync finalized authority marker: %w", err)
	}
	return nil
}

func (k *Keystore) listApps() ([]AppCredentials, error) {
	k.mu.Lock()
	defer k.mu.Unlock()

	legacy, err := k.hasLegacyLayout()
	if err != nil {
		return nil, err
	}
	if legacy {
		return nil, ErrLegacyAppMigrationRequired
	}
	return k.listAppsLocked()
}

func (k *Keystore) listAppsLocked() ([]AppCredentials, error) {
	exists, err := realDirExists(k.dir)
	if err != nil {
		return nil, err
	}
	if !exists {
		return nil, nil
	}
	if err := assertMode(k.root, true); err != nil {
		return nil, err
	}
	if err := assertMode(k.dir, true); err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(k.dir)
	if err != nil {
		return nil, fmt.Errorf("keystore: enumerate registrations: %w", err)
	}
	owners := make(map[int64]struct{})
	for _, entry := range entries {
		ownerID, named := registrationOwnerID(entry.Name())
		if !named {
			if skippableEntry(entry) {
				continue
			}
			return nil, fmt.Errorf("keystore: unexpected registration entry %s: %w", entry.Name(), ErrCredentialPermissions)
		}
		if entry.Type()&os.ModeSymlink != 0 || !entry.IsDir() {
			return nil, fmt.Errorf("keystore: registration %s is not a directory: %w", entry.Name(), ErrCredentialPermissions)
		}
		owners[ownerID] = struct{}{}
	}
	keys := make([]int64, 0, len(owners))
	for ownerID := range owners {
		keys = append(keys, ownerID)
	}
	slices.Sort(keys)

	apps := make([]AppCredentials, 0, len(keys))
	for _, ownerID := range keys {
		ownerKey, err := appOwnerKey(ownerID)
		if err != nil {
			return nil, err
		}
		appDir := filepath.Join(k.dir, ownerKey)
		if err := k.recoverSwap(appDir, true); err != nil {
			if _, loadErr := k.loadRegistrationAt(appDir, ownerID); loadErr == nil {
				return nil, err
			}
			return nil, k.attributeRecord(ownerID, appDir, err)
		}
		creds, err := k.loadRegistrationAt(appDir, ownerID)
		if err != nil {
			if errors.Is(err, ErrNoAppCredentials) {
				active, existsErr := realDirExists(appDir)
				if existsErr != nil {
					return nil, existsErr
				}
				if !active {
					continue
				}
				return nil, k.attributeRecord(ownerID, appDir,
					fmt.Errorf("keystore: registration %q is incomplete: %w", ownerKey, err))
			}
			return nil, k.attributeRecord(ownerID, appDir, err)
		}
		if err := k.clearSwapLeftovers(appDir); err != nil {
			return nil, err
		}
		apps = append(apps, creds)
	}
	return apps, nil
}

func registrationOwnerID(name string) (int64, bool) {
	base := name
	switch {
	case strings.HasSuffix(base, ".staging"):
		base = strings.TrimSuffix(base, ".staging")
	case strings.HasSuffix(base, ".old"):
		base = strings.TrimSuffix(base, ".old")
	}
	if base == "" || strings.Contains(base, ".") {
		return 0, false
	}
	ownerID, err := strconv.ParseInt(base, 10, 64)
	if err != nil {
		return 0, false
	}
	ownerKey, err := appOwnerKey(ownerID)
	if err != nil || ownerKey != base {
		return 0, false
	}
	return ownerID, true
}

func skippableEntry(entry os.DirEntry) bool {
	for _, legacy := range []string{keyFileName, metaFileName} {
		if strings.EqualFold(entry.Name(), legacy) {
			return false
		}
	}
	return entry.Type().IsRegular()
}

func (k *Keystore) UnexpectedEntries() ([]string, error) {
	k.mu.Lock()
	defer k.mu.Unlock()

	exists, err := realDirExists(k.dir)
	if err != nil {
		return nil, err
	}
	if !exists {
		return nil, nil
	}
	if err := assertMode(k.root, true); err != nil {
		return nil, err
	}
	if err := assertMode(k.dir, true); err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(k.dir)
	if err != nil {
		return nil, fmt.Errorf("keystore: enumerate registrations: %w", err)
	}
	var skipped []string
	for _, entry := range entries {
		if _, named := registrationOwnerID(entry.Name()); named {
			continue
		}
		if !skippableEntry(entry) {
			continue
		}
		skipped = append(skipped, entry.Name())
	}
	return skipped, nil
}

func (k *Keystore) attributeRecord(ownerID int64, appDir string, err error) error {
	if reason := k.withdrawalUnavailable(appDir); reason != nil {
		return errors.Join(err, reason)
	}
	return &UnreadableRegistrationError{OwnerID: ownerID, Err: err}
}

func (k *Keystore) withdrawalUnavailable(appDir string) error {
	if err := k.assertWithdrawalDirs(); err != nil {
		return err
	}
	return k.assertWithdrawalTargets(appDir)
}

func (k *Keystore) QuarantineApp(ownerID int64) error {
	k.mu.Lock()
	defer k.mu.Unlock()

	if err := k.assertWithdrawalDirs(); err != nil {
		return err
	}
	quarantineDir := k.dir + quarantineDirSuffix

	legacy, err := k.hasLegacyLayout()
	if err != nil {
		return err
	}
	if legacy {
		return ErrLegacyAppMigrationRequired
	}
	ownerKey, err := appOwnerKey(ownerID)
	if err != nil {
		return err
	}
	appDir := filepath.Join(k.dir, ownerKey)
	recoverErr := k.recoverSwap(appDir, true)
	sources, err := k.quarantineSources(appDir)
	if err != nil {
		return err
	}
	if len(sources) == 0 {
		if recoverErr != nil {
			return recoverErr
		}
		withdrawn, err := k.quarantineHoldsRecord(quarantineDir, ownerKey)
		if err != nil {
			return err
		}
		if !withdrawn {
			return ErrNoAppRegistration
		}
		return k.syncWithdrawal(quarantineDir)
	}
	if _, err := k.loadRegistrationAt(appDir, ownerID); err == nil {
		return fmt.Errorf(
			"keystore: registration for owner %d is readable; quarantine withdraws only unreadable records",
			ownerID,
		)
	}

	if err := k.assertWithdrawalTargets(appDir); err != nil {
		return err
	}
	if err := mkdirAllSync(quarantineDir); err != nil {
		return fmt.Errorf("keystore: create quarantine directory: %w", err)
	}
	activePresent := slices.Contains(sources, appDir)
	for _, source := range sources {
		if source == appDir {
			continue
		}
		target := filepath.Join(quarantineDir, filepath.Base(source))
		if err := os.Rename(source, target); err != nil {
			return fmt.Errorf("keystore: quarantine registration for owner %d: %w", ownerID, err)
		}
		if err := k.syncWithdrawal(quarantineDir); err != nil {
			return err
		}
	}
	if activePresent {
		target := filepath.Join(quarantineDir, filepath.Base(appDir))
		if err := os.Rename(appDir, target); err != nil {
			return fmt.Errorf("keystore: quarantine registration for owner %d: %w", ownerID, err)
		}
	}
	return k.syncWithdrawal(quarantineDir)
}

func (k *Keystore) syncWithdrawal(quarantineDir string) error {
	if err := atomicfile.SyncDir(quarantineDir); err != nil {
		return fmt.Errorf("keystore: sync quarantine directory: %w", err)
	}
	if err := atomicfile.SyncDir(k.dir); err != nil {
		return fmt.Errorf("keystore: sync quarantined registration: %w", err)
	}
	return nil
}

func (k *Keystore) quarantineHoldsRecord(quarantineDir, ownerKey string) (bool, error) {
	for _, suffix := range []string{"", ".staging", ".old"} {
		exists, err := realDirExists(filepath.Join(quarantineDir, ownerKey+suffix))
		if err != nil {
			return false, err
		}
		if exists {
			return true, nil
		}
	}
	return false, nil
}

func (k *Keystore) assertWithdrawalRoot(dir string) error {
	if err := assertMode(dir, true); err != nil {
		return err
	}
	usable, err := rootUsable(dir)
	if err != nil {
		return err
	}
	if !usable {
		return fmt.Errorf("keystore: %s lacks owner access: %w", dir, ErrCredentialPermissions)
	}
	return nil
}

func (k *Keystore) quarantineSources(appDir string) ([]string, error) {
	var sources []string
	for _, candidate := range []string{appDir + ".staging", appDir + ".old", appDir} {
		exists, err := realDirExists(candidate)
		if err != nil {
			return nil, err
		}
		if exists {
			sources = append(sources, candidate)
		}
	}
	return sources, nil
}

func (k *Keystore) MigrateLegacyApp(owner string, ownerID int64, visibility AppVisibility) (AppCredentials, error) {
	k.mu.Lock()
	defer k.mu.Unlock()

	legacy, err := k.hasLegacyLayout()
	if err != nil {
		return AppCredentials{}, err
	}
	if !legacy {
		return AppCredentials{}, ErrNoAppCredentials
	}
	if err := validateOwnerLogin(owner); err != nil {
		return AppCredentials{}, err
	}
	if _, err := appOwnerKey(ownerID); err != nil {
		return AppCredentials{}, err
	}
	if !visibility.valid() {
		return AppCredentials{}, fmt.Errorf("keystore: invalid legacy registration visibility %q", visibility)
	}
	legacyDir := k.dir + ".legacy"
	sourceDir, err := k.legacySourceDir()
	if err != nil {
		return AppCredentials{}, err
	}
	creds, err := k.loadLegacyAppFrom(sourceDir)
	if err != nil {
		if sourceDir == k.dir+".staging" {
			if _, clearErr := removeSwapLeftover(sourceDir); clearErr != nil {
				return AppCredentials{}, errors.Join(
					fmt.Errorf("keystore: validate legacy staging credentials: %w", err),
					fmt.Errorf("keystore: discard incomplete legacy staging credentials: %w", clearErr),
				)
			}
			if syncErr := atomicfile.SyncDir(k.root); syncErr != nil {
				return AppCredentials{}, fmt.Errorf("keystore: sync discarded legacy staging credentials: %w", syncErr)
			}
			return AppCredentials{}, ErrNoAppCredentials
		}
		return AppCredentials{}, err
	}
	creds.Owner = owner
	creds.OwnerID = ownerID
	creds.Visibility = visibility
	creds.Name = creds.Slug
	creds.KeyID, err = appKeyID(creds.Key)
	if err != nil {
		return AppCredentials{}, err
	}
	if sourceDir != legacyDir {
		if err := os.Rename(sourceDir, legacyDir); err != nil {
			return AppCredentials{}, fmt.Errorf("keystore: journal legacy credentials: %w", err)
		}
		if err := atomicfile.SyncDir(k.root); err != nil {
			return AppCredentials{}, fmt.Errorf("keystore: sync legacy journal: %w", err)
		}
	}
	apps, err := k.listAppsLocked()
	if err != nil {
		return AppCredentials{}, err
	}
	if len(apps) > 1 {
		return AppCredentials{}, errors.New("keystore: legacy migration journal conflicts with multiple registrations")
	}
	if len(apps) == 1 {
		existing := apps[0]
		if existing.AuthorityPending {
			return AppCredentials{}, fmt.Errorf(
				"keystore: registration %d: %w",
				existing.AppID,
				ErrPendingAppAuthority,
			)
		}
		if existing.AppID != creds.AppID || existing.KeyID != creds.KeyID {
			return AppCredentials{}, errors.New("keystore: legacy migration journal conflicts with an existing registration")
		}
		if existing.OwnerID != ownerID || !strings.EqualFold(existing.Owner, owner) || existing.Visibility != visibility {
			return AppCredentials{}, fmt.Errorf(
				"keystore: legacy migration already attributed to owner %q (%d) with visibility %q",
				existing.Owner,
				existing.OwnerID,
				existing.Visibility,
			)
		}
		if err := k.clearLegacyJournals(); err != nil {
			return AppCredentials{}, err
		}
		return existing, nil
	}
	if err := k.saveAppLocked(creds, true, false); err != nil {
		return AppCredentials{}, err
	}
	if err := k.clearLegacyJournals(); err != nil {
		return AppCredentials{}, err
	}
	return creds, nil
}

func (k *Keystore) loadAppFrom(dir string) (AppCredentials, error) {
	keyPath := filepath.Join(dir, keyFileName)
	if _, err := os.Lstat(keyPath); errors.Is(err, fs.ErrNotExist) {
		return AppCredentials{}, ErrNoAppCredentials
	} else if err != nil {
		return AppCredentials{}, fmt.Errorf("keystore: lstat key: %w", err)
	}
	if err := k.assertPermissionsAt(dir); err != nil {
		return AppCredentials{}, err
	}

	keyPEM, err := os.ReadFile(keyPath) //nolint:gosec // path is keystore-internal, derived from the validated credentials root
	if err != nil {
		return AppCredentials{}, fmt.Errorf("keystore: read key: %w", err)
	}
	block, _ := pem.Decode(keyPEM)
	if block == nil || block.Type != "RSA PRIVATE KEY" {
		return AppCredentials{}, errors.New("keystore: key file is not an RSA PRIVATE KEY PEM")
	}
	key, err := x509.ParsePKCS1PrivateKey(block.Bytes)
	if err != nil {
		return AppCredentials{}, fmt.Errorf("keystore: parse key: %w", err)
	}

	metaRaw, err := os.ReadFile(filepath.Join(dir, metaFileName)) //nolint:gosec // path is keystore-internal, derived from the validated credentials root
	if err != nil {
		return AppCredentials{}, fmt.Errorf("keystore: read metadata: %w", err)
	}
	var meta appMetadata
	if err := json.Unmarshal(metaRaw, &meta); err != nil {
		return AppCredentials{}, fmt.Errorf("keystore: decode metadata: %w", err)
	}
	if meta.AppID <= 0 {
		return AppCredentials{}, fmt.Errorf("keystore: persisted credentials have invalid app id %d", meta.AppID)
	}
	if err := validateOwnerLogin(meta.Owner); err != nil {
		return AppCredentials{}, fmt.Errorf("keystore: persisted credentials: %w", err)
	}
	if _, err := appOwnerKey(meta.OwnerID); err != nil {
		return AppCredentials{}, fmt.Errorf("keystore: persisted credentials: %w", err)
	}
	if !meta.Visibility.valid() {
		return AppCredentials{}, fmt.Errorf("keystore: persisted credentials have invalid visibility %q", meta.Visibility)
	}
	keyID, err := appKeyID(key)
	if err != nil {
		return AppCredentials{}, err
	}
	if meta.KeyID == "" || meta.KeyID != keyID {
		return AppCredentials{}, errors.New("keystore: persisted key id does not match the private key")
	}
	authorityPending := false
	pendingPath := filepath.Join(dir, authorityPendingFileName)
	if info, err := os.Lstat(pendingPath); err == nil {
		if !info.Mode().IsRegular() || info.Size() != 0 {
			return AppCredentials{}, fmt.Errorf(
				"keystore: invalid pending authority marker: %w", ErrCredentialPermissions,
			)
		}
		authorityPending = true
	} else if !errors.Is(err, fs.ErrNotExist) {
		return AppCredentials{}, fmt.Errorf("keystore: inspect pending authority marker: %w", err)
	}

	return AppCredentials{
		Owner:            meta.Owner,
		OwnerID:          meta.OwnerID,
		Visibility:       meta.Visibility,
		KeyID:            meta.KeyID,
		AppID:            meta.AppID,
		Name:             meta.Name,
		Slug:             meta.Slug,
		ClientID:         meta.ClientID,
		Key:              key,
		WebhookSecret:    meta.WebhookSecret,
		ClientSecret:     meta.ClientSecret,
		AuthorityPending: authorityPending,
	}, nil
}

func (k *Keystore) loadRegistrationAt(appDir string, ownerID int64) (AppCredentials, error) {
	creds, err := k.loadAppFrom(appDir)
	if err != nil {
		return AppCredentials{}, err
	}
	if creds.OwnerID != ownerID {
		return AppCredentials{}, fmt.Errorf(
			"keystore: registration directory %q does not match persisted owner id %d",
			filepath.Base(appDir),
			creds.OwnerID,
		)
	}
	return creds, nil
}

func (k *Keystore) recoverSwap(appDir string, promoteStaging bool) error {
	active, err := realDirExists(appDir)
	if err != nil || active {
		return err
	}
	old, err := realDirExists(appDir + ".old")
	if err != nil {
		return err
	}
	staging, err := realDirExists(appDir + ".staging")
	if err != nil {
		return err
	}

	source := ""
	if old {
		source = appDir + ".old"
	} else if staging {
		if !promoteStaging {
			return k.clearSwapLeftovers(appDir)
		}
		source = appDir + ".staging"
	} else {
		return nil
	}
	if _, err := k.loadAppFrom(source); err != nil {
		if source == appDir+".staging" {
			if clearErr := k.clearSwapLeftovers(appDir); clearErr != nil {
				return errors.Join(fmt.Errorf("keystore: validate recoverable credentials: %w", err), clearErr)
			}
			return nil
		}
		return fmt.Errorf("keystore: validate recoverable credentials: %w", err)
	}
	if err := os.Rename(source, appDir); err != nil {
		return fmt.Errorf("keystore: recover active credentials: %w", err)
	}
	if err := atomicfile.SyncDir(filepath.Dir(appDir)); err != nil {
		return fmt.Errorf("keystore: sync recovered credentials: %w", err)
	}
	return k.clearSwapLeftovers(appDir)
}

func (k *Keystore) clearSwapLeftovers(appDir string) error {
	removed := false
	for _, leftover := range []string{appDir + ".staging", appDir + ".old"} {
		removedOne, err := removeSwapLeftover(leftover)
		if err != nil {
			return fmt.Errorf("keystore: clear leftover %s: %w", leftover, err)
		}
		removed = removed || removedOne
	}
	if removed {
		if err := atomicfile.SyncDir(filepath.Dir(appDir)); err != nil {
			return fmt.Errorf("keystore: sync leftover removal: %w", err)
		}
	}
	return nil
}

func removeSwapLeftover(path string) (bool, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if info.Mode()&os.ModeSymlink == 0 && info.IsDir() {
		if err := os.Chmod(path, 0o700); err != nil { //nolint:gosec // directory needs owner traversal for safe recursive cleanup
			return false, err
		}
	}
	if err := os.RemoveAll(path); err != nil {
		return false, err
	}
	return true, nil
}

func realDirExists(path string) (bool, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("keystore: lstat %s: %w", path, err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return false, fmt.Errorf("keystore: %s is not a real directory: %w", path, ErrCredentialPermissions)
	}
	return true, nil
}

func (k *Keystore) assertPermissionsAt(appDir string) error {
	for _, dir := range []string{k.root, k.dir, appDir} {
		if err := assertMode(dir, true); err != nil {
			return err
		}
	}
	for _, name := range []string{keyFileName, metaFileName, authorityPendingFileName} {
		path := filepath.Join(appDir, name)
		if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err := assertMode(path, false); err != nil {
			return err
		}
	}
	return nil
}

func (k *Keystore) hasLegacyLayout() (bool, error) {
	for _, journal := range []string{k.dir + ".legacy", k.dir + ".old", k.dir + ".staging"} {
		if exists, err := realDirExists(journal); err != nil {
			return false, err
		} else if exists {
			return true, nil
		}
	}
	return legacyFilesExist(k.dir)
}

func (k *Keystore) legacySourceDir() (string, error) {
	legacyDir := k.dir + ".legacy"
	if exists, err := realDirExists(legacyDir); err != nil {
		return "", err
	} else if exists {
		return legacyDir, nil
	}
	if exists, err := legacyFilesExist(k.dir); err != nil {
		return "", err
	} else if exists {
		return k.dir, nil
	}
	for _, journal := range []string{k.dir + ".old", k.dir + ".staging"} {
		if exists, err := realDirExists(journal); err != nil {
			return "", err
		} else if exists {
			return journal, nil
		}
	}
	return "", ErrNoAppCredentials
}

func legacyFilesExist(dir string) (bool, error) {
	info, err := os.Lstat(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("keystore: inspect registration root: %w", err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return false, fmt.Errorf("keystore: %s is not a real directory: %w", dir, ErrCredentialPermissions)
	}
	for _, name := range []string{keyFileName, metaFileName} {
		_, err := os.Lstat(filepath.Join(dir, name))
		if err == nil {
			return true, nil
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return false, fmt.Errorf("keystore: inspect legacy %s: %w", name, err)
		}
	}
	return false, nil
}

func (k *Keystore) clearLegacyJournals() error {
	removed := false
	for _, journal := range []string{k.dir + ".legacy", k.dir + ".old", k.dir + ".staging"} {
		removedOne, err := removeSwapLeftover(journal)
		if err != nil {
			return fmt.Errorf("keystore: clear legacy journal %s: %w", journal, err)
		}
		removed = removed || removedOne
	}
	if removed {
		if err := atomicfile.SyncDir(k.root); err != nil {
			return fmt.Errorf("keystore: sync legacy migration: %w", err)
		}
	}
	return nil
}

func (k *Keystore) loadLegacyAppFrom(dir string) (AppCredentials, error) {
	if err := assertMode(k.root, true); err != nil {
		return AppCredentials{}, err
	}
	if err := assertMode(dir, true); err != nil {
		return AppCredentials{}, err
	}
	for _, name := range []string{keyFileName, metaFileName} {
		if err := assertMode(filepath.Join(dir, name), false); err != nil {
			return AppCredentials{}, err
		}
	}
	keyPEM, err := os.ReadFile(filepath.Join(dir, keyFileName)) //nolint:gosec // legacy path is fixed beneath the validated credentials root
	if err != nil {
		return AppCredentials{}, fmt.Errorf("keystore: read legacy key: %w", err)
	}
	block, _ := pem.Decode(keyPEM)
	if block == nil || block.Type != "RSA PRIVATE KEY" {
		return AppCredentials{}, errors.New("keystore: legacy key file is not an RSA PRIVATE KEY PEM")
	}
	key, err := x509.ParsePKCS1PrivateKey(block.Bytes)
	if err != nil {
		return AppCredentials{}, fmt.Errorf("keystore: parse legacy key: %w", err)
	}
	metaRaw, err := os.ReadFile(filepath.Join(dir, metaFileName)) //nolint:gosec // legacy path is fixed beneath the validated credentials root
	if err != nil {
		return AppCredentials{}, fmt.Errorf("keystore: read legacy metadata: %w", err)
	}
	var meta legacyAppMetadata
	if err := json.Unmarshal(metaRaw, &meta); err != nil {
		return AppCredentials{}, fmt.Errorf("keystore: decode legacy metadata: %w", err)
	}
	if meta.AppID <= 0 {
		return AppCredentials{}, fmt.Errorf("keystore: legacy credentials have invalid app id %d", meta.AppID)
	}
	return AppCredentials{
		AppID:         meta.AppID,
		Slug:          meta.Slug,
		ClientID:      meta.ClientID,
		Key:           key,
		WebhookSecret: meta.WebhookSecret,
		ClientSecret:  meta.ClientSecret,
	}, nil
}

func (k *Keystore) assertWithdrawalDirs() error {
	if err := k.assertWithdrawalRoot(k.root); err != nil {
		return err
	}
	exists, err := realDirExists(k.dir)
	if err != nil {
		return err
	}
	if !exists {
		return ErrNoAppRegistration
	}
	if err := k.assertWithdrawalRoot(k.dir); err != nil {
		return err
	}
	quarantineDir := k.dir + quarantineDirSuffix
	quarantineExists, err := realDirExists(quarantineDir)
	if err != nil {
		return err
	}
	if !quarantineExists {
		return nil
	}
	return k.assertWithdrawalRoot(quarantineDir)
}

func (k *Keystore) assertWithdrawalTargets(appDir string) error {
	sources, err := k.quarantineSources(appDir)
	if err != nil {
		return err
	}
	quarantineDir := k.dir + quarantineDirSuffix
	for _, source := range sources {
		target := filepath.Join(quarantineDir, filepath.Base(source))
		exists, err := realDirExists(target)
		if err != nil {
			return err
		}
		if exists {
			return fmt.Errorf("keystore: quarantine record already exists at %s: %w", target, ErrCredentialPermissions)
		}
	}
	return nil
}

func rootUsable(dir string) (bool, error) {
	info, err := os.Lstat(dir)
	if err != nil {
		return false, fmt.Errorf("keystore: lstat %s: %w", dir, err)
	}
	return info.Mode().Perm()&0o700 == 0o700, nil
}

func assertMode(path string, dir bool) error {
	info, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("keystore: lstat %s: %w", path, err)
	}
	if info.Mode()&os.ModeSymlink != 0 || info.IsDir() != dir {
		return fmt.Errorf("keystore: %s is not the expected kind: %w", path, ErrCredentialPermissions)
	}
	if info.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("keystore: %s is mode %04o: %w", path, info.Mode().Perm(), ErrCredentialPermissions)
	}
	return nil
}

func narrowDir(dir string) error {
	info, err := os.Stat(dir)
	if err != nil {
		return fmt.Errorf("keystore: stat %s: %w", dir, err)
	}
	if info.Mode().Perm()&0o077 == 0 {
		return nil
	}
	if err := os.Chmod(dir, info.Mode().Perm()&^0o077); err != nil {
		return fmt.Errorf("keystore: narrow %s: %w", dir, err)
	}
	return nil
}

func rejectNonDir(path string) error {
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("keystore: lstat %s: %w", path, err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return fmt.Errorf("keystore: %s is not a real directory: %w", path, ErrCredentialPermissions)
	}
	return nil
}

func writeFileExclSync(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) //nolint:gosec // keystore-internal path under the validated credentials root
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return atomicfile.SyncDir(filepath.Dir(path))
}

func mkdirAllSync(dir string) error {
	prefix := string(filepath.Separator)
	for part := range strings.SplitSeq(strings.TrimPrefix(filepath.Clean(dir), string(filepath.Separator)), string(filepath.Separator)) {
		prefix = filepath.Join(prefix, part)
		info, err := os.Lstat(prefix)
		if errors.Is(err, fs.ErrNotExist) {
			break
		}
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("keystore: %s is a symlink: %w", prefix, ErrCredentialPermissions)
		}
	}

	base := dir
	for {
		if _, err := os.Lstat(base); err == nil {
			break
		} else if !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		parent := filepath.Dir(base)
		if parent == base {
			break
		}
		base = parent
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	for cur := dir; ; cur = filepath.Dir(cur) {
		if err := atomicfile.SyncDir(cur); err != nil {
			return err
		}
		if cur == base || filepath.Dir(cur) == cur {
			return nil
		}
	}
}

type AppVisibility string

const (
	AppVisibilityPrivate AppVisibility = "private"
	AppVisibilityPublic  AppVisibility = "public"
)

var AllAppVisibilities = []AppVisibility{AppVisibilityPrivate, AppVisibilityPublic}

func (v AppVisibility) valid() bool {
	switch v {
	case AppVisibilityPrivate, AppVisibilityPublic:
		return true
	default:
		return false
	}
}

type AppCredentials struct {
	Owner            string
	OwnerID          int64
	Visibility       AppVisibility
	KeyID            string
	AppID            int64
	Name             string
	Slug             string
	ClientID         string
	Key              *rsa.PrivateKey
	WebhookSecret    Secret
	ClientSecret     Secret
	AuthorityPending bool
}

func (c AppCredentials) String() string {
	return fmt.Sprintf("publish.AppCredentials{Owner:%q, OwnerID:%d, Visibility:%q, KeyID:%q, AppID:%d, Name:%q, Slug:%q, ClientID:%q, Key:%s, WebhookSecret:%s, ClientSecret:%s}",
		c.Owner, c.OwnerID, c.Visibility, c.KeyID, c.AppID, c.Name, c.Slug, c.ClientID, redacted, redacted, redacted)
}

func (c AppCredentials) GoString() string { return c.String() }

func (c AppCredentials) Format(f fmt.State, _ rune) {
	io.WriteString(f, c.String()) //nolint:errcheck,gosec // fmt.State writes cannot be usefully handled
}

func (c AppCredentials) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct {
		Owner         string        `json:"owner"`
		OwnerID       int64         `json:"owner_id"`
		Visibility    AppVisibility `json:"visibility"`
		KeyID         string        `json:"key_id"`
		AppID         int64         `json:"app_id"`
		Name          string        `json:"name"`
		Slug          string        `json:"slug"`
		ClientID      string        `json:"client_id"`
		Key           string        `json:"key"`
		WebhookSecret string        `json:"webhook_secret"`
		ClientSecret  string        `json:"client_secret"`
	}{
		c.Owner,
		c.OwnerID,
		c.Visibility,
		c.KeyID,
		c.AppID,
		c.Name,
		c.Slug,
		c.ClientID,
		redacted,
		redacted,
		redacted,
	})
}

type appMetadata struct {
	Owner         string        `json:"owner"`
	OwnerID       int64         `json:"owner_id"`
	Visibility    AppVisibility `json:"visibility"`
	KeyID         string        `json:"key_id"`
	AppID         int64         `json:"app_id"`
	Name          string        `json:"name"`
	Slug          string        `json:"slug"`
	ClientID      string        `json:"client_id"`
	WebhookSecret Secret        `json:"webhook_secret"`
	ClientSecret  Secret        `json:"client_secret"`
}

type legacyAppMetadata struct {
	AppID         int64  `json:"app_id"`
	Slug          string `json:"slug"`
	ClientID      string `json:"client_id"`
	WebhookSecret Secret `json:"webhook_secret"`
	ClientSecret  Secret `json:"client_secret"`
}

func validateOwnerLogin(owner string) error {
	if owner == "" || strings.TrimSpace(owner) != owner {
		return errors.New("keystore: registration owner is empty or has surrounding whitespace")
	}
	if len(owner) > 39 {
		return fmt.Errorf("keystore: registration owner %q exceeds GitHub's login limit", owner)
	}
	for i, char := range owner {
		if (char >= 'a' && char <= 'z') || (char >= 'A' && char <= 'Z') || (char >= '0' && char <= '9') {
			continue
		}
		if char == '-' && i > 0 && i < len(owner)-1 {
			continue
		}
		return fmt.Errorf("keystore: registration owner %q is not a GitHub login", owner)
	}
	return nil
}

func appOwnerKey(ownerID int64) (string, error) {
	if ownerID <= 0 {
		return "", fmt.Errorf("keystore: registration owner id %d is invalid", ownerID)
	}
	return strconv.FormatInt(ownerID, 10), nil
}

func appKeyID(key *rsa.PrivateKey) (string, error) {
	if key == nil {
		return "", errors.New("keystore: cannot fingerprint a nil private key")
	}
	publicDER, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		return "", fmt.Errorf("keystore: encode public key for fingerprint: %w", err)
	}
	digest := sha256.Sum256(publicDER)
	return "SHA256:" + base64.StdEncoding.EncodeToString(digest[:]), nil
}

func resolveExisting(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	rest := ""
	for cur := filepath.Clean(abs); ; {
		resolved, err := filepath.EvalSymlinks(cur)
		if err == nil {
			return filepath.Join(resolved, rest), nil
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return "", fmt.Errorf("no existing ancestor for %s", abs)
		}
		rest = filepath.Join(filepath.Base(cur), rest)
		cur = parent
	}
}

func pathContains(outer, inner string) bool {
	rel, err := filepath.Rel(outer, inner)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}
