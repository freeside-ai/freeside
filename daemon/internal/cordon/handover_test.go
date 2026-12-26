package cordon

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/export"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
)

func TestHandoverFormatsMatchWrittenRecordVersions(t *testing.T) {
	t.Parallel()
	written := map[string]string{
		superviseFormatName:         requestVersion,
		endFormatName:               endRecordVersion,
		claimFormatName:             claimVersion,
		cancelFormatName:            cancelVersion,
		exportFormatName:            exportRecordVersion,
		messageFormatName:           messageVersion,
		inputClosedFormatName:       inputClosedVersion,
		acpResultFormatName:         acpResultVersion,
		writerScopeFormatName:       writerScopeVersion,
		acpWriterFormatName:         runnerio.ACPWriterEvidenceVersion,
		simulatorBaselineFormatName: baselineVersion,
		simulatorHoldFormatName:     holdVersion,
		simulatorDeviceFormatName:   deviceRecordVersion,
		simulatorEndFormatName:      simulatorEndVersion,
	}
	formats := HandoverFormats()
	if len(formats) != len(written) {
		t.Fatalf("HandoverFormats has %d entries, want %d", len(formats), len(written))
	}
	seen := map[string]bool{}
	for _, f := range formats {
		if seen[f.Name] {
			t.Fatalf("duplicate handover format %q", f.Name)
		}
		seen[f.Name] = true
		if !f.Direction.valid() {
			t.Fatalf("format %q has invalid direction %q", f.Name, f.Direction)
		}
		if f.ReadMin < 1 || f.Write < f.ReadMin || f.Write > f.ReadMax {
			t.Fatalf("format %q has invalid range write=%d read=[%d,%d]", f.Name, f.Write, f.ReadMin, f.ReadMax)
		}
		wantVersion, ok := written[f.Name]
		if !ok {
			t.Fatalf("unexpected handover format %q", f.Name)
		}
		if got := recordVersionString(f.Name, f.Write); got != wantVersion {
			t.Fatalf("format %q writes %q, constant is %q", f.Name, got, wantVersion)
		}
		if v, ok := acceptsRecordVersion(f.Name, wantVersion); !ok || v != f.Write {
			t.Fatalf("acceptsRecordVersion(%q, %q) = %d, %v; want %d, true", f.Name, wantVersion, v, ok, f.Write)
		}
	}
	for _, bad := range []string{
		"", "freeside.cordon.end/v0", "freeside.cordon.end/v01", "freeside.cordon.end/v-1",
		"freeside.cordon.end/v1 ", "freeside.cordon.other/v1", "freeside.cordon.end/v99",
	} {
		if v, ok := acceptsRecordVersion(endFormatName, bad); ok {
			t.Errorf("acceptsRecordVersion(%q, %q) = %d, true; want false", endFormatName, bad, v)
		}
	}
}

func readHandoverFixture(t *testing.T, name string) []byte {
	t.Helper()
	body, err := os.ReadFile(filepath.Join("testdata", "handover", name)) //nolint:gosec // G304: test-owned fixture path under testdata/handover
	if err != nil {
		t.Fatal(err)
	}
	return bytes.TrimSpace(body)
}

func seedHandoverRun(t *testing.T, runsRoot, runID string, requestBody, endBody []byte) layout {
	t.Helper()
	l := layoutFor(runsRoot, runID)
	for _, dir := range []string{l.runRoot, l.worktree, l.ctl} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	writeIn(t, l.worktree, "src/change.txt", "kept work\n")
	writeIn(t, l.worktree, export.SummaryEvidencePath, "# Summary\n")
	if err := os.WriteFile(l.transcript, []byte("{\"type\":\"result\"}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(l.stderr, []byte{}, 0o600); err != nil {
		t.Fatal(err)
	}
	if requestBody != nil {
		if err := os.WriteFile(l.request, requestBody, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if endBody != nil {
		if err := os.WriteFile(l.ended, endBody, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return l
}

func TestHandoverFixturesMatchWrittenBytes(t *testing.T) {
	t.Parallel()
	const runID = "run-handover"
	req := supervisorRequest{
		Version: requestVersion, RunID: runID, Kind: kindWriter,
		Repository: "owner/repo", BaseRef: "main", BaseSHA: "0123456789abcdef0123456789abcdef01234567",
		Canary:          supervisedProcess{Argv: []string{"/canary"}, Dir: "/run", Env: []string{"HOME=/h"}},
		Program:         supervisedProcess{Argv: []string{"/program"}, Dir: "/run/worktree", Env: []string{"HOME=/h"}},
		StallLimit:      1_000_000_000,
		EndGrace:        1_000_000_000,
		EndProofTimeout: 1_000_000_000,
	}
	gotReq, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	if wantReq := readHandoverFixture(t, "request-v5.json"); !bytes.Equal(gotReq, wantReq) {
		t.Fatalf("v5 request fixture drifted:\n got: %s\nwant: %s", gotReq, wantReq)
	}
	end := endRecord{
		Version: endRecordVersion, RunID: runID, Kind: kindWriter,
		Repository: "owner/repo", BaseRef: "main", BaseSHA: "0123456789abcdef0123456789abcdef01234567",
		EndedBy: EndedByExited, ExitCode: 0,
	}
	gotEnd, err := json.Marshal(end)
	if err != nil {
		t.Fatal(err)
	}
	if wantEnd := readHandoverFixture(t, "end-v2.json"); !bytes.Equal(gotEnd, wantEnd) {
		t.Fatalf("v2 end fixture drifted:\n got: %s\nwant: %s", gotEnd, wantEnd)
	}
}

func TestHandoverRecoverAndExportAcceptV5RequestAndV1OrV2End(t *testing.T) {
	t.Parallel()
	const runID = "run-handover"
	reqV5 := readHandoverFixture(t, "request-v5.json")
	reqUnknown := readHandoverFixture(t, "request-v5-unknown.json")
	endV1 := readHandoverFixture(t, "end-v1.json")
	endV2 := readHandoverFixture(t, "end-v2.json")

	for _, tc := range []struct {
		name string
		req  []byte
		end  []byte
	}{
		{"v5 request with v1 end", reqV5, endV1},
		{"v5 request with unknown member and v1 end", reqUnknown, endV1},
		{"v2 end without reading request", []byte(`{"version":"freeside.cordon.supervise/v99","unknown":true}`), endV2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cfg := testConfig(t)
			l := seedHandoverRun(t, cfg.RunsRoot, runID, tc.req, tc.end)
			b := fakeBackend(t, cfg, &fakeLauncher{host: newFakeHost()})
			got, err := b.Recover(t.Context(), RecoverRequest{RunID: runID, Export: exportRequest(runID)})
			if err != nil {
				t.Fatalf("Recover: %v", err)
			}
			if got.Outcome != RecoveryExported || got.Export.Dir != l.export {
				t.Fatalf("Recover = %+v, want RecoveryExported", got)
			}
			if err := b.AuthenticateReleasedExport(t.Context(), runID, l.export, nil); err != nil {
				t.Fatalf("AuthenticateReleasedExport: %v", err)
			}
			if err := os.WriteFile(filepath.Join(l.export, export.ManifestFilename), []byte("tampered"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := b.AuthenticateReleasedExport(t.Context(), runID, l.export, nil); !errors.Is(err, ErrExportUnauthenticated) {
				t.Fatalf("AuthenticateReleasedExport(tampered) = %v, want ErrExportUnauthenticated", err)
			}
		})
	}
}

func TestHandoverDaemonReadsAcceptUnknownRequestFieldsAndV2EndMetadata(t *testing.T) {
	t.Parallel()
	const runID = "run-handover"
	reqUnknown := readHandoverFixture(t, "request-v5-unknown.json")
	endV1 := readHandoverFixture(t, "end-v1.json")
	endV2 := readHandoverFixture(t, "end-v2.json")

	t.Run("ReadLiveTranscript reads writer from request header with unknown field", func(t *testing.T) {
		t.Parallel()
		cfg := testConfig(t)
		seedHandoverRun(t, cfg.RunsRoot, runID, reqUnknown, nil)
		b := fakeBackend(t, cfg, &fakeLauncher{host: newFakeHost()})
		out, err := b.ReadLiveTranscript(t.Context(), runID, 0, 1024)
		if err != nil || string(out) != "{\"type\":\"result\"}\n" {
			t.Fatalf("ReadLiveTranscript = %q, %v", out, err)
		}
	})

	t.Run("RecoverCheck accepts check request with unknown member", func(t *testing.T) {
		t.Parallel()
		cfg := testConfig(t)
		checkReq := bytes.Replace(reqUnknown, []byte(`"kind":"writer"`), []byte(`"kind":"check"`), 1)
		seedHandoverRun(t, cfg.RunsRoot, runID, checkReq, endV1)
		b := fakeBackend(t, cfg, &fakeLauncher{host: newFakeHost()})
		res, err := b.RecoverCheck(t.Context(), CheckRecoverRequest{RunID: runID, MaxOutputBytes: 1024})
		if err != nil || res.EndedBy != EndedByExited || res.ExitCode != 0 {
			t.Fatalf("RecoverCheck = %+v, %v", res, err)
		}
	})

	t.Run("RecoverReview reads configuration from v2 end without decoding request", func(t *testing.T) {
		t.Parallel()
		cfg := testConfig(t)
		const wantCfg = domain.Digest("sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef")
		reviewEnd := bytes.Replace(endV2, []byte(`"kind":"writer"`), []byte(`"kind":"codex_review","configuration":"`+string(wantCfg)+`"`), 1)
		seedHandoverRun(t, cfg.RunsRoot, runID, []byte(`{"version":"freeside.cordon.supervise/v99"}`), reviewEnd)
		b := fakeBackend(t, cfg, &fakeLauncher{host: newFakeHost()})
		res, err := b.RecoverReview(t.Context(), runID)
		if err != nil || res.EndedBy != EndedByExited || res.Configuration != wantCfg {
			t.Fatalf("RecoverReview = %+v, %v; want configuration %s", res, err, wantCfg)
		}
	})

	t.Run("RecoverReview falls back to request header with unknown member on v1 end", func(t *testing.T) {
		t.Parallel()
		cfg := testConfig(t)
		const wantCfg = domain.Digest("sha256:fedcba9876543210fedcba9876543210fedcba9876543210fedcba9876543210")
		reviewReq := bytes.Replace(reqUnknown, []byte(`"kind":"writer"`), []byte(`"kind":"codex_review","configuration":"`+string(wantCfg)+`"`), 1)
		seedHandoverRun(t, cfg.RunsRoot, runID, reviewReq, endV1)
		b := fakeBackend(t, cfg, &fakeLauncher{host: newFakeHost()})
		res, err := b.RecoverReview(t.Context(), runID)
		if err != nil || res.EndedBy != EndedByExited || res.Configuration != wantCfg {
			t.Fatalf("RecoverReview = %+v, %v; want configuration %s", res, err, wantCfg)
		}
	})
}

func TestHandoverRefusesTamperedRunIDInvalidEndAndMixedV1Fields(t *testing.T) {
	t.Parallel()
	const runID = "run-handover"
	endV1 := string(readHandoverFixture(t, "end-v1.json"))
	endV2 := string(readHandoverFixture(t, "end-v2.json"))
	reqUnknown := string(readHandoverFixture(t, "request-v5-unknown.json"))

	for name, endBody := range map[string]string{
		"v1 end with other run id":    strings.Replace(endV1, runID, "other-run", 1),
		"v1 end with invalid ended":   strings.Replace(endV1, `"exited"`, `"vanished"`, 1),
		"v1 end carrying v2 kind":     strings.Replace(endV1, `"repository"`, `"kind":"writer","repository"`, 1),
		"v2 end with invalid kind":    strings.Replace(endV2, `"writer"`, `"bogus"`, 1),
		"v2 end with missing kind":    strings.Replace(endV2, `"kind":"writer",`, "", 1),
		"v2 end with unknown version": strings.Replace(endV2, "/v2", "/v3", 1),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			l := recordLayout(t, runID)
			recordWrite(t, l.ended, endBody)
			if _, err := readRecordedEnd(l, runID); err == nil {
				t.Fatalf("readRecordedEnd accepted %s", name)
			}
		})
	}
	for name, reqBody := range map[string]string{
		"other run id":    strings.Replace(reqUnknown, runID, "other-run", 1),
		"invalid kind":    strings.Replace(reqUnknown, `"writer"`, `"bogus"`, 1),
		"unknown version": strings.Replace(reqUnknown, "/v5", "/v4", 1),
	} {
		t.Run("request header "+name, func(t *testing.T) {
			t.Parallel()
			l := recordLayout(t, runID)
			recordWrite(t, l.request, reqBody)
			if _, err := readRequestHeader(l, runID); !errors.Is(err, errMalformedRecord) {
				t.Fatalf("readRequestHeader = %v, want errMalformedRecord", err)
			}
		})
	}
}

func TestDaemonToSupervisorMarkersMatchGoldenBytes(t *testing.T) {
	t.Parallel()
	const runID = "run-handover"
	wantCancel := readHandoverFixture(t, "cancel-v1.json")
	wantMessage := readHandoverFixture(t, "message-v1.json")

	supervisorFormats := map[string]bool{}
	for _, f := range HandoverFormats() {
		if f.Direction == HandoverDaemonToSupervisor {
			supervisorFormats[f.Name] = true
		}
	}
	if len(supervisorFormats) != 2 || !supervisorFormats[cancelFormatName] || !supervisorFormats[messageFormatName] {
		t.Fatalf("daemon-to-supervisor formats = %v, want cancel and message", supervisorFormats)
	}

	synctest.Test(t, func(t *testing.T) {
		cfg := testConfig(t)
		l := seedHandoverRun(t, cfg.RunsRoot, runID, readHandoverFixture(t, "request-v5.json"), nil)
		if err := os.MkdirAll(l.messages, 0o700); err != nil {
			t.Fatal(err)
		}
		b := fakeBackend(t, cfg, &fakeLauncher{host: newFakeHost()})
		sent := make(chan error, 1)
		go func() {
			sent <- b.SendMessage(t.Context(), runID, 1, "cmd-1", "steer the writer")
		}()
		synctest.Wait()
		f := filesFor(l, 1)
		gotMessage, err := os.ReadFile(f.waiting)
		if err != nil {
			t.Fatalf("read waiting message: %v", err)
		}
		if !bytes.Equal(gotMessage, wantMessage) {
			t.Fatalf("SendMessage wrote %s, want golden %s", gotMessage, wantMessage)
		}
		texts, err := takeWaiting(l, runID)
		if err != nil || len(texts) != 1 || texts[0] != "steer the writer" {
			t.Fatalf("takeWaiting = %q, %v; want golden message accepted", texts, err)
		}
		if err := <-sent; err != nil {
			t.Fatalf("SendMessage: %v", err)
		}
		if err := b.RequestCancellation(t.Context(), runID); err != nil {
			t.Fatalf("RequestCancellation: %v", err)
		}
		gotCancel, err := os.ReadFile(l.cancel)
		if err != nil {
			t.Fatalf("read cancel marker: %v", err)
		}
		if !bytes.Equal(gotCancel, wantCancel) {
			t.Fatalf("RequestCancellation wrote %s, want golden %s", gotCancel, wantCancel)
		}
		canceled, err := cancellationRequested(l, runID)
		if err != nil || !canceled {
			t.Fatalf("cancellationRequested = %v, %v; want true", canceled, err)
		}
	})
}

func TestEndLostPreservesRequestKindWhenPromotingV1HeldEndRecord(t *testing.T) {
	t.Parallel()
	const runID = "run-handover"
	synctest.Test(t, func(t *testing.T) {
		cfg := testConfig(t)
		l := seedHandoverRun(t, cfg.RunsRoot, runID, readHandoverFixture(t, "request-v5.json"), nil)
		if err := os.MkdirAll(l.simulator, 0o700); err != nil {
			t.Fatal(err)
		}
		for _, p := range []string{l.tag, l.control} {
			if err := os.WriteFile(p, nil, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if err := writeRecord(l.claim, supervisorClaim{
			Version: claimVersion, RunID: runID, Supervisor: &claimedProcess{PID: 9999, Start: 7},
		}); err != nil {
			t.Fatal(err)
		}
		if err := writeRecordUpTo(l.baseline, simBaseline{
			Version: baselineVersion, RunID: runID,
			Devices: []baselineDevice{}, Simulators: []baselineSimulator{}, Helpers: []claimedProcess{},
		}, maxSimulatorRecordBytes); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(l.held, readHandoverFixture(t, "end-v1.json"), 0o600); err != nil {
			t.Fatal(err)
		}
		b := fakeBackend(t, cfg, &fakeLauncher{host: newFakeHost()})
		b.newSimulator = func([]string) simulatorHost { return &fakeSimulator{} }
		got, err := b.Recover(t.Context(), RecoverRequest{RunID: runID, Export: exportRequest(runID)})
		if err != nil {
			t.Fatalf("Recover(v1 held.json): %v", err)
		}
		if got.Outcome != RecoveryExported || got.EndedBy != EndedByExited || got.ExitCode != 0 {
			t.Fatalf("Recover = %+v, want RecoveryExported", got)
		}
		end, err := readRecordedEnd(l, runID)
		if err != nil || end.Version != endRecordVersion || end.Kind != kindWriter {
			t.Fatalf("promoted end = %+v, %v; want v2 writer end", end, err)
		}
	})
}
