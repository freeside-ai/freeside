package ward

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"unicode"
	"unicode/utf8"

	"github.com/freeside-ai/freeside/daemon/internal/gitrun"
)

const (
	seedOverBudgetReason       = "seed source exceeds the byte budget"
	seedConfigOverBudgetReason = "canonical seed git config exceeds the byte budget"
)

const gitHeadPath = ".git/HEAD"

const maxGitHeadBytes = 41

func stageSeedSource(cfg Config, dir, declaredRepo string, declaredRepositoryID int64, snapshot string) (digest string, err error) {
	if cfg.SeedRoot == "" {
		return "", failf(CheckWorkspaceSeeding, "backend is not configured with a seed root")
	}
	anchor, err := os.OpenRoot(cfg.SeedRoot)
	if err != nil {
		return "", failf(CheckWorkspaceSeeding, "seed root could not be opened")
	}
	defer anchor.Close() //nolint:errcheck // read-only handle
	rel, err := filepath.Rel(cfg.SeedRoot, dir)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		return "", failf(CheckWorkspaceSeeding, "seed source does not resolve under the daemon's seed root")
	}
	srcRoot, err := anchor.OpenRoot(filepath.ToSlash(rel))
	if err != nil {
		return "", failf(CheckWorkspaceSeeding, "seed source could not be opened under the daemon's seed root")
	}
	defer srcRoot.Close() //nolint:errcheck // read-only handle
	snapshotRoot, err := os.OpenRoot(snapshot)
	if err != nil {
		return "", failf(CheckWorkspaceSeeding, "seed snapshot could not be opened")
	}
	defer snapshotRoot.Close() //nolint:errcheck // gate-owned snapshot handle

	remaining := cfg.MaxSeedBytes
	var entries, gitConfigContentIndex int
	var gitConfigSourceBytes int64
	gitConfigContentIndex = -1
	var contentLines, execPaths, dirPaths []string
	walkErr := walkRoot(srcRoot, func(rel string, d fs.DirEntry) (bool, error) {
		entries++
		if cfg.MaxSeedEntries > 0 && entries > cfg.MaxSeedEntries {
			return false, failf(CheckWorkspaceSeeding, "seed source exceeds the entry budget of %d", cfg.MaxSeedEntries)
		}
		if rel != "." && osMetadataName(d.Name()) {
			info, infoErr := d.Info()
			if infoErr != nil {
				return false, failf(CheckWorkspaceSeeding, "seed source OS metadata entry could not be examined")
			}
			if info.Mode().IsRegular() {
				return false, nil
			}
			return false, failf(CheckWorkspaceSeeding, "seed source contains a non-regular OS metadata entry")
		}
		if strings.ContainsAny(rel, "\n\r") {
			return false, failf(CheckWorkspaceSeeding, "seed source contains a path with a line break")
		}
		switch {
		case d.IsDir():
			if rel != "." {
				if mkErr := snapshotRoot.Mkdir(filepath.FromSlash(rel), 0o700); mkErr != nil {
					return false, failf(CheckWorkspaceSeeding, "seed snapshot directory could not be created")
				}
			}
			dirPaths = append(dirPaths, findPath(rel))
			return true, nil
		case d.Type()&fs.ModeSymlink != 0:
			return false, failf(CheckWorkspaceSeeding, "seed source contains a symbolic link")
		case !d.Type().IsRegular():
			return false, failf(CheckWorkspaceSeeding, "seed source contains a non-regular file")
		}
		sum, written, perm, copyErr := copySeedFile(srcRoot, snapshotRoot, rel, remaining)
		if copyErr != nil {
			return false, copyErr
		}
		remaining -= written
		contentLine := sum + "  " + findPath(rel)
		if filepath.ToSlash(rel) == ".git/config" {
			gitConfigContentIndex = len(contentLines)
			gitConfigSourceBytes = written
		}
		contentLines = append(contentLines, contentLine)
		if perm&0o100 != 0 {
			execPaths = append(execPaths, findPath(rel))
		}
		return false, nil
	})
	if walkErr != nil {
		var failure *ConformanceFailure
		if errors.As(walkErr, &failure) {
			return "", walkErr
		}
		return "", failf(CheckWorkspaceSeeding, "seed source could not be walked")
	}
	head, err := snapshotRoot.Lstat(filepath.FromSlash(gitHeadPath))
	if err != nil || !head.Mode().IsRegular() {
		return "", failf(CheckWorkspaceSeeding, "seed source does not carry a regular %s", gitHeadPath)
	}
	if head.Size() > maxGitHeadBytes {
		return "", failf(CheckWorkspaceSeeding, "seed source carries an oversized %s", gitHeadPath)
	}
	if err := canonicalizeSeedRepoBinding(snapshotRoot, declaredRepo, declaredRepositoryID); err != nil {
		return "", err
	}
	if gitConfigContentIndex < 0 {
		return "", failf(CheckWorkspaceSeeding, "seed source carries no git config to bind it to a repository")
	}
	configInfo, err := snapshotRoot.Stat(".git/config")
	if err != nil || !configInfo.Mode().IsRegular() {
		return "", failf(CheckWorkspaceSeeding, "canonical seed git config could not be examined")
	}
	if growth := configInfo.Size() - gitConfigSourceBytes; growth > remaining {
		return "", failf(CheckWorkspaceSeeding, seedConfigOverBudgetReason)
	}
	configSum, err := rootFileSHA256(snapshotRoot, ".git/config")
	if err != nil {
		return "", failf(CheckWorkspaceSeeding, "canonical seed git config could not be hashed")
	}
	contentLines[gitConfigContentIndex] = configSum + "  ./.git/config"
	return treeDigest(contentLines, execPaths, dirPaths), nil
}

func osMetadataName(base string) bool {
	return base == ".DS_Store" || base == "Icon\r" || strings.HasPrefix(base, "._")
}

func checkCanonicalSeedWorkspaceClean(ctx context.Context, dir string, maxEntries int, scratchParent string) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return failf(CheckWorkspaceSeeding, "workspace cleanliness could not be checked")
	}
	defer root.Close() //nolint:errcheck // read-only checkout handle
	if _, err := root.Lstat(".git"); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return failf(CheckWorkspaceSeeding, "workspace cleanliness could not be checked")
	}

	scratch, err := os.MkdirTemp(scratchParent, "freeside-ward-git-status-")
	if err != nil {
		return failf(CheckWorkspaceSeeding, "workspace cleanliness could not be checked")
	}
	defer os.RemoveAll(scratch) //nolint:errcheck // best-effort cleanup of empty Git scratch state
	runner, err := gitrun.New(gitrun.Options{
		Scratch: scratch,
		ConfigExtra: []string{
			"-c", "safe.directory=" + dir,
			"-c", "core.worktree=" + dir,
			"-c", "core.filemode=true",
			"-c", "core.ignorecase=false",
			"-c", "core.untrackedCache=false",
		},
	})
	if err != nil {
		return failf(CheckWorkspaceSeeding, "workspace cleanliness could not be checked")
	}
	dirtyPath := ""
	dirty := func(path string) error {
		dirtyPath = path
		return errWorkspaceStatusDirty
	}
	indexed := func(record []byte) error {
		tab := bytes.IndexByte(record, '\t')
		if tab < 0 {
			return errWorkspaceStatusMalformed
		}
		fields := bytes.Fields(record[:tab])
		if len(fields) != 3 {
			return errWorkspaceStatusMalformed
		}
		path, err := workspaceStatusPath(record[tab+1:])
		if err != nil {
			return err
		}
		mode, stage := string(fields[0]), string(fields[2])
		if (mode != "100644" && mode != "100755") || stage != "0" {
			return dirty(path)
		}
		return nil
	}
	if err := runWorkspaceStatusRecords(
		ctx, runner, maxEntries, indexed, "-C", dir, "ls-files", "-z", "--stage",
	); err != nil {
		return workspaceStatusFailure(err, dirtyPath, maxEntries)
	}
	tracked := func(record []byte) error {
		if len(record) < 3 || record[1] != ' ' {
			return errWorkspaceStatusMalformed
		}
		path, err := workspaceStatusPath(record[2:])
		if err != nil {
			return err
		}
		if record[0] != 'H' || osMetadataName(filepath.Base(filepath.FromSlash(path))) {
			return dirty(path)
		}
		return nil
	}
	if err := runWorkspaceStatusRecords(
		ctx, runner, maxEntries, tracked, "-C", dir, "ls-files", "-z", "-v", "--cached",
	); err != nil {
		return workspaceStatusFailure(err, dirtyPath, maxEntries)
	}

	status := func(record []byte) error {
		if len(record) < 4 || record[2] != ' ' {
			return errWorkspaceStatusMalformed
		}
		state := string(record[:2])
		path, err := workspaceStatusPath(record[3:])
		if err != nil {
			return err
		}
		if state == "??" {
			allowed, err := regularOSMetadata(root, path)
			if err != nil {
				return err
			}
			if allowed {
				return nil
			}
		}
		return dirty(path)
	}
	if err := runWorkspaceStatusRecords(
		ctx, runner, maxEntries, status, "-C", dir, "status", "--porcelain=v1", "-z",
		"--untracked-files=all", "--no-renames", "--ignore-submodules=all",
	); err != nil {
		return workspaceStatusFailure(err, dirtyPath, maxEntries)
	}

	ignored := func(record []byte) error {
		path, err := workspaceStatusPath(record)
		if err != nil {
			return err
		}
		allowed, err := regularOSMetadata(root, path)
		if err != nil {
			return err
		}
		if allowed {
			return nil
		}
		return dirty(path)
	}
	if err := runWorkspaceStatusRecords(
		ctx, runner, maxEntries, ignored,
		"-C", dir, "ls-files", "-z", "--others", "--ignored", "--exclude-standard",
	); err != nil {
		return workspaceStatusFailure(err, dirtyPath, maxEntries)
	}
	return nil
}

func CheckCanonicalSeedWorkspaceClean(ctx context.Context, dir string, maxEntries int) error {
	return checkCanonicalSeedWorkspaceClean(ctx, dir, maxEntries, filepath.Clean(os.TempDir()))
}

const maxWorkspaceStatusRecordBytes = 1 << 20

var (
	errWorkspaceStatusDirty     = errors.New("workspace status found dirt")
	errWorkspaceStatusMalformed = errors.New("workspace status is malformed")
	errWorkspaceStatusBudget    = errors.New("workspace status exceeds the entry budget")
)

type nulRecordWriter struct {
	pending    []byte
	records    int
	maxRecords int
	consume    func([]byte) error
	err        error
}

func (w *nulRecordWriter) Write(p []byte) (int, error) {
	written := 0
	for len(p) > 0 {
		end := bytes.IndexByte(p, 0)
		if end < 0 {
			if len(w.pending)+len(p) > maxWorkspaceStatusRecordBytes {
				w.err = errWorkspaceStatusMalformed
				return written, w.err
			}
			w.pending = append(w.pending, p...)
			return written + len(p), nil
		}
		if len(w.pending)+end > maxWorkspaceStatusRecordBytes {
			w.err = errWorkspaceStatusMalformed
			return written, w.err
		}
		w.pending = append(w.pending, p[:end]...)
		written += end + 1
		p = p[end+1:]
		w.records++
		if w.maxRecords > 0 && w.records > w.maxRecords {
			w.err = errWorkspaceStatusBudget
			return written, w.err
		}
		if err := w.consume(w.pending); err != nil {
			w.err = err
			return written, err
		}
		w.pending = w.pending[:0]
	}
	return written, nil
}

func runWorkspaceStatusRecords(
	ctx context.Context,
	runner *gitrun.Runner,
	maxRecords int,
	consume func([]byte) error,
	args ...string,
) error {
	w := &nulRecordWriter{maxRecords: maxRecords, consume: consume}
	runErr := runner.RunTo(ctx, nil, w, args...)
	if w.err != nil {
		return w.err
	}
	if runErr != nil || len(w.pending) != 0 {
		return errWorkspaceStatusMalformed
	}
	return nil
}

func workspaceStatusPath(raw []byte) (string, error) {
	path := string(raw)
	if path == "" || !filepath.IsLocal(filepath.FromSlash(path)) {
		return "", errWorkspaceStatusMalformed
	}
	return path, nil
}

func regularOSMetadata(root *os.Root, path string) (bool, error) {
	localPath := filepath.FromSlash(path)
	if !osMetadataName(filepath.Base(localPath)) {
		return false, nil
	}
	info, err := root.Lstat(localPath)
	if errors.Is(err, os.ErrNotExist) {
		return true, nil
	}
	if err != nil {
		return false, errWorkspaceStatusMalformed
	}
	return info.Mode().IsRegular(), nil
}

func workspaceStatusFailure(err error, dirtyPath string, maxEntries int) error {
	switch {
	case errors.Is(err, errWorkspaceStatusDirty):
		return failf(CheckWorkspaceSeeding, "workspace not clean: %s", printableWorkspacePath(dirtyPath))
	case errors.Is(err, errWorkspaceStatusBudget):
		return failf(CheckWorkspaceSeeding, "seed source exceeds the entry budget of %d", maxEntries)
	default:
		return failf(CheckWorkspaceSeeding, "workspace cleanliness could not be checked")
	}
}

func printableWorkspacePath(path string) string {
	unsafe := func(r rune) bool {
		return unicode.IsControl(r) || unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp)
	}
	if strings.IndexFunc(path, unsafe) >= 0 || !utf8.ValidString(path) {
		return strconv.QuoteToGraphic(path)
	}
	return path
}

func findPath(rel string) string {
	if rel == "." {
		return "."
	}
	return "./" + filepath.ToSlash(rel)
}

func copySeedFile(source, destination *os.Root, rel string, budget int64) (sum string, written int64, perm fs.FileMode, err error) {
	rootPath := filepath.FromSlash(rel)
	in, err := source.OpenFile(rootPath, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return "", 0, 0, failf(CheckWorkspaceSeeding, "seed source entry could not be opened without following a link")
	}
	defer in.Close() //nolint:errcheck // read-only handle
	st, err := in.Stat()
	if err != nil {
		return "", 0, 0, failf(CheckWorkspaceSeeding, "seed source entry could not be examined")
	}
	if !st.Mode().IsRegular() {
		return "", 0, 0, failf(CheckWorkspaceSeeding, "seed source entry is not a regular file")
	}
	perm = st.Mode().Perm()
	out, err := destination.OpenFile(rootPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, perm)
	if err != nil {
		return "", 0, 0, failf(CheckWorkspaceSeeding, "seed snapshot entry could not be created")
	}
	h := sha256.New()
	written, copyErr := io.Copy(io.MultiWriter(out, h), io.LimitReader(in, budget+1))
	closeErr := out.Close()
	if copyErr != nil {
		return "", 0, 0, failf(CheckWorkspaceSeeding, "seed source entry could not be staged")
	}
	if closeErr != nil {
		return "", 0, 0, failf(CheckWorkspaceSeeding, "seed snapshot entry could not be closed")
	}
	if written > budget {
		return "", 0, 0, failf(CheckWorkspaceSeeding, seedOverBudgetReason)
	}
	return hex.EncodeToString(h.Sum(nil)), written, perm, nil
}

const (
	seedRepoBindingSectionName = "freeside"
	seedRepoBindingSubsection  = "transport"
	seedRepoBindingName        = "repo"
	seedRepoBindingIDPath      = ".git/freeside-repository-id"
	seedWorkerGitName          = "Freeside Worker"
	seedWorkerGitEmail         = "worker@freeside.invalid"
	maxGitConfigBytes          = 1 << 20
	maxRepositoryIDBytes       = 64
)

var seedGitConfigKeys = map[string]bool{
	"core.bare":                    true,
	"core.filemode":                true,
	"core.ignorecase":              true,
	"core.logallrefupdates":        true,
	"core.precomposeunicode":       true,
	"core.repositoryformatversion": true,
	"core.symlinks":                true,
	"extensions.objectformat":      true,
	"freeside.transport.repo":      true,
}

var seedGitConfigKeyOrder = []string{
	"core.repositoryformatversion",
	"core.filemode",
	"core.bare",
	"core.logallrefupdates",
	"core.symlinks",
	"core.ignorecase",
	"core.precomposeunicode",
	"extensions.objectformat",
	"freeside.transport.repo",
}

func canonicalizeSeedRepoBinding(root *os.Root, declaredRepo string, declaredRepositoryID int64) error {
	for _, path := range []string{".git/commondir", ".git/config.worktree"} {
		if _, err := root.Lstat(filepath.FromSlash(path)); err == nil {
			return failf(CheckWorkspaceSeeding, "seed source git config uses an alternate layout")
		} else if !errors.Is(err, os.ErrNotExist) {
			return failf(CheckWorkspaceSeeding, "seed source git config layout could not be examined")
		}
	}
	f, err := root.Open(".git/config")
	if err != nil {
		return failf(CheckWorkspaceSeeding, "seed source carries no readable git config to bind it to a repository")
	}
	defer f.Close() //nolint:errcheck // read-only handle
	data, err := io.ReadAll(io.LimitReader(f, maxGitConfigBytes+1))
	if err != nil {
		return failf(CheckWorkspaceSeeding, "seed source git config could not be read")
	}
	if len(data) > maxGitConfigBytes {
		return failf(CheckWorkspaceSeeding, "seed source git config exceeds the readable budget")
	}
	text := string(data)
	if strings.Contains(strings.ToLower(text), "[include") {
		return failf(CheckWorkspaceSeeding, "seed source git config carries an include directive")
	}

	values := make(map[string]string)
	var section, subsection string
	for _, line := range strings.Split(text, "\n") {
		t := strings.TrimSpace(strings.TrimSuffix(line, "\r"))
		if strings.HasPrefix(t, "[") {
			if end := strings.IndexByte(t, ']'); end >= 0 && strings.Contains(t[:end+1], `\`) {
				return failf(CheckWorkspaceSeeding, "seed source git config carries an escaped section header")
			}
			var ok bool
			section, subsection, ok = parseSeedGitConfigSection(t)
			if !ok {
				return failf(CheckWorkspaceSeeding, "seed source git config carries a malformed section header")
			}
			continue
		}
		if t == "" || strings.HasPrefix(t, "#") || strings.HasPrefix(t, ";") {
			continue
		}
		name, value, ok := strings.Cut(t, "=")
		name = strings.TrimSpace(name)
		key := strings.ToLower(section)
		if subsection != "" {
			key += "." + subsection
		}
		key += "." + strings.ToLower(name)
		if !seedGitConfigKeys[key] {
			return failf(CheckWorkspaceSeeding, "seed source git config carries a non-daemon key")
		}
		if !ok {
			return failf(CheckWorkspaceSeeding, "seed source git config carries an implicit or missing value")
		}
		value = strings.TrimSpace(value)
		if _, duplicate := values[key]; duplicate {
			return failf(CheckWorkspaceSeeding, "seed source git config carries a repeated key")
		}
		if !validSeedGitConfigValue(key, value, declaredRepo) {
			return failf(CheckWorkspaceSeeding, "seed source git config carries a non-daemon value")
		}
		values[key] = value
	}

	repoKey := seedRepoBindingSectionName + "." + seedRepoBindingSubsection + "." + seedRepoBindingName
	if _, ok := values[repoKey]; !ok {
		return failf(CheckWorkspaceSeeding, "seed source git config does not carry exactly one repository binding")
	}
	idFile, err := root.Open(filepath.FromSlash(seedRepoBindingIDPath))
	if err != nil {
		return failf(CheckWorkspaceSeeding, "seed source carries no readable canonical repository id binding")
	}
	defer idFile.Close() //nolint:errcheck // read-only handle
	idData, err := io.ReadAll(io.LimitReader(idFile, maxRepositoryIDBytes+1))
	if err != nil || len(idData) > maxRepositoryIDBytes {
		return failf(CheckWorkspaceSeeding, "seed source canonical repository id binding could not be read")
	}
	idText := strings.TrimSuffix(string(idData), "\n")
	repositoryID, err := strconv.ParseInt(idText, 10, 64)
	if err != nil || repositoryID <= 0 || idText != strconv.FormatInt(repositoryID, 10) {
		return failf(CheckWorkspaceSeeding, "seed source carries an invalid canonical repository id binding")
	}
	if repositoryID != declaredRepositoryID {
		return failf(CheckWorkspaceSeeding, "seed source is bound to a different repository identity than the declared base")
	}
	if err := root.WriteFile(".git/config", []byte(canonicalSeedGitConfig(values)), 0o600); err != nil {
		return failf(CheckWorkspaceSeeding, "canonical seed git config could not be written")
	}
	return nil
}

func validSeedGitConfigValue(key, value, declaredRepo string) bool {
	switch key {
	case "core.repositoryformatversion":
		return value == "0"
	case "core.bare":
		return value == "false"
	case "core.logallrefupdates":
		return value == "true"
	case "extensions.objectformat":
		return value == "sha1"
	case "core.filemode", "core.ignorecase", "core.precomposeunicode", "core.symlinks":
		return value == "true" || value == "false"
	case seedRepoBindingSectionName + "." + seedRepoBindingSubsection + "." + seedRepoBindingName:
		return value == declaredRepo && !strings.ContainsAny(value, "\"\\")
	}
	return false
}

func canonicalSeedGitConfig(values map[string]string) string {
	var b strings.Builder
	section := ""
	for _, key := range seedGitConfigKeyOrder {
		value, ok := values[key]
		if !ok {
			continue
		}
		keySection, name, _ := strings.Cut(key, ".")
		if key == seedRepoBindingSectionName+"."+seedRepoBindingSubsection+"."+seedRepoBindingName {
			keySection = seedRepoBindingSectionName + ` "` + seedRepoBindingSubsection + `"`
			name = seedRepoBindingName
		}
		if keySection != section {
			b.WriteByte('[')
			b.WriteString(keySection)
			b.WriteString("]\n")
			section = keySection
		}
		b.WriteByte('\t')
		b.WriteString(name)
		b.WriteString(" = ")
		b.WriteString(value)
		b.WriteByte('\n')
	}
	b.WriteString("[user]\n\tname = ")
	b.WriteString(seedWorkerGitName)
	b.WriteString("\n\temail = ")
	b.WriteString(seedWorkerGitEmail)
	b.WriteByte('\n')
	return b.String()
}

func parseSeedGitConfigSection(line string) (section, subsection string, ok bool) {
	if len(line) < 3 || line[0] != '[' {
		return "", "", false
	}
	end := strings.IndexByte(line, ']')
	if end < 0 {
		return "", "", false
	}
	if trailing := strings.TrimSpace(line[end+1:]); trailing != "" &&
		!strings.HasPrefix(trailing, "#") && !strings.HasPrefix(trailing, ";") {
		return "", "", false
	}
	inner := strings.TrimSpace(line[1:end])
	if inner == "" {
		return "", "", false
	}
	if split := strings.IndexFunc(inner, unicode.IsSpace); split >= 0 {
		section = strings.ToLower(inner[:split])
		quoted := strings.TrimSpace(inner[split:])
		if section == "" || len(quoted) < 3 || quoted[0] != '"' ||
			quoted[len(quoted)-1] != '"' || strings.ContainsRune(quoted[1:len(quoted)-1], '"') {
			return "", "", false
		}
		return section, quoted[1 : len(quoted)-1], true
	}
	section, subsection, dotted := strings.Cut(inner, ".")
	if section == "" || dotted && subsection == "" {
		return "", "", false
	}
	if dotted {
		subsection = strings.ToLower(subsection)
	}
	return strings.ToLower(section), subsection, true
}

func fileSHA256(p string) (string, error) {
	f, err := os.Open(p) //nolint:gosec // a path the gate is in the middle of validating, under its own seed root
	if err != nil {
		return "", err
	}
	defer f.Close() //nolint:errcheck // read-only handle
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func rootFileSHA256(root *os.Root, rel string) (string, error) {
	f, err := root.Open(filepath.FromSlash(rel))
	if err != nil {
		return "", err
	}
	defer f.Close() //nolint:errcheck // read-only handle
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func treeDigest(contentLines, execPaths, dirPaths []string) string {
	return hex.EncodeToString(sha256Sum(
		digestLines(contentLines) + "\n" + digestLines(execPaths) + "\n" + digestLines(dirPaths) + "\n"))
}

func digestLines(lines []string) string {
	sort.Strings(lines)
	h := sha256.New()
	for _, l := range lines {
		h.Write([]byte(l))
		h.Write([]byte{'\n'})
	}
	return hex.EncodeToString(h.Sum(nil))
}

func sha256Sum(s string) []byte {
	sum := sha256.Sum256([]byte(s))
	return sum[:]
}

func (b runtimeOps) seedWorkspace(
	ctx context.Context, hs HandoffSpec, names handoffNames, st *runState, hooks runtimeSeedHooks,
) error {
	if hs.Seed.Mode != SeedBaseCheckout {
		return nil
	}
	snapshot, err := os.MkdirTemp(b.cfg.ScratchParent, "freeside-handoff-"+hs.RunID+"-seed-")
	if err != nil {
		return failw(CheckWorkspaceSeeding, err, "create seed snapshot directory: %v", err)
	}
	st.seedSnapshotDir = snapshot
	seedCfg := b.cfg.seedConfig()
	volumeBound := false
	if volumeBytes := hs.WorkspaceSizeMB << 20; volumeBytes < seedCfg.MaxSeedBytes {
		seedCfg.MaxSeedBytes = volumeBytes
		volumeBound = true
	}
	digest, err := stageSeedSource(
		seedCfg, hs.Seed.SourceDir, hs.Seed.Base.Repo, hs.Seed.Base.RepositoryID, snapshot,
	)
	if err != nil {
		var failure *ConformanceFailure
		if volumeBound && errors.As(err, &failure) &&
			(failure.Reason == seedOverBudgetReason || failure.Reason == seedConfigOverBudgetReason) {
			return failf(CheckWorkspaceSeeding,
				"seed source exceeds the %d MiB workspace volume", hs.WorkspaceSizeMB)
		}
		return err
	}
	if err := b.cfg.checkWorkspace(ctx, snapshot, b.cfg.MaxSeedEntries, b.cfg.ScratchParent); err != nil {
		return err
	}
	source := snapshot
	st.seedTreeDigest = digest
	readyDir, err := os.MkdirTemp(b.cfg.ScratchParent, "freeside-handoff-"+hs.RunID+"-ready-")
	if err != nil {
		return failw(CheckWorkspaceSeeding, err, "create seed sentinel directory: %v", err)
	}
	defer os.RemoveAll(readyDir) //nolint:errcheck // best-effort cleanup of a host scratch dir holding no run output
	if err := os.WriteFile(filepath.Join(readyDir, seedReadyFile), []byte("ready\n"), 0o600); err != nil {
		return failw(CheckWorkspaceSeeding, err, "write seed sentinel: %v", err)
	}

	spec := buildSeederSpec(seedCfg, hs, names, st.ownershipLabel)
	if hooks.seederCommand != nil {
		spec.Command = hooks.seederCommand(seedCfg)
	}
	copyIntoSeeder := b.copyIntoSeeder
	if hooks.copyIntoSeeder != nil {
		copyIntoSeeder = hooks.copyIntoSeeder
	}
	return b.runHelperRole(ctx, helperRole{
		spec: spec, label: "seeder container", claim: &st.seeder, owner: st.ownershipLabel,
		check: CheckWorkspaceSeeding, class: hs.Class, timeout: b.cfg.SeedTimeout,
		verify: func(rep InspectReport) error {
			return verifySeedRoleAllowlist(
				rep, spec, names.Workspace, b.cfg.WorkspaceTarget, CheckWorkspaceSeeding,
			)
		},
		afterStart: func(ctx context.Context) error {
			if err := copyIntoSeeder(ctx, names.Seeder, source, b.cfg.SeedStageDir); err != nil {
				return err
			}
			return copyIntoSeeder(ctx, names.Seeder, readyDir, b.cfg.SeedReadyDir)
		},
	})
}

func (b runtimeOps) observeSeededBase(
	ctx context.Context, hs HandoffSpec, names handoffNames, st *runState, hooks runtimeSeedHooks,
) (string, error) {
	if hs.Seed.Mode != SeedBaseCheckout {
		return "", nil
	}
	spec := buildObserverSpec(b.cfg.seedConfig(), hs, names, st.ownershipLabel)
	readBaseProof := b.readBaseProof
	if hooks.readBaseProof != nil {
		readBaseProof = hooks.readBaseProof
	}
	var observed string
	if err := b.runHelperRole(ctx, helperRole{
		spec: spec, label: "base observer container", claim: &st.observer, owner: st.ownershipLabel,
		check: CheckObservedBaseIdentity, class: hs.Class, timeout: b.cfg.SeedTimeout,
		verify: func(rep InspectReport) error {
			return verifySeedRoleAllowlist(
				rep, spec, names.Workspace, b.cfg.WorkspaceTarget, CheckObservedBaseIdentity,
			)
		},
		readProof: func(ctx context.Context) ([]byte, error) {
			var err error
			observed, err = readBaseProof(ctx, hs.RunID, names.Observer, st)
			return nil, err
		},
	}); err != nil {
		return "", err
	}

	if observed != hs.Seed.Base.BaseSHA {
		return "", failf(CheckObservedBaseIdentity, "workspace holds a different base than the one declared")
	}
	return observed, nil
}

func (b runtimeOps) readBaseProof(ctx context.Context, runID, id string, st *runState) (string, error) {
	dir, err := os.MkdirTemp(b.cfg.ScratchParent, "freeside-handoff-"+runID+"-base-")
	if err != nil {
		return "", failw(CheckObservedBaseIdentity, err, "create base proof directory: %v", err)
	}
	st.baseArchiveDir = dir
	defer func() {
		if err := os.RemoveAll(dir); err == nil {
			st.baseArchiveDir = ""
		}
	}()
	tarPath := filepath.Join(dir, "observer.tar")
	if err := b.materializeRootFS(ctx, id, tarPath, CheckObservedBaseIdentity); err != nil {
		return "", err
	}
	f, err := os.Open(tarPath) //nolint:gosec // gate-owned path under a fresh temp directory
	if err != nil {
		return "", failw(CheckObservedBaseIdentity, err, "open base proof archive: %v", err)
	}
	defer f.Close() //nolint:errcheck // read-only handle on a temp file removed above
	data, found, err := extractArchiveRegularFile(f, b.cfg.BaseProofPath, maxBaseProofBytes)
	if err != nil {
		return "", failw(CheckObservedBaseIdentity, err, "read base proof from observer rootfs: %v", err)
	}
	if !found {
		return "", failf(CheckObservedBaseIdentity, "base observer produced no proof")
	}
	return verifyBaseProof(data, st.ownershipLabel.Value, st.seedTreeDigest, nil)
}

const maxBaseProofBytes = 4 << 10

func (b runtimeOps) copyIntoSeeder(ctx context.Context, id, hostDir, targetDir string) error {
	ctx, cancel := context.WithTimeout(ctx, b.cfg.SeedTimeout)
	defer cancel()
	if err := b.rt.CopyIntoContainer(ctx, id, hostDir, targetDir); err != nil {
		return failw(CheckWorkspaceSeeding, err, "copy into seeder at %s: %v", targetDir, err)
	}
	return nil
}
