package cordon

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/export"
)

func recordLayout(t *testing.T, runID string) layout {
	t.Helper()
	l := layoutFor(t.TempDir(), runID)
	if err := os.MkdirAll(l.ctl, 0o700); err != nil {
		t.Fatal(err)
	}
	return l
}

func recordWrite(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestReadRecordRefusesWhatItCannotUseAsMalformed(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	for name, body := range map[string]string{
		"more than the bound": `{"version":"v"}` + strings.Repeat(" ", maxRecordBytes),
		"an unknown field":    `{"version":"v","extra":1}`,
		"a duplicate name":    `{"version":"v","version":"w"}`,
		"trailing data":       `{"version":"v"} {}`,
	} {
		path := filepath.Join(dir, strings.ReplaceAll(name, " ", "-"))
		recordWrite(t, path, body)
		var rec cancelMarker
		if err := readRecord(path, &rec); !errors.Is(err, errMalformedRecord) {
			t.Errorf("%s: readRecord = %v, want errMalformedRecord", name, err)
		}
	}
	var rec cancelMarker
	if err := readRecord(filepath.Join(dir, "missing"), &rec); !errors.Is(err, os.ErrNotExist) || errors.Is(err, errMalformedRecord) {
		t.Errorf("missing: readRecord = %v, want os.ErrNotExist alone", err)
	}
}

func TestWriteRecordRefusesWhatReadRecordWouldRefuse(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "big.json")
	if err := writeRecord(path, cancelMarker{Version: strings.Repeat("v", maxRecordBytes)}); err == nil {
		t.Fatal("writeRecord wrote a record readRecord refuses")
	}
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the refused record is on disk: %v", err)
	}
}

func TestWriteRecordNeverReplacesARecord(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "cancel.json")
	if err := writeRecord(path, cancelMarker{Version: cancelVersion, RunID: "first"}); err != nil {
		t.Fatal(err)
	}
	if err := writeRecord(path, cancelMarker{Version: cancelVersion, RunID: "second"}); !errors.Is(err, fs.ErrExist) {
		t.Fatalf("second writeRecord = %v, want fs.ErrExist", err)
	}
	var rec cancelMarker
	if err := readRecord(path, &rec); err != nil || rec.RunID != "first" {
		t.Fatalf("readRecord = %+v, %v; want the first record", rec, err)
	}
}

func TestClaimRunIsWonOnce(t *testing.T) {
	t.Parallel()
	l := recordLayout(t, "run-claim")
	supervisor := &claimedProcess{PID: 4242, Start: 7}
	if won, err := claimRun(l, "run-claim", supervisor); err != nil || !won {
		t.Fatalf("first claimRun = %v, %v; want won", won, err)
	}
	if won, err := claimRun(l, "run-claim", nil); err != nil || won {
		t.Fatalf("second claimRun = %v, %v; want lost without error", won, err)
	}
	c, err := readClaim(l, "run-claim")
	if err != nil || c.Supervisor == nil || *c.Supervisor != *supervisor {
		t.Fatalf("readClaim = %+v, %v; want the supervisor's claim", c, err)
	}
}

func TestReadClaimRefusesAClaimNamingNoRealSupervisor(t *testing.T) {
	t.Parallel()
	for name, supervisor := range map[string]*claimedProcess{
		"pid 1":         {PID: 1, Start: 7},
		"no start time": {PID: 4242},
	} {
		l := recordLayout(t, "run-claim")
		if _, err := claimRun(l, "run-claim", supervisor); err != nil {
			t.Fatal(err)
		}
		if c, err := readClaim(l, "run-claim"); err == nil {
			t.Errorf("%s: readClaim = %+v, want it refused", name, c)
		}
	}
	l := recordLayout(t, "run-claim")
	if _, err := claimRun(l, "run-claim", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := readClaim(l, "another-run"); err == nil {
		t.Error("readClaim accepted another run's claim")
	}
}

func TestReadEndRecordRefusesAnotherRunsRecord(t *testing.T) {
	t.Parallel()
	for name, rec := range map[string]endRecord{
		"another run":       {RunID: "another-run", Kind: kindWriter, EndedBy: EndedByExited},
		"an invalid end":    {RunID: "run-end", Kind: kindWriter, EndedBy: "vanished"},
		"no ending at all":  {RunID: "run-end", Kind: kindWriter},
		"an invalid kind":   {RunID: "run-end", Kind: "daemon", EndedBy: EndedByExited},
		"no kind on exited": {RunID: "run-end", EndedBy: EndedByExited},
	} {
		l := recordLayout(t, "run-end")
		if err := writeEndRecord(l, rec); err != nil {
			t.Fatal(err)
		}
		if got, err := readEndRecord(l, "run-end"); err == nil || errors.Is(err, ErrNoEndRecord) {
			t.Errorf("%s: readEndRecord = %+v, %v; want it refused as not this run's", name, got, err)
		}
	}
	if _, err := readEndRecord(recordLayout(t, "run-end"), "run-end"); !errors.Is(err, ErrNoEndRecord) {
		t.Errorf("no record: readEndRecord = %v, want ErrNoEndRecord", err)
	}
}

func TestCancellationOutranksOnlyTheReadEnd(t *testing.T) {
	t.Parallel()
	l := recordLayout(t, "run-end")
	if err := writeEndRecord(l, endRecord{RunID: "run-end", Kind: kindWriter, EndedBy: EndedByExited}); err != nil {
		t.Fatal(err)
	}
	if err := writeRecord(l.cancel, cancelMarker{Version: cancelVersion, RunID: "run-end"}); err != nil {
		t.Fatal(err)
	}
	if rec, err := readEndRecord(l, "run-end"); err != nil || rec.EndedBy != EndedByCanceled {
		t.Fatalf("readEndRecord = %+v, %v; want canceled", rec, err)
	}
	if rec, err := readRecordedEnd(l, "run-end"); err != nil || rec.EndedBy != EndedByExited {
		t.Fatalf("readRecordedEnd = %+v, %v; want the supervisor's exited", rec, err)
	}
}

func recordRequest(runID string) supervisorRequest {
	return supervisorRequest{
		Version: requestVersion, RunID: runID, Kind: kindWriter,
		Canary: supervisedProcess{Argv: []string{"/canary"}}, Program: supervisedProcess{Argv: []string{"/program"}},
		StallLimit: 1, EndGrace: 1, EndProofTimeout: 1,
		Simulator: &simulatorRequest{Prefix: simulatorPrefix(runID), Env: []string{"HOME=/h"}},
	}
}

func TestSupervisorRequestCheckRefusesAnotherLaunchsRequest(t *testing.T) {
	t.Parallel()
	if err := recordRequest("run-req").check("run-req"); err != nil {
		t.Fatalf("check refused a valid request: %v", err)
	}
	session := recordRequest("run-req")
	session.Kind, session.Simulator, session.Model = kindAntigravitySession, nil, "gemini-4-neon-high"
	if err := session.check("run-req"); err != nil {
		t.Fatalf("check refused a valid session request: %v", err)
	}
	for name, change := range map[string]func(r *supervisorRequest){
		"an older version":                    func(r *supervisorRequest) { r.Version = "freeside.cordon.supervise/v4" },
		"another run":                         func(r *supervisorRequest) { r.RunID = "another-run" },
		"an invalid kind":                     func(r *supervisorRequest) { r.Kind = "daemon" },
		"no canary":                           func(r *supervisorRequest) { r.Canary.Argv = nil },
		"no program":                          func(r *supervisorRequest) { r.Program.Argv = nil },
		"no stall limit":                      func(r *supervisorRequest) { r.StallLimit = 0 },
		"no end grace":                        func(r *supervisorRequest) { r.EndGrace = 0 },
		"no end proof timeout":                func(r *supervisorRequest) { r.EndProofTimeout = -1 },
		"a probe's Simulator part":            func(r *supervisorRequest) { r.Kind = kindProbe },
		"another run's Simulator prefix":      func(r *supervisorRequest) { r.Simulator.Prefix = simulatorPrefix("another-run") },
		"a Simulator part with no simctl env": func(r *supervisorRequest) { r.Simulator.Env = nil },
		"a writer that names a model":         func(r *supervisorRequest) { r.Model = "gemini-4-neon-high" },
		"a session with no model": func(r *supervisorRequest) {
			r.Kind, r.Simulator = kindAntigravitySession, nil
		},
		"a session with another vendor's model": func(r *supervisorRequest) {
			r.Kind, r.Simulator, r.Model = kindAntigravitySession, nil, "claude-opus-5-5-high"
		},
		"a session with an option as its model": func(r *supervisorRequest) {
			r.Kind, r.Simulator, r.Model = kindAntigravitySession, nil, "--yolo"
		},
	} {
		r := recordRequest("run-req")
		change(&r)
		if err := r.check("run-req"); err == nil {
			t.Errorf("%s: check accepted it", name)
		}
	}
}

func TestReadRequestKindTellsAMissingRequestFromAMalformedOne(t *testing.T) {
	t.Parallel()
	l := recordLayout(t, "run-req")
	if _, err := readRequestKind(l, "run-req"); !errors.Is(err, os.ErrNotExist) || errors.Is(err, errMalformedRecord) {
		t.Fatalf("missing: readRequestKind = %v, want os.ErrNotExist alone", err)
	}
	if err := writeRecord(l.request, recordRequest("run-req")); err != nil {
		t.Fatal(err)
	}
	if kind, err := readRequestKind(l, "run-req"); err != nil || kind != kindWriter {
		t.Fatalf("readRequestKind = %q, %v; want writer", kind, err)
	}
	if _, err := readRequestKind(l, "another-run"); !errors.Is(err, errMalformedRecord) {
		t.Fatalf("another run: readRequestKind = %v, want errMalformedRecord", err)
	}
}

func TestExportDigestsBindEachMembersPresenceAndKind(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	recordWrite(t, filepath.Join(dir, export.ManifestFilename), "manifest")
	recordWrite(t, filepath.Join(dir, export.EvidenceFilename), "evidence")
	digests, err := DigestExportDir(dir)
	if err != nil || digests.Evidence == nil || digests.CommitPlan != nil {
		t.Fatalf("DigestExportDir = %+v, %v; want manifest and evidence alone", digests, err)
	}
	if err := VerifyExportDigests(dir, digests); err != nil {
		t.Fatalf("VerifyExportDigests refused the directory it digested: %v", err)
	}
	for name, change := range map[string]func(t *testing.T, dir string){
		"a changed member": func(t *testing.T, dir string) {
			recordWrite(t, filepath.Join(dir, export.EvidenceFilename), "other evidence")
		},
		"an added member": func(t *testing.T, dir string) {
			recordWrite(t, filepath.Join(dir, export.CommitPlanFilename), "plan")
		},
		"a removed member": func(t *testing.T, dir string) {
			if err := os.Remove(filepath.Join(dir, export.EvidenceFilename)); err != nil {
				t.Fatal(err)
			}
		},
		"a member replaced by a symlink to the same bytes": func(t *testing.T, dir string) {
			same := filepath.Join(t.TempDir(), "evidence")
			recordWrite(t, same, "evidence")
			path := filepath.Join(dir, export.EvidenceFilename)
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(same, path); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			copied := t.TempDir()
			recordWrite(t, filepath.Join(copied, export.ManifestFilename), "manifest")
			recordWrite(t, filepath.Join(copied, export.EvidenceFilename), "evidence")
			change(t, copied)
			if err := VerifyExportDigests(copied, digests); !errors.Is(err, ErrExportUnauthenticated) {
				t.Fatalf("VerifyExportDigests = %v, want ErrExportUnauthenticated", err)
			}
		})
	}
	if err := os.Remove(filepath.Join(dir, export.ManifestFilename)); err != nil {
		t.Fatal(err)
	}
	if _, err := DigestExportDir(dir); err == nil {
		t.Fatal("DigestExportDir digested an export with no manifest")
	}
}
