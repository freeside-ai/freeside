package daemonlock

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func rigLogTestName(letter string) string {
	return "freeside-handoff-c" + strings.Repeat(letter, 31) + "-agent"
}

func acquireRigWithBoundLog(t *testing.T, letters ...string) (RigAcquireConfig, *RigLease) {
	t.Helper()
	root := t.TempDir()
	cfg := rigTestConfig(t, filepath.Join(root, "state"), filepath.Join(root, "seed"))
	lease, err := AcquireRig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = lease.Close() })
	for _, letter := range letters {
		if _, err := BindRigRuntimeResources(
			cfg.StateRoot, lease.Token(), []string{rigLogTestName(letter)}, nil, nil,
		); err != nil {
			t.Fatal(err)
		}
	}
	return cfg, lease
}

func rigLogLines(t *testing.T, stateRoot string) [][]byte {
	t.Helper()
	// #nosec G304 -- the test path uses a fixed lock basename under t.TempDir.
	body, err := os.ReadFile(filepath.Join(stateRoot, rigLockName))
	if err != nil {
		t.Fatal(err)
	}
	lines := bytes.SplitAfter(body, []byte{'\n'})
	return lines[:len(lines)-1]
}

func appendRigLogBytes(t *testing.T, stateRoot string, data ...[]byte) {
	t.Helper()
	// #nosec G304 -- the test path uses a fixed lock basename under t.TempDir.
	f, err := os.OpenFile(filepath.Join(stateRoot, rigLockName), os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	for _, chunk := range data {
		if _, err := f.Write(chunk); err != nil {
			t.Fatal(err)
		}
	}
}

func assertRigLogRefused(t *testing.T, stateRoot, message string) {
	t.Helper()
	if _, err := ReadRigManifest(stateRoot); err == nil || !strings.Contains(err.Error(), message) {
		t.Fatalf("tampered authority log error = %v, want %q", err, message)
	}
}

func TestRigAuthorityLogRejectsReplayedRecord(t *testing.T) {
	t.Parallel()
	cfg, _ := acquireRigWithBoundLog(t, "a", "b", "c")
	lines := rigLogLines(t, cfg.StateRoot)
	appendRigLogBytes(t, cfg.StateRoot, lines[1])
	assertRigLogRefused(t, cfg.StateRoot, "is signed for byte")
}

func TestRigAuthorityLogRejectsReplayedRecordPair(t *testing.T) {
	t.Parallel()
	cfg, _ := acquireRigWithBoundLog(t, "a", "b", "c")
	lines := rigLogLines(t, cfg.StateRoot)
	appendRigLogBytes(t, cfg.StateRoot, lines[1], lines[2])
	assertRigLogRefused(t, cfg.StateRoot, "is signed for byte")
}

func TestRigAuthorityLogRejectsRecordSignedForAnotherOffset(t *testing.T) {
	t.Parallel()
	cfg, lease := acquireRigWithBoundLog(t, "a", "b")
	current, err := ReadRigManifest(cfg.StateRoot)
	if err != nil {
		t.Fatal(err)
	}
	lines := rigLogLines(t, cfg.StateRoot)
	last, err := decodeRigLockMetadataRecord(bytes.TrimSuffix(lines[len(lines)-1], []byte{'\n'}))
	if err != nil {
		t.Fatal(err)
	}
	end := int64(len(bytes.Join(lines, nil)))
	record, err := encodeRigLockMetadataRecord(last.Sequence+1, end+1, current, lease.Token())
	if err != nil {
		t.Fatal(err)
	}
	appendRigLogBytes(t, cfg.StateRoot, record)
	assertRigLogRefused(t, cfg.StateRoot, "is signed for byte")
}

func TestRigAuthorityLogRejectsOverlongFinalLine(t *testing.T) {
	t.Parallel()
	cfg, _ := acquireRigWithBoundLog(t, "a")
	appendRigLogBytes(t, cfg.StateRoot, []byte(strings.Repeat("x", rigLockRecordLineLimit)+"\n"))
	assertRigLogRefused(t, cfg.StateRoot, "exceeds the")
}

func TestRigAuthorityLogReadsLegacyLogWhole(t *testing.T) {
	t.Parallel()
	cfg, lease := acquireRigWithBoundLog(t, "a", "b", "c")
	lockPath := filepath.Join(cfg.StateRoot, rigLockName)
	var legacy []byte
	for _, line := range rigLogLines(t, cfg.StateRoot) {
		record, err := decodeRigLockMetadataRecord(bytes.TrimSuffix(line, []byte{'\n'}))
		if err != nil {
			t.Fatal(err)
		}
		encoded, err := encodeRigLockMetadataRecord(record.Sequence, 0, record.Manifest, lease.Token())
		if err != nil {
			t.Fatal(err)
		}
		legacy = append(legacy, encoded...)
	}
	if bytes.Contains(legacy, []byte(`"offset"`)) {
		t.Fatal("legacy log carries an offset field")
	}
	// #nosec G703 -- the test path uses a fixed lock basename under t.TempDir.
	if err := os.WriteFile(lockPath, legacy, 0o600); err != nil {
		t.Fatal(err)
	}
	assertContainers := func(want ...string) {
		t.Helper()
		got, err := ReadRigManifest(cfg.StateRoot)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(got.Resources.Containers, want) {
			t.Fatalf("containers = %v, want %v", got.Resources.Containers, want)
		}
	}
	assertContainers(rigLogTestName("a"), rigLogTestName("b"), rigLogTestName("c"))
	for _, letter := range []string{"d", "e"} {
		if _, err := BindRigRuntimeResources(
			cfg.StateRoot, lease.Token(), []string{rigLogTestName(letter)}, nil, nil,
		); err != nil {
			t.Fatalf("bind %s onto legacy log: %v", letter, err)
		}
	}
	assertContainers(
		rigLogTestName("a"), rigLogTestName("b"), rigLogTestName("c"), rigLogTestName("d"), rigLogTestName("e"),
	)
	appendRigLogBytes(t, cfg.StateRoot, rigLogLines(t, cfg.StateRoot)[1])
	assertRigLogRefused(t, cfg.StateRoot, "has sequence")
}

func BenchmarkRigAmendmentByLogLength(b *testing.B) {
	for _, priorRecords := range []uint64{100, 2100} {
		b.Run(fmt.Sprint(priorRecords), func(b *testing.B) {
			root := b.TempDir()
			cfg := RigAcquireConfig{
				Owner:     RigOwner{User: "operator", Host: "rig-host", PID: os.Getpid(), Note: "benchmark"},
				StateRoot: filepath.Join(root, "state"), DatabasePath: filepath.Join(root, "state", "freeside.db"),
				ListenAddress: "127.0.0.1:8677", SeedRoot: filepath.Join(root, "seed"),
				LeaseRoot: filepath.Join(root, "rig-locks"),
			}
			lease, err := AcquireRig(cfg)
			if err != nil {
				b.Fatal(err)
			}
			b.Cleanup(func() { _ = lease.Close() })
			names := make([]string, 20)
			for index := range names {
				names[index] = fmt.Sprintf("freeside-handoff-c%031x-agent", index)
			}
			lockPath := filepath.Join(cfg.StateRoot, rigLockName)
			// #nosec G304 -- the benchmark path uses a fixed lock basename under b.TempDir.
			log, err := os.ReadFile(lockPath)
			if err != nil {
				b.Fatal(err)
			}
			bound := lease.Manifest()
			bound.Resources.Containers = slices.Sorted(slices.Values(names))
			for sequence := uint64(1); sequence < priorRecords; sequence++ {
				manifest := lease.Manifest()
				if (priorRecords-sequence)%2 == 0 {
					manifest = bound
				}
				record, err := encodeRigLockMetadataRecord(sequence, int64(len(log)), manifest, lease.Token())
				if err != nil {
					b.Fatal(err)
				}
				log = append(log, record...)
			}
			// #nosec G703 -- the benchmark path uses a fixed lock basename under b.TempDir.
			if err := os.WriteFile(lockPath, log, 0o600); err != nil {
				b.Fatal(err)
			}
			for b.Loop() {
				if _, err := BindRigRuntimeResources(cfg.StateRoot, lease.Token(), names, nil, nil); err != nil {
					b.Fatal(err)
				}
				if _, err := UnbindRigRuntimeResources(cfg.StateRoot, lease.Token(), names, nil, nil); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
