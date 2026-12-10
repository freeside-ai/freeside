package buildcache

import (
	"archive/tar"
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"testing/iotest"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/golden"
)

const (
	seedCacheProgVerb = "buildcache-seed-prog"
	goCacheEntrySize  = 175
)

type seedProgRequest struct {
	ID       int64  `json:"ID"`
	Command  string `json:"Command"`
	ActionID []byte `json:"ActionID,omitempty"`
	OutputID []byte `json:"OutputID,omitempty"`
	BodySize int64  `json:"BodySize,omitempty"`
}

type seedProgResponse struct {
	ID            int64      `json:"ID"`
	Err           string     `json:"Err,omitempty"`
	KnownCommands []string   `json:"KnownCommands,omitempty"`
	Miss          bool       `json:"Miss,omitempty"`
	OutputID      []byte     `json:"OutputID,omitempty"`
	Size          int64      `json:"Size,omitempty"`
	Time          *time.Time `json:"Time,omitempty"`
	DiskPath      string     `json:"DiskPath,omitempty"`
}

func TestMain(m *testing.M) {
	if len(os.Args) >= 2 && os.Args[1] == seedCacheProgVerb {
		for _, arg := range os.Args[2:] {
			if strings.HasPrefix(arg, "-test.") {
				fmt.Fprintf(os.Stderr, "%s: unexpected test flag %q\n", seedCacheProgVerb, arg)
				os.Exit(2)
			}
		}
		if len(os.Args) != 4 {
			fmt.Fprintf(os.Stderr, "%s: want host and destination directories\n", seedCacheProgVerb)
			os.Exit(2)
		}
		if err := runSeedCacheProg(os.Args[2], os.Args[3]); err != nil {
			fmt.Fprintf(os.Stderr, "%s: %v\n", seedCacheProgVerb, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func runSeedCacheProg(hostDir, dstDir string) error {
	out := bufio.NewWriter(os.Stdout)
	enc := json.NewEncoder(out)
	send := func(resp seedProgResponse) error {
		if err := enc.Encode(resp); err != nil {
			return err
		}
		return out.Flush()
	}
	if err := send(seedProgResponse{ID: 0, KnownCommands: []string{"get", "put", "close"}}); err != nil {
		return err
	}
	dec := json.NewDecoder(os.Stdin)
	for {
		var req seedProgRequest
		if err := dec.Decode(&req); err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
		switch req.Command {
		case "get":
			if err := send(handleSeedCacheGet(req.ID, req.ActionID, hostDir, dstDir)); err != nil {
				return err
			}
		case "put":
			resp, err := handleSeedCachePut(dec, req, dstDir)
			if err != nil {
				return err
			}
			if err := send(resp); err != nil {
				return err
			}
		case "close":
			return send(seedProgResponse{ID: req.ID})
		default:
			if err := send(seedProgResponse{ID: req.ID, Err: fmt.Sprintf("unknown command %q", req.Command)}); err != nil {
				return err
			}
		}
	}
}

func handleSeedCacheGet(id int64, actionID []byte, hostDir, dstDir string) seedProgResponse {
	if len(actionID) != sha256.Size {
		return seedProgResponse{ID: id, Miss: true}
	}
	if oid, size, diskPath, _, ok := readSeedCacheEntry(dstDir, actionID); ok {
		return seedProgResponse{ID: id, OutputID: oid[:], Size: size, DiskPath: diskPath}
	}
	oid, size, _, data, ok := readSeedCacheEntry(hostDir, actionID)
	if !ok {
		return seedProgResponse{ID: id, Miss: true}
	}
	diskPath, err := writeSeedCacheEntry(dstDir, actionID, oid[:], data, true)
	if err != nil {
		return seedProgResponse{ID: id, Miss: true}
	}
	return seedProgResponse{ID: id, OutputID: oid[:], Size: size, DiskPath: diskPath}
}

func handleSeedCachePut(dec *json.Decoder, req seedProgRequest, dstDir string) (seedProgResponse, error) {
	var body []byte
	if req.BodySize > 0 {
		if err := dec.Decode(&body); err != nil {
			return seedProgResponse{}, err
		}
	}
	if req.BodySize < 0 || int64(len(body)) != req.BodySize || len(req.ActionID) != sha256.Size || len(req.OutputID) != sha256.Size {
		return seedProgResponse{}, fmt.Errorf("invalid put request for id %d", req.ID)
	}
	diskPath, err := writeSeedCacheEntry(dstDir, req.ActionID, req.OutputID, body, !testData(body))
	if err != nil {
		return seedProgResponse{}, err
	}
	return seedProgResponse{ID: req.ID, DiskPath: diskPath}, nil
}

func readSeedCacheEntry(dir string, actionID []byte) (oid [sha256.Size]byte, size int64, diskPath string, data []byte, ok bool) {
	aidHex := hex.EncodeToString(actionID)
	indexPath := filepath.Join(dir, aidHex[:2], aidHex+"-a")
	indexFile, err := os.Open(indexPath) //nolint:gosec // G304: hex-addressed Go build cache entry under test cache directory
	if err != nil {
		return oid, 0, "", nil, false
	}
	defer indexFile.Close() //nolint:errcheck // read-only handle
	indexInfo, err := indexFile.Stat()
	if err != nil || !indexInfo.Mode().IsRegular() || indexInfo.Size() != goCacheEntrySize {
		return oid, 0, "", nil, false
	}
	raw, err := io.ReadAll(io.LimitReader(indexFile, goCacheEntrySize+1))
	if err != nil || len(raw) != goCacheEntrySize {
		return oid, 0, "", nil, false
	}
	if raw[0] != 'v' || raw[1] != '1' || raw[2] != ' ' || raw[67] != ' ' || raw[132] != ' ' || raw[153] != ' ' || raw[174] != '\n' {
		return oid, 0, "", nil, false
	}
	var gotAID [sha256.Size]byte
	if n, err := hex.Decode(gotAID[:], raw[3:67]); err != nil || n != sha256.Size || !bytes.Equal(gotAID[:], actionID) {
		return oid, 0, "", nil, false
	}
	if n, err := hex.Decode(oid[:], raw[68:132]); err != nil || n != sha256.Size {
		return oid, 0, "", nil, false
	}
	size, err = strconv.ParseInt(strings.TrimLeft(string(raw[133:153]), " "), 10, 64)
	if err != nil || size < 0 {
		return oid, 0, "", nil, false
	}
	ts, err := strconv.ParseInt(strings.TrimLeft(string(raw[154:174]), " "), 10, 64)
	if err != nil || ts < 0 {
		return oid, 0, "", nil, false
	}
	oidHex := hex.EncodeToString(oid[:])
	diskPath = filepath.Join(dir, oidHex[:2], oidHex+"-d")
	dataFile, err := os.Open(diskPath) //nolint:gosec // G304: hex-addressed Go build cache object under test cache directory
	if err != nil {
		return oid, 0, "", nil, false
	}
	defer dataFile.Close() //nolint:errcheck // read-only handle
	dataInfo, err := dataFile.Stat()
	if err != nil || !dataInfo.Mode().IsRegular() || dataInfo.Size() != size {
		return oid, 0, "", nil, false
	}
	data, err = io.ReadAll(io.LimitReader(dataFile, size+1))
	if err != nil || int64(len(data)) != size || testData(data) || sha256.Sum256(data) != oid {
		return oid, 0, "", nil, false
	}
	return oid, size, diskPath, data, true
}

func writeSeedCacheEntry(dstDir string, actionID, outputID, data []byte, writeIndex bool) (string, error) {
	oidHex := hex.EncodeToString(outputID)
	dataDir := filepath.Join(dstDir, oidHex[:2])
	dataPath := filepath.Join(dataDir, oidHex+"-d")
	if info, err := os.Stat(dataPath); err != nil || !info.Mode().IsRegular() || info.Size() != int64(len(data)) { //nolint:gosec // G703: hex-addressed test cache object
		if err := os.MkdirAll(dataDir, 0o700); err != nil { //nolint:gosec // G703: hex-addressed test cache subdirectory
			return "", err
		}
		if err := os.WriteFile(dataPath, data, 0o600); err != nil { //nolint:gosec // G703: hex-addressed test cache object
			return "", err
		}
	}
	if writeIndex {
		aidHex := hex.EncodeToString(actionID)
		indexDir := filepath.Join(dstDir, aidHex[:2])
		indexPath := filepath.Join(indexDir, aidHex+"-a")
		if err := os.MkdirAll(indexDir, 0o700); err != nil { //nolint:gosec // G703: hex-addressed test cache subdirectory
			return "", err
		}
		entry := fmt.Sprintf("v1 %s %s %20d %20d\n", aidHex, oidHex, int64(len(data)), time.Now().UnixNano())
		if err := os.WriteFile(indexPath, []byte(entry), 0o600); err != nil { //nolint:gosec // G703: hex-addressed test cache entry
			return "", err
		}
	}
	return dataPath, nil
}

func joinQuotedGoArgs(args ...string) (string, bool) {
	quoted := make([]string, len(args))
	for i, arg := range args {
		if arg == "" {
			return "", false
		}
		switch {
		case !strings.ContainsRune(arg, '\''):
			quoted[i] = "'" + arg + "'"
		case !strings.ContainsRune(arg, '"'):
			quoted[i] = `"` + arg + `"`
		default:
			return "", false
		}
	}
	return strings.Join(quoted, " "), true
}

func seedBuildCache(t *testing.T, goBin, module, goFlags, seed, scratchCache, binPath string) {
	t.Helper()
	hostCmd := exec.Command(goBin, "env", "GOCACHE")
	hostCmd.Dir = module
	hostCmd.Env = append(os.Environ(), "GOWORK=off", "GOTOOLCHAIN=local", "GO111MODULE=on")
	hostOut, hostErr := hostCmd.Output()
	hostDir := strings.TrimSpace(string(hostOut))

	cacheEnv := []string{"GOCACHE=" + seed, "GOCACHEPROG="}
	if hostErr == nil && hostDir != "" && hostDir != "off" {
		if info, err := os.Stat(hostDir); err == nil && info.IsDir() {
			if exe, err := os.Executable(); err == nil {
				if prog, ok := joinQuotedGoArgs(exe, seedCacheProgVerb, hostDir, seed); ok {
					cacheEnv = []string{"GOCACHE=" + scratchCache, "GOCACHEPROG=" + prog}
				}
			}
		}
	}

	for _, args := range [][]string{
		{"test", "-c", "-o", binPath, "."},
		{"test", "-c", "-cover", "-o", binPath, "."},
	} {
		cmd := exec.Command(goBin, args...) //nolint:gosec // G204: fixed test invocation
		cmd.Dir = module
		cmd.Env = append(os.Environ(),
			"GOENV=off", "GOFLAGS="+goFlags, "GOWORK=off", "GOPROXY=off", "GOTOOLCHAIN=local", "GO111MODULE=on")
		cmd.Env = append(cmd.Env, cacheEnv...)
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("go %s: %v\n%s", strings.Join(args, " "), err, output)
		}
	}
}

var builtAt = time.Date(2026, 11, 29, 6, 0, 0, 0, time.UTC)

func testBinding() Binding {
	return Binding{
		RepositoryID: 42, CommitSHA: strings.Repeat("a", 40),
		ImageID:         domain.Digest("sha256:" + strings.Repeat("1", 64)),
		ToolchainDigest: domain.Digest("sha256:" + strings.Repeat("2", 64)),
	}
}

func writeWork(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, GoBuildDir, "00", "entry-a"), "action\n", 0o600)
	writeFile(t, filepath.Join(dir, GoBuildDir, "Fuzz/example.test/o/r/m/internal/p/FuzzIt/input"), "found\n", 0o600)
	writeFile(t, filepath.Join(dir, GoBuildDir, "00", "tool-d", "tool"), "binary\n", 0o700)
	writeFile(t, filepath.Join(dir, GoBuildDir, "testexpire.txt"), "1\n", 0o600)
	writeFile(t, filepath.Join(dir, LintDir, "00", "entry-d"), "issues\n", 0o600)
	writeFile(t, filepath.Join(dir, "other", "file"), "not cached\n", 0o600)
	return dir
}

func writeFile(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), mode); err != nil { //nolint:gosec // G703: a path under the test's own directory
		t.Fatal(err)
	}
}

func openStore(t *testing.T, logger *slog.Logger) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "build-caches"), logger)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func put(t *testing.T, s *Store, binding Binding, at time.Time) Record {
	t.Helper()
	record, err := s.Put(context.Background(), writeWork(t), binding, at)
	if err != nil {
		t.Fatal(err)
	}
	return record
}

func cachePath(s *Store, record Record) string {
	return filepath.Join(s.dir, contentaddr.Hex(string(record.Digest)))
}

func only(t *testing.T, s *Store) Record {
	t.Helper()
	records, err := s.List(42)
	if err != nil || len(records) != 1 {
		t.Fatalf("List = %v, %v, want one record", records, err)
	}
	return records[0]
}

func tree(t *testing.T, dir string) map[string]string {
	t.Helper()
	files := map[string]string{}
	if err := filepath.WalkDir(dir, func(path string, entry os.DirEntry, err error) error {
		if err != nil || !entry.Type().IsRegular() {
			return err
		}
		body, err := os.ReadFile(path) //nolint:gosec // G304: a path under the test's own directory
		rel, _ := filepath.Rel(dir, path)
		files[rel] = string(body)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return files
}

func TestStoreUnpacksWhatItSealed(t *testing.T) {
	t.Parallel()
	s := openStore(t, nil)
	record := put(t, s, testBinding(), builtAt)
	if got := only(t, s); got != record {
		t.Fatalf("List = %+v, want the stored record %+v", got, record)
	}
	if body, err := os.ReadFile(filepath.Join(cachePath(s, record), recordName)); err != nil {
		t.Fatal(err)
	} else {
		golden.Assert(t, "record", body)
	}
	before := tree(t, cachePath(s, record))

	dst := filepath.Join(t.TempDir(), "copy")
	if err := s.Unpack(context.Background(), record, dst); err != nil {
		t.Fatal(err)
	}
	got := tree(t, dst)
	want := map[string]string{
		"go-build/00/entry-a": "action\n", "go-build/00/tool-d/tool": "binary\n",
		"go-build/testexpire.txt": "9223372036854775807\n", "golangci-lint/00/entry-d": "issues\n",
	}
	for path, content := range want {
		if got[path] != content {
			t.Errorf("%s = %q, want %q", path, got[path], content)
		}
	}
	if len(got) != len(want) {
		t.Errorf("unpacked %v, want exactly %v", got, want)
	}
	for path, executable := range map[string]bool{"go-build/00/tool-d/tool": true, "go-build/00/entry-a": false} {
		info, err := os.Stat(filepath.Join(dst, path))
		if err != nil || (info.Mode()&0o100 != 0) != executable {
			t.Errorf("%s: mode %v, %v, want executable %t", path, info.Mode(), err, executable)
		}
	}

	writeFile(t, filepath.Join(dst, "go-build/00/entry-a"), "poisoned\n", 0o600)
	if err := os.RemoveAll(filepath.Join(dst, LintDir)); err != nil {
		t.Fatal(err)
	}
	after := tree(t, cachePath(s, record))
	if len(after) != len(before) || after[archiveName] != before[archiveName] || after[recordName] != before[recordName] {
		t.Error("writing the unpacked copy changed the stored cache")
	}
}

func TestSealIsDeterministic(t *testing.T) {
	t.Parallel()
	var archives [2]bytes.Buffer
	for i := range archives {
		if _, err := writeArchive(context.Background(), writeWork(t), &archives[i], defaultLimits); err != nil {
			t.Fatal(err)
		}
	}
	if !bytes.Equal(archives[0].Bytes(), archives[1].Bytes()) {
		t.Error("two directories with the same files sealed to different bytes")
	}
}

func TestPutRefusesWhatACacheNeverHolds(t *testing.T) {
	t.Parallel()
	outside := filepath.Join(t.TempDir(), "secret")
	writeFile(t, outside, "host file\n", 0o600)
	for name, tc := range map[string]struct {
		tamper func(t *testing.T, dir string)
		max    limits
		want   error
	}{
		"file symlink": {tamper: func(t *testing.T, dir string) {
			symlink(t, outside, filepath.Join(dir, GoBuildDir, "00", "linked-d"))
		}, want: ErrCacheRefused},
		"directory symlink": {tamper: func(t *testing.T, dir string) {
			symlink(t, filepath.Dir(outside), filepath.Join(dir, GoBuildDir, "01"))
		}, want: ErrCacheRefused},
		"cache directory symlink": {tamper: func(t *testing.T, dir string) {
			moved := filepath.Join(t.TempDir(), "moved")
			if err := os.Rename(filepath.Join(dir, GoBuildDir), moved); err != nil {
				t.Fatal(err)
			}
			symlink(t, moved, filepath.Join(dir, GoBuildDir))
		}, want: ErrCacheRefused},
		"fifo": {tamper: func(t *testing.T, dir string) {
			if err := syscall.Mkfifo(filepath.Join(dir, GoBuildDir, "00", "fifo-d"), 0o600); err != nil {
				t.Fatal(err)
			}
		}, want: ErrCacheRefused},
		"no go build cache": {tamper: func(t *testing.T, dir string) {
			if err := os.RemoveAll(filepath.Join(dir, GoBuildDir)); err != nil {
				t.Fatal(err)
			}
		}, want: ErrEmptyCache},
		"too deep": {tamper: func(t *testing.T, dir string) {
			writeFile(t, filepath.Join(dir, GoBuildDir, strings.Repeat("d/", maxDepth), "entry-d"), "", 0o600)
		}, want: ErrCacheRefused},
		"directories alone over the byte limit": {tamper: func(t *testing.T, dir string) {
			for i := range 20 {
				writeFile(t, filepath.Join(dir, GoBuildDir, strconv.Itoa(i), "entry-d"), "", 0o600)
			}
		}, max: limits{bytes: 8 << 10, entries: 100}, want: ErrCacheRefused},
		"a trailer over the byte limit": {max: limits{bytes: sealedBytes(t) - 1, entries: 100}, want: ErrCacheRefused},
		"too many bytes":                {max: limits{bytes: 4, entries: 100}, want: ErrCacheRefused},
		"too many entries":              {max: limits{bytes: 1 << 20, entries: 3}, want: ErrCacheRefused},
	} {
		t.Run(name, func(t *testing.T) {
			s := openStore(t, nil)
			if tc.max != (limits{}) {
				s.max = tc.max
			}
			dir := writeWork(t)
			if tc.tamper != nil {
				tc.tamper(t, dir)
			}
			if _, err := s.Put(context.Background(), dir, testBinding(), builtAt); !errors.Is(err, tc.want) {
				t.Errorf("Put = %v, want %v", err, tc.want)
			}
			if left, err := os.ReadDir(s.dir); err != nil || len(left) != 0 {
				t.Errorf("store holds %v, %v after a refusal, want nothing", left, err)
			}
		})
	}
}

func sealedBytes(t *testing.T) int64 {
	t.Helper()
	return put(t, openStore(t, nil), testBinding(), builtAt).ArchiveBytes
}

func symlink(t *testing.T, target, path string) {
	t.Helper()
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
}

func TestTamperedCacheIsRefused(t *testing.T) {
	t.Parallel()
	appendTo := func(t *testing.T, path, content string) {
		t.Helper()
		body, err := os.ReadFile(path) //nolint:gosec // G304: a path under the test's own directory
		if err != nil {
			t.Fatal(err)
		}
		writeFile(t, path, string(body)+content, 0o600)
	}
	t.Run("archive", func(t *testing.T) {
		for name, tamper := range map[string]func(t *testing.T, path string){
			"flipped content": func(t *testing.T, path string) {
				body, err := os.ReadFile(path) //nolint:gosec // G304: a path under the test's own directory
				if err != nil {
					t.Fatal(err)
				}
				writeFile(t, path, strings.Replace(string(body), "action\n", "actioN\n", 1), 0o600)
			},
			"bytes appended": func(t *testing.T, path string) { appendTo(t, path, "more") },
			"cut short": func(t *testing.T, path string) {
				if err := os.Truncate(path, 2048); err != nil {
					t.Fatal(err)
				}
			},
			"missing": func(t *testing.T, path string) {
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
			},
			"replaced by a symlink to the same bytes": func(t *testing.T, path string) {
				moved := filepath.Join(t.TempDir(), "moved")
				if err := os.Rename(path, moved); err != nil {
					t.Fatal(err)
				}
				symlink(t, moved, path)
			},
		} {
			t.Run(name, func(t *testing.T) {
				s := openStore(t, nil)
				record := put(t, s, testBinding(), builtAt)
				tamper(t, filepath.Join(cachePath(s, record), archiveName))
				dst := filepath.Join(t.TempDir(), "copy")
				if err := s.Unpack(context.Background(), record, dst); err == nil {
					t.Error("Unpack accepted the tampered archive")
				}
				if _, err := os.Lstat(dst); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("refused copy still exists (%v)", err)
				}
			})
		}
	})
	t.Run("record", func(t *testing.T) {
		for name, tamper := range map[string]func(body string) string{
			"commit edited":  func(body string) string { return strings.Replace(body, "aaaa", "bbbb", 1) },
			"bytes appended": func(body string) string { return body + "\n" },
			"emptied":        func(string) string { return "" },
			"oversized":      func(body string) string { return body + strings.Repeat(" ", maxRecordBytes) },
		} {
			t.Run(name, func(t *testing.T) {
				var log bytes.Buffer
				s := openStore(t, slog.New(slog.NewTextHandler(&log, nil)))
				record := put(t, s, testBinding(), builtAt)
				path := filepath.Join(cachePath(s, record), recordName)
				body, err := os.ReadFile(path) //nolint:gosec // G304: a path under the test's own directory
				if err != nil {
					t.Fatal(err)
				}
				writeFile(t, path, tamper(string(body)), 0o600)
				if records, err := s.List(42); err != nil || len(records) != 0 {
					t.Errorf("List = %v, %v, want the tampered cache left out", records, err)
				}
				if !strings.Contains(log.String(), "left out") {
					t.Errorf("no log names the refusal: %q", log.String())
				}
			})
		}
	})
}

func TestDecodeRecordRefusesForeignBodies(t *testing.T) {
	t.Parallel()
	valid, _, err := Record{
		Binding: testBinding(), ArchiveSHA256: "sha256:" + domain.Digest(strings.Repeat("3", 64)),
		ArchiveBytes: 1, BuiltAt: builtAt,
	}.encode()
	if err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"unknown field": strings.Replace(string(valid), "{", `{"extra": 1,`, 1),
		"not canonical": strings.ReplaceAll(string(valid), "  ", " "),
		"bad commit":    strings.Replace(string(valid), "aaaa", "AAAA", 1),
		"no repository": strings.Replace(string(valid), "42", "0", 1),
		"bad image":     strings.Replace(string(valid), "sha256:1", "sha512:1", 1),
		"bad toolchain": strings.Replace(string(valid), "sha256:2", "sha512:2", 1),
		"bad archive":   strings.Replace(string(valid), "sha256:3", "sha512:3", 1),
		"no length":     strings.Replace(string(valid), `"archive_bytes": 1`, `"archive_bytes": 0`, 1),
		"no build time": strings.Replace(string(valid), "2026-11-29T06", "0001-01-01T00", 1),
	} {
		if body == string(valid) {
			t.Fatalf("%s: the edit changed nothing", name)
		}
		if _, err := decodeRecord([]byte(body), domain.Digest(contentaddr.Sum([]byte(body)))); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestUnpackRefusesUnsafeEntries(t *testing.T) {
	t.Parallel()
	parents := []tar.Header{{Typeflag: tar.TypeDir, Name: "go-build/", Mode: 0o755}}
	for name, header := range map[string]tar.Header{
		"absolute path":      {Typeflag: tar.TypeReg, Name: "/go-build/x"},
		"parent path":        {Typeflag: tar.TypeReg, Name: "go-build/../../x"},
		"unclean path":       {Typeflag: tar.TypeReg, Name: "go-build//x"},
		"another directory":  {Typeflag: tar.TypeDir, Name: "bin/"},
		"symlink":            {Typeflag: tar.TypeSymlink, Name: "go-build/x", Linkname: "/etc/hosts"},
		"hard link":          {Typeflag: tar.TypeLink, Name: "go-build/x", Linkname: "go-build/y"},
		"device":             {Typeflag: tar.TypeChar, Name: "go-build/x"},
		"own expiry mark":    {Typeflag: tar.TypeReg, Name: "go-build/testexpire.txt"},
		"duplicate entry":    {Typeflag: tar.TypeDir, Name: "go-build/"},
		"missing directory":  {Typeflag: tar.TypeReg, Name: "golangci-lint/x"},
		"root of everything": {Typeflag: tar.TypeDir, Name: "./"},
	} {
		t.Run(name, func(t *testing.T) {
			var archive bytes.Buffer
			w := tar.NewWriter(&archive)
			for _, h := range append(parents, header) {
				if err := w.WriteHeader(&h); err != nil {
					t.Fatal(err)
				}
			}
			if err := w.Close(); err != nil {
				t.Fatal(err)
			}
			base := t.TempDir()
			dst := filepath.Join(base, "copy")
			if err := os.Mkdir(dst, 0o700); err != nil {
				t.Fatal(err)
			}
			if _, err := readArchive(context.Background(), &archive, dst, defaultLimits); err == nil {
				t.Error("unpacked")
			}
			if got := tree(t, base); len(got) != 0 {
				t.Errorf("wrote %v", got)
			}
		})
	}
}

func TestUnpackKeepsAnExistingDirectory(t *testing.T) {
	t.Parallel()
	s := openStore(t, nil)
	record := put(t, s, testBinding(), builtAt)
	dst := t.TempDir()
	writeFile(t, filepath.Join(dst, "kept"), "kept\n", 0o600)
	if err := s.Unpack(context.Background(), record, dst); err == nil {
		t.Error("Unpack wrote into a directory it did not make")
	}
	if got := tree(t, dst); len(got) != 1 {
		t.Errorf("directory holds %v, want its own file alone", got)
	}
}

func TestPruneRemovesOnlyOldCachesOfTheRepository(t *testing.T) {
	t.Parallel()
	s := openStore(t, nil)
	var records []Record
	for i := range 4 {
		records = append(records, put(t, s, testBinding(), builtAt.Add(time.Duration(i)*time.Hour)))
	}
	other := testBinding()
	other.RepositoryID = 43
	elsewhere := put(t, s, other, builtAt.Add(-time.Hour))

	outside := t.TempDir()
	writeFile(t, filepath.Join(outside, archiveName), "kept\n", 0o600)
	symlink(t, outside, filepath.Join(s.dir, strings.Repeat("a", 64)))
	writeFile(t, filepath.Join(s.dir, strings.Repeat("b", 64)), "a file\n", 0o600)
	writeFile(t, filepath.Join(s.dir, strings.Repeat("c", 64), archiveName), "no record\n", 0o600)
	writeFile(t, filepath.Join(s.dir, "notes", "mine"), "kept\n", 0o600)
	kept := tree(t, s.dir)
	writeFile(t, filepath.Join(cachePath(s, records[0]), ".DS_Store"), "", 0o600)

	if err := s.Prune(42, 2); err != nil {
		t.Fatal(err)
	}
	listed, err := s.List(42)
	if err != nil || len(listed) != 2 || listed[0] != records[3] || listed[1] != records[2] {
		t.Errorf("List = %v, %v, want the two newest", listed, err)
	}
	for _, record := range records[:2] {
		if _, err := os.Lstat(cachePath(s, record)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("pruned cache still there (%v)", err)
		}
		for _, file := range []string{archiveName, recordName} {
			delete(kept, filepath.Join(contentaddr.Hex(string(record.Digest)), file))
		}
	}
	if listed, err := s.List(43); err != nil || len(listed) != 1 || listed[0] != elsewhere {
		t.Errorf("another repository's caches = %v, %v, want them kept", listed, err)
	}
	after := tree(t, s.dir)
	if len(after) != len(kept) {
		t.Errorf("store holds %d files, want %d", len(after), len(kept))
	}
	for path, content := range kept {
		if after[path] != content {
			t.Errorf("%s was changed or removed", path)
		}
	}
	if got := tree(t, outside); got[archiveName] != "kept\n" {
		t.Error("prune followed a symlink out of the store")
	}
}

func TestPruneKeepsWhatTheStoreDidNotWrite(t *testing.T) {
	t.Parallel()
	s := openStore(t, nil)
	record := put(t, s, testBinding(), builtAt)
	writeFile(t, filepath.Join(cachePath(s, record), "mine"), "kept\n", 0o600)
	if err := s.Prune(42, 0); err == nil {
		t.Error("Prune reported success with a directory left over")
	}
	if got := only(t, s); got != record {
		t.Errorf("List = %+v, want the cache still counted", got)
	}
	found := false
	for path := range tree(t, s.dir) {
		found = found || filepath.Base(path) == "mine"
	}
	if !found {
		t.Error("Prune removed a file the store did not write")
	}
	if got := len(tree(t, s.dir)); got != 3 {
		t.Errorf("%d files left, want the cache's two and the foreign one", got)
	}
}

func TestOpenSweepsOnlyItsOwnLeftovers(t *testing.T) {
	t.Parallel()
	s := openStore(t, nil)
	record := put(t, s, testBinding(), builtAt)
	outside := t.TempDir()
	writeFile(t, filepath.Join(outside, archiveName), "kept\n", 0o600)
	writeFile(t, filepath.Join(s.dir, stagingPrefix+"1", archiveName), "half", 0o600)
	writeFile(t, filepath.Join(s.dir, removingPrefix+"2", recordName), "half", 0o600)
	writeFile(t, filepath.Join(s.dir, stagingPrefix+"file"), "kept\n", 0o600)
	writeFile(t, filepath.Join(s.dir, "other", archiveName), "kept\n", 0o600)
	symlink(t, outside, filepath.Join(s.dir, stagingPrefix+"link"))

	reopened, err := Open(s.dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := only(t, reopened); got != record {
		t.Errorf("reopened store lists %+v, want %+v", got, record)
	}
	for name, want := range map[string]bool{
		stagingPrefix + "1": false, removingPrefix + "2": false,
		stagingPrefix + "file": true, stagingPrefix + "link": true, "other": true,
	} {
		_, err := os.Lstat(filepath.Join(s.dir, name))
		if (err == nil) != want {
			t.Errorf("%s: %v, want kept %t", name, err, want)
		}
	}
	if got := tree(t, outside); got[archiveName] != "kept\n" {
		t.Error("the sweep followed a symlink out of the store")
	}

	link := filepath.Join(t.TempDir(), "link")
	symlink(t, s.dir, link)
	if _, err := Open(link, nil); err == nil {
		t.Error("Open accepted a symlink")
	}
}

func TestUnpackedCacheReusesNoTestResult(t *testing.T) {
	t.Parallel()
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Fatal(err)
	}
	base, err := os.MkdirTemp("", "build-cache-reuse-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(base) })
	newDir := func() string {
		t.Helper()
		dir, err := os.MkdirTemp(base, "")
		if err != nil {
			t.Fatal(err)
		}
		return dir
	}
	module, marker := newDir(), filepath.Join(newDir(), "marker")
	writeFile(t, filepath.Join(module, "go.mod"), "module example.test/m\n\ngo 1.24\n", 0o600)
	writeFile(t, filepath.Join(module, "m.go"), fmt.Sprintf(`package m

import "syscall"

// Marked reads past os, so Go's test cache doesn't see what it read.
func Marked() bool {
	var info syscall.Stat_t
	if syscall.Stat(%q, &info) == nil {
		return true
	}
	return false
}
`, marker), 0o600)
	writeFile(t, filepath.Join(module, "m_test.go"),
		"package m\n\nimport \"testing\"\n\nfunc TestIt(t *testing.T) { Marked() }\n", 0o600)
	goFlags := "-mod=mod"
	if slices.Contains(strings.Fields(os.Getenv("GOFLAGS")), "-trimpath") {
		goFlags = "-mod=mod -trimpath"
	}
	run := func(cache string, args ...string) string {
		t.Helper()
		cmd := exec.Command(goBin, append([]string{"test"}, args...)...) //nolint:gosec // G204: fixed test invocation
		cmd.Dir = module
		cmd.Env = append(os.Environ(),
			"GOENV=off", "GOCACHE="+cache, "GOCACHEPROG=", "GOFLAGS="+goFlags,
			"GOWORK=off", "GOPROXY=off", "GOTOOLCHAIN=local", "GO111MODULE=on")
		output, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("go test: %v\n%s", err, output)
		}
		return string(output)
	}
	profiled := func(cache string) (output, profile string) {
		t.Helper()
		path := filepath.Join(newDir(), "cover.out")
		output = run(cache, "-coverprofile="+path, ".")
		body, err := os.ReadFile(path) //nolint:gosec // G304: a path under the test's own directory
		if err != nil {
			t.Fatal(err)
		}
		return output, string(body)
	}

	seed := newDir()
	seedBuildCache(t, goBin, module, goFlags, seed, filepath.Join(newDir(), "seed-gocache"), filepath.Join(newDir(), "m.test"))

	work := newDir()
	built := filepath.Join(work, GoBuildDir)
	if err := os.CopyFS(built, os.DirFS(seed)); err != nil {
		t.Fatal(err)
	}
	writeFile(t, marker, "", 0o600)
	run(built, ".")
	if output := run(built, "."); !strings.Contains(output, "(cached)") {
		t.Fatalf("the built cache reuses no plain result, so this test proves nothing:\n%s", output)
	}
	profiled(built)
	if output, _ := profiled(built); !strings.Contains(output, "(cached)") {
		t.Fatalf("the built cache reuses no result, so this test proves nothing:\n%s", output)
	}
	s, err := Open(filepath.Join(newDir(), "store"), nil)
	if err != nil {
		t.Fatal(err)
	}
	record, err := s.Put(context.Background(), work, testBinding(), builtAt)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	coldOut, cold := profiled(seed)
	if strings.Contains(coldOut, "(cached)") {
		t.Fatalf("the seeded cache reused a test result:\n%s", coldOut)
	}
	copyOf := func() string {
		t.Helper()
		dst := filepath.Join(newDir(), "copy")
		if err := s.Unpack(context.Background(), record, dst); err != nil {
			t.Fatal(err)
		}
		return dst
	}
	check := func(what, cache string) {
		t.Helper()
		if output, profile := profiled(cache); strings.Contains(output, "(cached)") || profile != cold {
			t.Errorf("%s reused a test run: %s\nprofile:\n%s\na cold run's:\n%s", what, output, profile, cold)
		}
	}
	check("a copy", filepath.Join(copyOf(), GoBuildDir))

	unmarked := copyOf()
	if err := os.Remove(filepath.Join(unmarked, testExpiry)); err != nil {
		t.Fatal(err)
	}
	if output := run(filepath.Join(unmarked, GoBuildDir), "."); strings.Contains(output, "(cached)") {
		t.Errorf("a copy without the mark reused a plain result:\n%s", output)
	}
	check("a copy without the mark", filepath.Join(unmarked, GoBuildDir))

	relisted := filepath.Join(copyOf(), GoBuildDir)
	run(relisted, "-cover", ".")
	check("a copy with a new input list", relisted)

	if err := expireTestResults(work); err != nil {
		t.Fatal(err)
	}
	if output, profile := profiled(built); strings.Contains(output, "(cached)") || profile == cold {
		t.Errorf("the mark alone keeps the profile out, so sealing need not:\n%s\n%s", output, profile)
	}
}

func TestSealLeavesOutTestDataUnderAnyName(t *testing.T) {
	t.Parallel()
	s := openStore(t, nil)
	dir := writeWork(t)
	writeFile(t, filepath.Join(dir, GoBuildDir, "00", "inputs-d"), string(testLogMagic)+"stat /x\n", 0o600)
	writeFile(t, filepath.Join(dir, LintDir, "00", "profile-d"), string(coverMagic)+"set\n", 0o600)
	record, err := s.Put(context.Background(), dir, testBinding(), builtAt)
	if err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(t.TempDir(), "copy")
	if err := s.Unpack(context.Background(), record, dst); err != nil {
		t.Fatal(err)
	}
	got := tree(t, dst)
	for _, path := range []string{"go-build/00/inputs-d", "golangci-lint/00/profile-d"} {
		if _, ok := got[path]; ok {
			t.Errorf("the copy holds %s, a past test run's data", path)
		}
	}
	if got["go-build/00/entry-a"] != "action\n" {
		t.Errorf("the copy lost an ordinary entry: %v", got)
	}
}

func TestUnpackStopsWhenItsContextIsCanceled(t *testing.T) {
	t.Parallel()
	s := openStore(t, nil)
	record := put(t, s, testBinding(), builtAt)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	dst := filepath.Join(t.TempDir(), "copy")
	if err := s.Unpack(ctx, record, dst); !errors.Is(err, context.Canceled) {
		t.Errorf("Unpack = %v, want context.Canceled", err)
	}
	if _, err := os.Lstat(dst); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a canceled copy still exists (%v)", err)
	}
}

func TestOpenRefusesASymlinkOrAFile(t *testing.T) {
	t.Parallel()
	parent := t.TempDir()
	created := filepath.Join(parent, "created")
	if _, err := Open(created, nil); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(created); err != nil || info.Mode().Perm() != 0o700 {
		t.Errorf("created directory: %v, %v, want mode 0700", info.Mode(), err)
	}
	file := filepath.Join(parent, "file")
	writeFile(t, file, "", 0o600)
	linked := filepath.Join(parent, "linked")
	symlink(t, created, linked)
	for name, dir := range map[string]string{"file": file, "symlink": linked} {
		if _, err := Open(dir, nil); err == nil {
			t.Errorf("Open accepted a %s", name)
		}
	}
}

func TestPutOfAStoredCacheLeavesTheStoredOne(t *testing.T) {
	t.Parallel()
	s := openStore(t, nil)
	record := put(t, s, testBinding(), builtAt)
	if _, err := s.Put(context.Background(), writeWork(t), testBinding(), builtAt); err == nil {
		t.Error("a second Put of the same cache reported success")
	}
	if got := only(t, s); got != record {
		t.Errorf("List = %+v, want the stored record %+v", got, record)
	}
	if err := s.Unpack(context.Background(), record, filepath.Join(t.TempDir(), "copy")); err != nil {
		t.Errorf("the stored cache no longer unpacks: %v", err)
	}
}

func TestReadArchiveCountsBytesAfterTheTarEnds(t *testing.T) {
	t.Parallel()
	var archive bytes.Buffer
	if _, err := writeArchive(context.Background(), writeWork(t), &archive, defaultLimits); err != nil {
		t.Fatal(err)
	}
	sealedLength := int64(archive.Len())
	archive.WriteString("more")
	got, err := readArchive(context.Background(), iotest.OneByteReader(&archive), t.TempDir(), defaultLimits)
	if err != nil {
		t.Fatal(err)
	}
	if got.bytes != sealedLength+4 {
		t.Errorf("read %d bytes, want the %d sealed and the 4 appended", got.bytes, sealedLength)
	}
}
