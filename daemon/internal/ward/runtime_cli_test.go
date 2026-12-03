package ward

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	osexec "os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/execfixture"
	"github.com/freeside-ai/freeside/daemon/internal/wardname"
)

func readFixture(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name)) //nolint:gosec // fixed test fixture name
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// pinnedImageReference is the fixture's image reference: the full pinned
// reference Apple container 1.1.0 reports (the tag dropped, the pinned digest
// kept). The sibling descriptor.digest in the fixture is a different, resolved
// digest that must never reach the report or the allowlist comparison.
const pinnedImageReference = "docker.io/library/alpine@sha256:2c9d26f410d032d5b1525aa8a873e238b05b90c4ae8618743d4311f0cc827e37"

// TestDecodeInspectVolume pins the 1.1.0 inspect shape for the conforming
// exporter: the full pinned image reference (not the resolved descriptor
// digest), one named-volume mount decoded with its volume name (not the
// host block-image path), options ["ro"] mapped to ReadOnly, image PATH
// environment, no SSH, no publications.
func TestDecodeInspectVolume(t *testing.T) {
	t.Parallel()
	rep, err := decodeInspect(readFixture(t, "cli-inspect-volume.json"), "freeside-handoff-run-1-exporter")
	if err != nil {
		t.Fatal(err)
	}
	want := InspectReport{
		ID:                      "freeside-handoff-run-1-exporter",
		ImageReference:          pinnedImageReference,
		Command:                 []string{"sh", "-c", "echo hi"},
		WorkingDirectory:        "/",
		State:                   StateStopped,
		CreationDate:            "2026-07-16T21:08:15Z",
		AllowlistFieldsObserved: true,
		NetworkAttachmentCount:  0,
		NetworksObserved:        true,
		Mounts: []Mount{{
			Type:     MountVolume,
			Source:   "freeside-handoff-run-1-ws",
			Target:   "/workspace",
			ReadOnly: true,
		}},
		Env:            []string{"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"},
		Labels:         []Label{{Key: "freeside.handoff", Value: "run-1"}},
		LabelsObserved: true,
		// The fixture was created unsized, so it reports the runtime's
		// default of 4 CPUs and 1 GiB.
		CPUs:              4,
		MemoryBytes:       1 << 30,
		ResourcesObserved: true,
		// The fixture's init process reports "terminal": false.
		TerminalObserved: true,
	}
	if !reflect.DeepEqual(rep, want) {
		t.Errorf("decoded report = %+v, want %+v", rep, want)
	}
	// This exact report passes check 4 against its allowlist: the decode and
	// the verifier agree on the conforming shape, and the verifier binds to the
	// reference's pinned digest, ignoring the fixture's different descriptor
	// digest entirely.
	cfg := testConfig()
	cfg.ExporterImage = want.ImageReference
	cfg.ExporterCommand = want.Command
	if err := verifyExporterAllowlist(cfg, rep, want.ID, "freeside-handoff-run-1-ws"); err != nil {
		t.Errorf("conforming fixture fails allowlist: %v", err)
	}
}

func TestDecodeInspectRetainsExactNetworkAttachment(t *testing.T) {
	t.Parallel()
	raw := readFixture(t, "cli-inspect-volume.json")
	raw = bytes.Replace(raw, []byte(`"networks": []`), []byte(`"networks": [{"network":"freeside-handoff-run-1-egress","options":{"hostname":"fixture","mtu":1280}}]`), 1)
	rep, err := decodeInspect(raw, "freeside-handoff-run-1-exporter")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(rep.Networks, []string{"freeside-handoff-run-1-egress"}) || rep.NetworkAttachmentCount != 1 {
		t.Fatalf("networks = %q count=%d", rep.Networks, rep.NetworkAttachmentCount)
	}
}

func TestDecodeNetworkInspect(t *testing.T) {
	t.Parallel()
	raw := []byte(`[{"configuration":{"creationDate":"2026-07-27T19:00:39Z","labels":{"freeside.handoff":"run-1"},"mode":"hostOnly","name":"freeside-handoff-run-1-egress","options":{},"plugin":"container-network-vmnet"},"id":"freeside-handoff-run-1-egress","status":{"ipv4Gateway":"192.168.128.1","ipv4Subnet":"192.168.128.0/24"}}]`)
	report, err := decodeNetworkInspect(raw, "freeside-handoff-run-1-egress")
	if err != nil {
		t.Fatal(err)
	}
	if report.Name != "freeside-handoff-run-1-egress" || report.Mode != NetworkHostOnly ||
		report.IPv4Gateway != "192.168.128.1" || report.IPv4Subnet != "192.168.128.0/24" ||
		!report.LabelsObserved ||
		!reflect.DeepEqual(report.Labels, []Label{{Key: "freeside.handoff", Value: "run-1"}}) {
		t.Fatalf("report = %+v", report)
	}
}

func TestDecodeNetworkRejectsInconsistentIdentity(t *testing.T) {
	t.Parallel()
	raw := []byte(`[{"configuration":{"creationDate":"2026-07-27T19:00:39Z","labels":{},"mode":"hostOnly","name":"replacement","options":{},"plugin":"container-network-vmnet"},"id":"requested","status":{"ipv4Gateway":"192.168.128.1"}}]`)
	if _, err := decodeNetworkInspect(raw, "requested"); err == nil {
		t.Fatal("inconsistent inspect identity accepted")
	}
	if _, err := decodeNetworkList(raw); err == nil {
		t.Fatal("inconsistent list identity accepted")
	}
}

// TestDecodeRuntimeListsRejectNull pins that a null list never reads as an
// empty one: teardown's absence proof and the rig name release both treat a
// name missing from a list as proof its object is gone.
func TestDecodeRuntimeListsRejectNull(t *testing.T) {
	t.Parallel()
	if _, err := decodeContainerList([]byte("null")); err == nil {
		t.Error("null container list accepted")
	}
	if _, err := decodeVolumeList([]byte("null")); err == nil {
		t.Error("null volume list accepted")
	}
	if _, err := decodeNetworkList([]byte("null")); err == nil {
		t.Error("null network list accepted")
	}
	if got, err := decodeNetworkList([]byte("[]")); err != nil || len(got) != 0 {
		t.Errorf("empty network list = %v, %v; want an empty list", got, err)
	}
}

// TestDecodeInspectHostile pins the mappings verification depends on to
// reject a hostile configuration: virtiofs decodes to the bind type, an
// unknown mount kind and an unnamed volume decode to invalid types (never
// silently dropped), and ssh/publications/extra env survive decoding.
func TestDecodeInspectHostile(t *testing.T) {
	t.Parallel()
	rep, err := decodeInspect(readFixture(t, "cli-inspect-bind.json"), "hostile-fixture")
	if err != nil {
		t.Fatal(err)
	}
	if rep.State != StateRunning {
		t.Errorf("State = %q, want running", rep.State)
	}
	if len(rep.Mounts) != 3 {
		t.Fatalf("Mounts = %d, want 3 (nothing dropped)", len(rep.Mounts))
	}
	bind := rep.Mounts[0]
	if bind.Type != MountBind || bind.Source != "/Users/owner/project" || bind.Target != "/hostbind" {
		t.Errorf("bind mount decoded as %+v", bind)
	}
	if rep.Mounts[1].Type.valid() {
		t.Errorf("unknown mount kind decoded to valid type %q", rep.Mounts[1].Type)
	}
	if rep.Mounts[2].Type.valid() {
		t.Errorf("unnamed volume decoded to valid type %q", rep.Mounts[2].Type)
	}
	if !rep.SSH {
		t.Error("ssh flag lost in decoding")
	}
	if len(rep.PublishedSockets) != 1 || len(rep.PublishedPorts) != 1 {
		t.Errorf("publications lost: sockets %d, ports %d", len(rep.PublishedSockets), len(rep.PublishedPorts))
	}
	if len(rep.Env) != 2 {
		t.Errorf("environment lost: %v", rep.Env)
	}
	// And the allowlist rejects it.
	cfg := testConfig()
	if err := verifyExporterAllowlist(cfg, rep, "hostile-fixture", "any"); err == nil {
		t.Error("hostile fixture passed the allowlist")
	}
}

// TestToMountAccessOptions pins the access mapping the allowlist depends on:
// ro alone is read-only, rw alone (or neither) is not, and a mount claiming
// both is contradictory and flagged so verification fails closed rather than
// trusting ro's mere presence.
func TestToMountAccessOptions(t *testing.T) {
	t.Parallel()
	vol := map[string]json.RawMessage{"volume": json.RawMessage(`{"name":"ws"}`)}
	cases := []struct {
		name         string
		options      []string
		wantReadOnly bool
		wantConflict bool
	}{
		{"ro only", []string{"ro"}, true, false},
		{"rw only", []string{"rw"}, false, false},
		{"neither", nil, false, false},
		{"both ro and rw", []string{"ro", "rw"}, false, true},
		{"both, rw first", []string{"rw", "ro"}, false, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := cliMount{Destination: "/workspace", Options: tc.options, Type: vol}.toMount()
			if m.ReadOnly != tc.wantReadOnly || m.AccessConflict != tc.wantConflict {
				t.Errorf("toMount(%v) = {ReadOnly:%t, AccessConflict:%t}, want {%t, %t}",
					tc.options, m.ReadOnly, m.AccessConflict, tc.wantReadOnly, tc.wantConflict)
			}
		})
	}
}

func TestDecodeInspectCardinality(t *testing.T) {
	t.Parallel()
	if _, err := decodeInspect([]byte("[]"), "x"); err == nil {
		t.Error("empty inspect array decoded without error")
	}
	if _, err := decodeInspect([]byte("not json"), "x"); err == nil {
		t.Error("malformed inspect output decoded without error")
	}
}

// TestRuntimeDecodersRejectDuplicateKeys proves contradictory JSON object
// members never collapse through encoding/json's last-value-wins behavior
// before inspect/list evidence reaches a gate check or teardown decision.
func TestRuntimeDecodersRejectDuplicateKeys(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		call func([]byte) error
		data string
	}{
		{
			name: "inspect nested configuration",
			call: func(data []byte) error {
				_, err := decodeInspect(data, "c")
				return err
			},
			data: `[{"id":"c","configuration":{"id":"c","Mounts":[{"destination":"/dirty"}],"mounts":[]}}]`,
		},
		{
			name: "container list identity",
			call: func(data []byte) error {
				_, err := decodeContainerList(data)
				return err
			},
			data: `[{"id":"c","id":"c","configuration":{"id":"c"}}]`,
		},
		{
			name: "volume list labels",
			call: func(data []byte) error {
				_, err := decodeVolumeList(data)
				return err
			},
			data: `[{"id":"v","configuration":{"name":"v","labels":{},"labels":{}}}]`,
		},
		{
			name: "volume inspect creation date",
			call: func(data []byte) error {
				_, err := decodeVolumeInspect(data, "v")
				return err
			},
			data: `[{"id":"v","configuration":{"name":"v","creationDate":"a","creationDate":"b"}}]`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.call([]byte(tc.data)); err == nil {
				t.Fatal("decoder accepted duplicate JSON object keys")
			} else if strings.Contains(err.Error(), "mounts") || strings.Contains(err.Error(), "labels") {
				t.Errorf("decoder error echoed an untrusted duplicate key: %v", err)
			}
		})
	}
}

// TestDecodeInspectIdentity: the report must be for the requested container.
// A missing or mismatched id fails closed, so checks 3/4 never act on the
// wrong (or unidentified) object's state and mounts.
func TestDecodeInspectIdentity(t *testing.T) {
	t.Parallel()
	// The captured fixture is for the exporter; requesting a different name
	// must fail rather than trust the report.
	if _, err := decodeInspect(readFixture(t, "cli-inspect-volume.json"), "some-other-container"); err == nil {
		t.Error("inspect report for a different container was trusted")
	}
	// An object with no id fails closed.
	if _, err := decodeInspect([]byte(`[{"status":{"state":"stopped"}}]`), "wanted"); err == nil {
		t.Error("inspect report with no id was trusted")
	}
	// A matching top-level id but a different configuration id fails closed:
	// mounts/env/ssh all come from configuration.
	mismatch := `[{"id":"c","configuration":{"id":"other","initProcess":{"environment":[]},"ssh":false,"publishedPorts":[],"publishedSockets":[]},"status":{"state":"stopped"}}]`
	if _, err := decodeInspect([]byte(mismatch), "c"); err == nil {
		t.Error("inspect with a mismatched configuration id was trusted")
	}
	// The matching identity still decodes.
	if _, err := decodeInspect(readFixture(t, "cli-inspect-volume.json"), "freeside-handoff-run-1-exporter"); err != nil {
		t.Errorf("matching-identity inspect failed: %v", err)
	}
}

// TestDecodeInspectAllowlistFieldPresence: a report that omits any of check
// 4's allowlist inputs (image reference, command, environment, ssh, and
// publications) is marked incomplete and rejected by check 4 rather than
// reading as clean. The fixtures keep the runtime's descriptor object, which
// the decoder ignores; only the reference is a required presence field.
func TestDecodeInspectAllowlistFieldPresence(t *testing.T) {
	t.Parallel()
	// A report with the correct id and state but each allowlist field omitted
	// in turn must preserve identity while remaining unapprovable.
	fields := map[string]string{
		"image":             `"initProcess":{"executable":"sh","arguments":[],"environment":[],"workingDirectory":"/"},"ssh":false,"publishedPorts":[],"publishedSockets":[]`,
		"image reference":   `"image":{"descriptor":{"digest":"sha256:abc"}},"initProcess":{"executable":"sh","arguments":[],"environment":[],"workingDirectory":"/"},"ssh":false,"publishedPorts":[],"publishedSockets":[]`,
		"executable":        `"image":{"reference":"example.test/exporter","descriptor":{"digest":"sha256:abc"}},"initProcess":{"arguments":[],"environment":[],"workingDirectory":"/"},"ssh":false,"publishedPorts":[],"publishedSockets":[]`,
		"arguments":         `"image":{"reference":"example.test/exporter","descriptor":{"digest":"sha256:abc"}},"initProcess":{"executable":"sh","environment":[],"workingDirectory":"/"},"ssh":false,"publishedPorts":[],"publishedSockets":[]`,
		"environment":       `"image":{"reference":"example.test/exporter","descriptor":{"digest":"sha256:abc"}},"initProcess":{"executable":"sh","arguments":[],"workingDirectory":"/"},"ssh":false,"publishedPorts":[],"publishedSockets":[]`,
		"working directory": `"image":{"reference":"example.test/exporter","descriptor":{"digest":"sha256:abc"}},"initProcess":{"executable":"sh","arguments":[],"environment":[]},"ssh":false,"publishedPorts":[],"publishedSockets":[]`,
		"ssh":               `"image":{"reference":"example.test/exporter","descriptor":{"digest":"sha256:abc"}},"initProcess":{"executable":"sh","arguments":[],"environment":[],"workingDirectory":"/"},"publishedPorts":[],"publishedSockets":[]`,
		"publishedPorts":    `"image":{"reference":"example.test/exporter","descriptor":{"digest":"sha256:abc"}},"initProcess":{"executable":"sh","arguments":[],"environment":[],"workingDirectory":"/"},"ssh":false,"publishedSockets":[]`,
		"publishedSockets":  `"image":{"reference":"example.test/exporter","descriptor":{"digest":"sha256:abc"}},"initProcess":{"executable":"sh","arguments":[],"environment":[],"workingDirectory":"/"},"ssh":false,"publishedPorts":[]`,
		"networks":          `"image":{"reference":"example.test/exporter","descriptor":{"digest":"sha256:abc"}},"initProcess":{"executable":"sh","arguments":[],"environment":[],"workingDirectory":"/"},"ssh":false,"publishedPorts":[],"publishedSockets":[]`,
	}
	for missing, cfg := range fields {
		t.Run("missing "+missing, func(t *testing.T) {
			if missing != "networks" {
				cfg += `,"networks":[]`
			}
			out := []byte(`[{"id":"c","configuration":{"id":"c",` + cfg + `},"status":{"state":"stopped"}}]`)
			rep, err := decodeInspect(out, "c")
			if err != nil {
				t.Fatalf("inspect missing %q could not decode identity/labels: %v", missing, err)
			}
			if rep.AllowlistFieldsObserved {
				t.Errorf("inspect missing %q marked the exporter allowlist complete", missing)
			}
			if err := verifyExporterAllowlist(testConfig(), rep, "c", "workspace"); err == nil {
				t.Errorf("inspect missing %q passed the exporter allowlist", missing)
			}
		})
	}
	// Every required field present decodes cleanly.
	out := []byte(`[{"id":"c","configuration":{"id":"c","image":{"reference":"example.test/exporter","descriptor":{"digest":"sha256:abc"}},"initProcess":{"executable":"sh","arguments":[],"environment":[],"workingDirectory":"/"},"ssh":false,"publishedPorts":[],"publishedSockets":[],"networks":[]},"status":{"state":"stopped"}}]`)
	rep, err := decodeInspect(out, "c")
	if err != nil {
		t.Errorf("complete report failed: %v", err)
	} else if !rep.AllowlistFieldsObserved {
		t.Error("complete report marked the exporter allowlist incomplete")
	}
}

func TestDecodeContainerList(t *testing.T) {
	t.Parallel()
	got, err := decodeContainerList(readFixture(t, "cli-list-all.json"))
	if err != nil {
		t.Fatal(err)
	}
	want := []ContainerSummary{
		{ID: "freeside-handoff-run-1-agent", State: StateStopped, CreationDate: "2026-07-16T21:08:15Z"},
		// The second fixture entry omits creationDate, pinning that an
		// unreported fingerprint decodes as unobserved, never invented.
		{ID: "unrelated-container", State: StateRunning},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("decoded list = %+v, want %+v", got, want)
	}
	withLabels, err := decodeContainerList([]byte(`[{"id":"c","configuration":{"id":"c","labels":{"z":"2","a":"1"}},"status":{"state":"stopped"}}]`))
	if err != nil {
		t.Fatal(err)
	}
	wantLabels := []Label{{Key: "a", Value: "1"}, {Key: "z", Value: "2"}}
	if !withLabels[0].LabelsObserved || !reflect.DeepEqual(withLabels[0].Labels, wantLabels) {
		t.Errorf("decoded labels = %+v, want %+v", withLabels[0].Labels, wantLabels)
	}
}

// TestDecodeListFailsClosedOnMissingIdentity: a list entry without an id
// (containers) or name (volumes) is a decode error, never a silently
// unidentified entry the absence proofs would treat as absent.
func TestDecodeListFailsClosedOnMissingIdentity(t *testing.T) {
	t.Parallel()
	if _, err := decodeContainerList([]byte(`null`)); err == nil {
		t.Error("null container list decoded as an empty absence proof")
	}
	if _, err := decodeVolumeList([]byte(`null`)); err == nil {
		t.Error("null volume list decoded as an empty absence proof")
	}
	if _, err := decodeContainerList([]byte(`[{"status":{"state":"running"}}]`)); err == nil {
		t.Error("container list entry with no id decoded without error")
	}
	// A well-formed entry alongside a broken one still fails closed.
	if _, err := decodeContainerList([]byte(`[{"id":"ok","status":{"state":"stopped"}},{"status":{"state":"running"}}]`)); err == nil {
		t.Error("container list with one unidentified entry decoded without error")
	}
	if _, err := decodeVolumeList([]byte(`[{"id":"v","configuration":{"labels":{}}}]`)); err == nil {
		t.Error("volume list entry with no name decoded without error")
	}
	// A volume whose top-level id disagrees with its configuration name fails
	// closed: teardown matches on the name, so a drifted pair is ambiguous.
	if _, err := decodeContainerList([]byte(`[{"id":"c","configuration":{"id":"other"},"status":{"state":"stopped"}}]`)); err == nil {
		t.Error("container list entry with a mismatched configuration id was trusted")
	}
	if _, err := decodeVolumeList([]byte(`[{"id":"a","configuration":{"name":"b","labels":{}}}]`)); err == nil {
		t.Error("volume list entry with id != name was trusted")
	}
}

func TestRuntimeResourceNameLimitRejectsOversizedObserver(t *testing.T) {
	t.Parallel()
	maximumID := strings.Repeat("a", 32)
	oversized := wardname.Name(wardname.ReviewPrefix, maximumID, "workspace-observer")
	if len(oversized) <= appleContainerIDLimit {
		t.Fatalf("oversized observer is %d bytes, want a regression fixture over %d",
			len(oversized), appleContainerIDLimit)
	}
	if err := validateRuntimeResourceName(oversized); err == nil {
		t.Fatal("runtime boundary accepted an oversized observer name")
	}
	if err := validateRuntimeResourceName(strings.Repeat("a", appleContainerIDLimit)); err != nil {
		t.Fatalf("runtime boundary rejected an ID at the limit: %v", err)
	}
}

// TestIdentityMismatchErrorsRedactObservedIDs proves the identity-disagreement
// failures across all three decoders never echo the untrusted CLI-observed
// identity: a foreign row's id or name can carry a copied credential, and these
// errors are wrapped into ConformanceFailure.Reason, which must hold no
// credential material. The trusted requested id and entry index stay.
func TestIdentityMismatchErrorsRedactObservedIDs(t *testing.T) {
	t.Parallel()
	const token = "copied-secret-TOKEN"
	cases := []struct {
		name string
		err  error
	}{
		{
			name: "inspect top-level id",
			err:  mustDecodeInspectErr(`[{"id":"`+token+`","configuration":{"id":"`+token+`","initProcess":{"environment":[]},"ssh":false,"publishedPorts":[],"publishedSockets":[]},"status":{"state":"stopped"}}]`, "wanted"),
		},
		{
			name: "inspect configuration id",
			err:  mustDecodeInspectErr(`[{"id":"wanted","configuration":{"id":"`+token+`","initProcess":{"environment":[]},"ssh":false,"publishedPorts":[],"publishedSockets":[]},"status":{"state":"stopped"}}]`, "wanted"),
		},
		{
			name: "container list id disagreement",
			err: func() error {
				_, err := decodeContainerList([]byte(`[{"id":"wanted","configuration":{"id":"` + token + `"},"status":{"state":"stopped"}}]`))
				return err
			}(),
		},
		{
			name: "volume list id disagreement",
			err: func() error {
				_, err := decodeVolumeList([]byte(`[{"id":"` + token + `","configuration":{"name":"wanted","labels":{}}}]`))
				return err
			}(),
		},
		{
			name: "volume inspect top-level id",
			err: func() error {
				_, err := decodeVolumeInspect([]byte(`[{"id":"`+token+`","configuration":{"name":"`+token+`"}}]`), "wanted")
				return err
			}(),
		},
		{
			name: "volume inspect configuration name",
			err: func() error {
				_, err := decodeVolumeInspect([]byte(`[{"id":"wanted","configuration":{"name":"`+token+`"}}]`), "wanted")
				return err
			}(),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.err == nil {
				t.Fatal("mismatched identity decoded without error")
			}
			if strings.Contains(tc.err.Error(), token) {
				t.Errorf("error echoes the untrusted observed identity: %v", tc.err)
			}
		})
	}
}

func mustDecodeInspectErr(out, id string) error {
	_, err := decodeInspect([]byte(out), id)
	return err
}

func TestDecodeVolumeList(t *testing.T) {
	t.Parallel()
	got, err := decodeVolumeList(readFixture(t, "cli-volume-list.json"))
	if err != nil {
		t.Fatal(err)
	}
	want := []VolumeSummary{
		{Name: "freeside-handoff-run-1-ws", Labels: []Label{{Key: "freeside.handoff", Value: "run-1"}}, LabelsObserved: true, CreationDate: "2026-07-16T21:08:15Z"},
		// The second fixture entry omits creationDate, pinning that an
		// unreported fingerprint decodes as unobserved, never invented.
		{Name: "unlabeled-volume", Labels: []Label{}, LabelsObserved: true},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("decoded volumes = %+v, want %+v", got, want)
	}
	missingLabels, err := decodeVolumeList([]byte(`[{"id":"v","configuration":{"name":"v"}}]`))
	if err != nil {
		t.Fatal(err)
	}
	if missingLabels[0].LabelsObserved {
		t.Error("omitted volume labels decoded as observed")
	}
}

// TestDecodeVolumeInspect pins the 1.1.0 volume inspect shape (captured from
// `container volume inspect`) and its identity rules: the single report is
// evidence only for the requested name, so ownership recovery can never act
// on another volume's labels or fingerprint.
func TestDecodeVolumeInspect(t *testing.T) {
	t.Parallel()
	got, err := decodeVolumeInspect(readFixture(t, "cli-volume-inspect.json"), "freeside-handoff-run-1-ws")
	if err != nil {
		t.Fatal(err)
	}
	want := VolumeSummary{
		Name: "freeside-handoff-run-1-ws",
		Labels: []Label{
			{Key: "freeside.handoff", Value: "run-1"},
			{Key: "freeside.handoff-owner", Value: "deadbeefdeadbeefdeadbeefdeadbeef"},
		},
		LabelsObserved: true,
		CreationDate:   "2026-07-16T21:08:15Z",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("decoded volume = %+v, want %+v", got, want)
	}

	// Requesting a different name must fail rather than trust the report.
	if _, err := decodeVolumeInspect(readFixture(t, "cli-volume-inspect.json"), "some-other-volume"); err == nil {
		t.Error("volume inspect report for a different volume was trusted")
	}
	// A top-level id that matches but a configuration name that drifts fails
	// closed: labels and the fingerprint come from configuration.
	if _, err := decodeVolumeInspect([]byte(`[{"id":"v","configuration":{"name":"other"}}]`), "v"); err == nil {
		t.Error("volume inspect with a mismatched configuration name was trusted")
	}
	// Exactly one report: zero or several is ambiguous evidence.
	if _, err := decodeVolumeInspect([]byte(`[]`), "v"); err == nil {
		t.Error("empty volume inspect output was trusted")
	}
	two := `[{"id":"v","configuration":{"name":"v"}},{"id":"v","configuration":{"name":"v"}}]`
	if _, err := decodeVolumeInspect([]byte(two), "v"); err == nil {
		t.Error("volume inspect with two reports was trusted")
	}
	// Omitted labels decode as unobserved, never as an empty label set.
	missing, err := decodeVolumeInspect([]byte(`[{"id":"v","configuration":{"name":"v"}}]`), "v")
	if err != nil {
		t.Fatal(err)
	}
	if missing.LabelsObserved {
		t.Error("omitted volume labels decoded as observed")
	}
	if missing.CreationDate != "" {
		t.Error("omitted creationDate decoded as observed")
	}
}

// TestCreateContainerArgs pins the CLI phrasing of the generated exporter
// spec, readonly flag included, and the narrow read-only bind phrasing used
// by the Codex review topology.
func TestCreateContainerArgs(t *testing.T) {
	t.Parallel()
	cfg := testConfig()
	hs := testHandoffSpec()
	names := namesFor(hs.RunID)

	args, err := createContainerArgs(buildExporterSpec(cfg, hs, names, testOwnershipLabel()))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"create", "--name", "freeside-handoff-golden-run-exporter",
		"--cpus", "4", "--memory", "2048M",
		"--label", "freeside.handoff=golden-run",
		"--label", "freeside.handoff-owner=00000000000000000000000000000000",
		"--mount", "type=volume,source=freeside-handoff-golden-run-ws,target=/workspace,readonly",
		"--network", "none",
		"--", cfg.ExporterImage,
	}
	want = append(want, cfg.ExporterCommand...)
	if !reflect.DeepEqual(args, want) {
		t.Errorf("args = %q, want %q", args, want)
	}

	agent := buildAgentSpec(cfg, hs, names, testOwnershipLabel(), "http://127.0.0.1:12345")
	agentArgs, err := createContainerArgs(agent)
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(agentArgs, " ")
	if !strings.Contains(joined, "type=volume,source=freeside-handoff-golden-run-ws,target=/workspace ") {
		t.Errorf("writer workspace mount missing or mis-phrased: %q", joined)
	}
	if strings.Contains(joined, "target=/workspace,readonly") {
		t.Errorf("writer workspace phrased readonly: %q", joined)
	}
	if !strings.Contains(joined, "type=volume,source=provider-cred,target=/credentials,readonly") {
		t.Errorf("credential mount not phrased readonly: %q", joined)
	}
	if !strings.Contains(joined, "--network "+names.Network) {
		t.Errorf("writer provider network missing or mis-phrased: %q", joined)
	}

	// After #591 the gate emits only volume mounts; a host bind of any shape is
	// refused outright, including the clean read-only regular-file source the old
	// single-file-bind path would have phrased.
	bindSource := filepath.Join(t.TempDir(), "snapshot")
	if err := os.WriteFile(bindSource, []byte("snapshot"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, bind := range []Mount{
		{Type: MountBind, Source: bindSource, Target: "/m/file", ReadOnly: true},
		{Type: MountBind, Source: bindSource, Target: "/m/file"},
		{Type: MountBind, Source: "relative", Target: "/m/file", ReadOnly: true},
		{Type: MountBind, Source: t.TempDir(), Target: "/m/file", ReadOnly: true},
	} {
		if _, err := createContainerArgs(ContainerSpec{
			Name: "x", Image: "img", Mounts: []Mount{bind}, NetworkDisabled: true,
			Size: testContainerSize,
		}); err == nil {
			t.Errorf("host bind mount phrased instead of refused: %+v", bind)
		}
	}
	if _, err := createContainerArgs(ContainerSpec{Name: "x", Image: "img", Size: testContainerSize}); err == nil {
		t.Error("implicit runtime-default network phrased instead of refused")
	}
}

func TestCopyArgs(t *testing.T) {
	t.Parallel()
	args, err := copyArgs("freeside-handoff-golden-run-seeder", "/seeds/checkout", "/seed")
	if err != nil {
		t.Fatal(err)
	}
	// The canonical subcommand, not the `cp` alias: the phrasing must not
	// depend on an alias surviving a runtime upgrade.
	want := []string{"copy", "/seeds/checkout", "freeside-handoff-golden-run-seeder:/seed"}
	if !reflect.DeepEqual(args, want) {
		t.Errorf("args = %q, want %q", args, want)
	}
}

// TestCopyArgsRefusesInjection is the copy boundary's fail-closed guard. The
// CLI addresses the container side as <container>:<path>, so a ':' anywhere
// could reparse the call against a different container's filesystem, and a
// leading '-' would be parsed as an option. Both are refused at phrasing time
// rather than escaped, so a direct Runtime caller cannot bypass the
// spec-level checks.
func TestCopyArgsRefusesInjection(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name                   string
		id, hostDir, targetDir string
	}{
		{"colon in id", "seed:er", "/seeds/checkout", "/seed"},
		{"colon in host dir", "seeder", "/seeds/check:out", "/seed"},
		{"colon in target dir", "seeder", "/seeds/checkout", "/se:ed"},
		{"newline in host dir", "seeder", "/seeds/check\nout", "/seed"},
		{"control character in id", "see\x00der", "/seeds/checkout", "/seed"},
		{"leading dash in id", "-seeder", "/seeds/checkout", "/seed"},
		{"empty id", "", "/seeds/checkout", "/seed"},
		{"empty host dir", "seeder", "", "/seed"},
		{"empty target dir", "seeder", "/seeds/checkout", ""},
		{"relative host dir", "seeder", "seeds/checkout", "/seed"},
		{"relative target dir", "seeder", "/seeds/checkout", "seed"},
		{"root host dir", "seeder", "/", "/seed"},
		{"root target dir", "seeder", "/seeds/checkout", "/"},
		{"uncleaned host dir", "seeder", "/seeds/../seeds/checkout", "/seed"},
		{"uncleaned target dir", "seeder", "/seeds/checkout", "/seed/../seed"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if args, err := copyArgs(tc.id, tc.hostDir, tc.targetDir); err == nil {
				t.Errorf("copyArgs() = %q, want an error", args)
			}
		})
	}
}

// TestCreateContainerArgsRefusesInjection is the CLI boundary's fail-closed
// guard for the two review findings: a bare-key env entry (which the CLI
// would inherit from the host) and a comma-bearing mount field (which the
// CLI would parse as an injected mount option) are both refused at phrasing
// time, so a direct Runtime caller cannot bypass the spec-level checks.
func TestCreateContainerArgsRefusesInjection(t *testing.T) {
	t.Parallel()
	base := ContainerSpec{
		Name:            "c",
		Image:           "img",
		Mounts:          []Mount{{Type: MountVolume, Source: "ws", Target: "/workspace"}},
		NetworkDisabled: true,
		Size:            testContainerSize,
	}
	cases := []struct {
		name   string
		mutate func(*ContainerSpec)
	}{
		{"bare env key inherits host", func(s *ContainerSpec) { s.Env = []string{"GITHUB_TOKEN"} }},
		{"empty env key", func(s *ContainerSpec) { s.Env = []string{"=v"} }},
		{"comma in mount source", func(s *ContainerSpec) { s.Mounts[0].Source = "ws,readonly" }},
		{"comma in mount target", func(s *ContainerSpec) { s.Mounts[0].Target = "/workspace,type=bind" }},
		{"newline in mount target", func(s *ContainerSpec) { s.Mounts[0].Target = "/workspace\nx" }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			spec := base
			spec.Mounts = append([]Mount(nil), base.Mounts...)
			tc.mutate(&spec)
			if _, err := createContainerArgs(spec); err == nil {
				t.Errorf("createContainerArgs accepted injection: %+v", spec)
			}
		})
	}
	const secret = "secret-fixture-value"
	secretSpec := base
	secretSpec.Env = []string{"github_pat_" + secret}
	if _, err := createContainerArgs(secretSpec); err == nil || strings.Contains(err.Error(), secret) {
		t.Errorf("bare-entry refusal leaked or accepted the environment value: %v", err)
	}
	// An explicit key=value env and clean mounts still pass.
	ok := base
	ok.Env = []string{"AGENT_MODE=fixture"}
	if _, err := createContainerArgs(ok); err != nil {
		t.Errorf("clean spec refused: %v", err)
	}
}

// TestCreateContainerRedactsStderr proves an external CLI failure cannot
// echo an accepted explicit environment credential through the Runtime
// error. The exit status remains available for operational classification.
func TestCreateContainerRedactsStderr(t *testing.T) {
	t.Parallel()
	bin := filepath.Join(t.TempDir(), "container-fixture")
	execfixture.Write(t, bin, []byte("#!/bin/sh\nprintf '%s\\n' \"$@\" >&2\nexit 7\n"), 0o700)
	const secret = "secret-fixture-value"
	err := NewCLIRuntime(bin).CreateContainer(context.Background(), ContainerSpec{
		Size:            testContainerSize,
		Name:            "fixture",
		Image:           "fixture-image",
		Env:             []string{"PROVIDER_TOKEN=" + secret},
		NetworkDisabled: true,
	})
	if err == nil {
		t.Fatal("CreateContainer returned nil, want exit error")
	}
	if strings.Contains(err.Error(), secret) || strings.Contains(err.Error(), "PROVIDER_TOKEN") {
		t.Errorf("CreateContainer error leaked an environment credential: %v", err)
	}
	if !strings.Contains(err.Error(), "exit status 7") {
		t.Errorf("CreateContainer error lost the safe exit status: %v", err)
	}
}

// TestListInspectExportWithholdStderr proves the calls that touch objects
// beyond the gate's own deterministic names (list, inspect, export) never fold
// the runtime's stderr into their error: a runtime/XPC message can name a
// foreign user-created object, and these errors reach ConformanceFailure.Reason.
func TestListInspectExportWithholdStderr(t *testing.T) {
	t.Parallel()
	bin := filepath.Join(t.TempDir(), "container-fixture")
	execfixture.Write(t, bin, []byte("#!/bin/sh\nprintf 'foreign-container-SECRET\\n' >&2\nexit 7\n"), 0o700)
	rt := NewCLIRuntime(bin)
	const foreign = "foreign-container-SECRET"
	ctx := context.Background()
	calls := map[string]func() error{
		"inspect":         func() error { _, err := rt.Inspect(ctx, "gate-name"); return err },
		"list containers": func() error { _, err := rt.ListContainers(ctx); return err },
		"list volumes":    func() error { _, err := rt.ListVolumes(ctx); return err },
		"export":          func() error { return rt.ExportRootFS(ctx, "gate-name", &bytes.Buffer{}, 0) },
		"exec read": func() error {
			_, err := rt.ExecRead(ctx, "gate-name", liveTranscriptReadArgv(0, 64), 64)
			return err
		},
	}
	for name, call := range calls {
		t.Run(name, func(t *testing.T) {
			err := call()
			if err == nil {
				t.Fatal("call returned nil, want exit error")
			}
			if strings.Contains(err.Error(), foreign) {
				t.Errorf("%s error folded runtime stderr naming a foreign object: %v", name, err)
			}
			if !strings.Contains(err.Error(), "exit status 7") {
				t.Errorf("%s error lost the safe exit status: %v", name, err)
			}
		})
	}
}

// TestRuntimeStderrKeepsItsTail proves the stderr a mutation reports is
// bounded and keeps its end, where the runtime prints why the call failed,
// marking the dropped head.
func TestRuntimeStderrKeepsItsTail(t *testing.T) {
	t.Parallel()
	bin := filepath.Join(t.TempDir(), "container-fixture")
	const cause = "Error: volume quota exceeded"
	script := "#!/bin/sh\n" +
		"head -c 4096 /dev/zero | tr '\\0' n >&2\n" +
		"echo '" + cause + "' >&2\n" +
		"exit 3\n"
	execfixture.Write(t, bin, []byte(script), 0o700)

	err := NewCLIRuntime(bin).CreateVolume(context.Background(), "fixture-volume", 64, nil)
	if err == nil {
		t.Fatal("CreateVolume succeeded against a failing runtime")
	}
	if !errors.Is(err, errStderrTruncated) {
		t.Errorf("error %v does not mark its stderr truncated", err)
	}
	msg := err.Error()
	if !strings.Contains(msg, "exit status 3") {
		t.Errorf("error %q lost the exit status", msg)
	}
	_, reported, marked := strings.Cut(msg, ": ...")
	if !marked || !strings.HasPrefix(reported, "n") || !strings.HasSuffix(reported, cause) {
		t.Fatalf("error %q does not keep stderr's tail behind a truncation marker", msg)
	}
	if len(reported) > 512 {
		t.Errorf("error reports %d bytes of stderr, bound 512", len(reported))
	}
}

// cancelOnWrite ends its context with cause on the first write, so a test
// can end a runtime call's context while the process is running, with no
// timer.
type cancelOnWrite struct {
	cancel context.CancelCauseFunc
	cause  error
}

func (w cancelOnWrite) Write(p []byte) (int, error) {
	w.cancel(w.cause)
	return len(p), nil
}

// TestRuntimeCallNamesTheContextThatEndedIt pins #3337: a runtime call that
// fails after its context ended says how long it ran and the context's cause,
// in both the redacted and the stderr-reporting branch, while the error chain
// keeps only what it held before. Callers classify a runtime failure by
// context.DeadlineExceeded, so the cause must never join the chain.
func TestRuntimeCallNamesTheContextThatEndedIt(t *testing.T) {
	t.Parallel()
	bin := filepath.Join(t.TempDir(), "container-fixture")
	// Announces itself on stdout, then outlives any test unless killed.
	execfixture.Write(t, bin, []byte("#!/bin/sh\necho started\necho runtime-stderr >&2\nexec sleep 60\n"), 0o700)
	// Shaped as the real budgets' causes are, wrapping the deadline class
	// that must still stay out of the call's chain.
	budget := fmt.Errorf("adapter proof passed its adapterProofBudget of 3m0s: %w", context.DeadlineExceeded)
	for _, reportStderr := range []bool{false, true} {
		t.Run(fmt.Sprintf("reportStderr=%t", reportStderr), func(t *testing.T) {
			t.Parallel()
			t.Run("ended while running", func(t *testing.T) {
				t.Parallel()
				ctx, cancel := context.WithCancelCause(t.Context())
				defer cancel(nil)
				cmd := osexec.CommandContext(ctx, bin, "start", "fixture") //nolint:gosec // G204: test-owned fixture executable
				err := runPrepared(ctx, cmd, cancelOnWrite{cancel: cancel, cause: budget}, reportStderr, "start")
				msg := fmt.Sprint(err)
				if !strings.HasPrefix(msg, "container start: ran ") ||
					!strings.Contains(msg, "before its context ended ("+budget.Error()+"): signal: killed") {
					t.Fatalf("error %q does not name how long the call ran and why its context ended", msg)
				}
				var exitErr *osexec.ExitError
				if !errors.As(err, &exitErr) {
					t.Fatalf("error %v lost its exit error", err)
				}
				if errors.Is(err, budget) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("error %v carries the context's end in its chain", err)
				}
			})
			t.Run("ended before start", func(t *testing.T) {
				t.Parallel()
				ctx, cancel := context.WithDeadlineCause(t.Context(), time.Now().Add(-time.Second), budget)
				defer cancel()
				cmd := osexec.CommandContext(ctx, bin, "start", "fixture") //nolint:gosec // G204: test-owned fixture executable
				err := runPrepared(ctx, cmd, io.Discard, reportStderr, "start")
				if !strings.Contains(fmt.Sprint(err), "before its context ended ("+budget.Error()+")") {
					t.Fatalf("error %v does not name why its context ended", err)
				}
				// Start reports the done context itself, as it did before;
				// the cause stays out of the chain.
				if !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, budget) {
					t.Fatalf("error %v: want Start's deadline error and no cause in the chain", err)
				}
			})
		})
	}
}

// TestRuntimeCallUnderALiveContextKeepsItsMessage pins that a call killed
// while its context is live (by the OS, say) gets no deadline wording: the
// message stays exactly what it was before #3337.
func TestRuntimeCallUnderALiveContextKeepsItsMessage(t *testing.T) {
	t.Parallel()
	bin := filepath.Join(t.TempDir(), "container-fixture")
	execfixture.Write(t, bin, []byte("#!/bin/sh\necho runtime-stderr >&2\nkill -KILL $$\n"), 0o700)
	for reportStderr, want := range map[bool]string{
		false: "container start: signal: killed",
		true:  "container start: signal: killed: runtime-stderr",
	} {
		err := runPrepared(t.Context(), osexec.CommandContext(t.Context(), bin, "start"), io.Discard, reportStderr, "start") //nolint:gosec // G204: test-owned fixture executable
		if fmt.Sprint(err) != want {
			t.Errorf("reportStderr=%t: error %q, want %q", reportStderr, err, want)
		}
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, errStderrTruncated) {
			t.Errorf("reportStderr=%t: error %v gained a classification", reportStderr, err)
		}
	}
}

// TestRuntimeStdoutBounds proves a wedged runtime flooding stdout cannot
// exhaust daemon memory: a JSON-producing call caps stdout and fails closed
// rather than buffering the whole stream, while a no-output call drains it to
// io.Discard and still succeeds.
func TestRuntimeStdoutBounds(t *testing.T) {
	t.Parallel()
	bin := filepath.Join(t.TempDir(), "container-fixture")
	// Emit more than maxRuntimeOutput (16 MiB) regardless of the subcommand.
	script := "#!/bin/sh\ndd if=/dev/zero bs=1048576 count=17 2>/dev/null\n"
	execfixture.Write(t, bin, []byte(script), 0o700)
	rt := NewCLIRuntime(bin)

	if _, err := rt.ListContainers(context.Background()); err == nil {
		t.Error("ListContainers accepted an over-cap stdout flood")
	}
	if err := rt.DeleteContainer(context.Background(), "any"); err != nil {
		t.Errorf("DeleteContainer on a stdout flood = %v, want nil (drained)", err)
	}
}

// TestExportRootFSStreamsStdout pins the boundary CLIRuntime can enforce: the
// CLI emits its default stdout stream into the caller-owned bounded Writer.
func TestExportRootFSStreamsStdout(t *testing.T) {
	t.Parallel()
	bin := filepath.Join(t.TempDir(), "container-fixture")
	script := "#!/bin/sh\n" +
		"[ \"$1\" = export ] || exit 8\n" +
		"[ \"$2\" = fixture ] || exit 9\n" +
		"printf archive-bytes\n"
	execfixture.Write(t, bin, []byte(script), 0o700)
	var dest bytes.Buffer
	if err := NewCLIRuntime(bin).ExportRootFS(context.Background(), "fixture", &dest, 1024); err != nil {
		t.Fatal(err)
	}
	if got := dest.String(); got != "archive-bytes" {
		t.Errorf("streamed archive = %q, want archive-bytes", got)
	}
}

// TestCreateContainerArgsTerminatesOptions proves a dash-prefixed image or
// command word cannot be reparsed as a create option: "--" precedes the
// image, so everything after it is positional. Without this, an image of
// "--mount" would let the next word realize a host bind outside the spec.
func TestCreateContainerArgsTerminatesOptions(t *testing.T) {
	t.Parallel()
	spec := ContainerSpec{
		Name:            "c",
		Image:           "--mount",
		Command:         []string{"type=bind,source=/Users,target=/host"},
		Mounts:          []Mount{{Type: MountVolume, Source: "ws", Target: "/workspace"}},
		NetworkDisabled: true,
		Size:            testContainerSize,
	}
	args, err := createContainerArgs(spec)
	if err != nil {
		t.Fatal(err)
	}
	// The image must appear immediately after a "--" terminator.
	term := -1
	for i, a := range args {
		if a == "--" {
			term = i
			break
		}
	}
	if term < 0 || term+1 >= len(args) || args[term+1] != "--mount" {
		t.Fatalf("image not positioned after a -- terminator: %q", args)
	}
	// The image and command sit in the positional tail, after the terminator.
	if got := args[term+1:]; got[0] != spec.Image || got[1] != spec.Command[0] {
		t.Errorf("positional tail = %q, want image then command", got)
	}
}

// TestExecReadArgv pins the exec form: root, no environment, no stdin or
// terminal, the container, then the caller's argv verbatim.
func TestExecReadArgv(t *testing.T) {
	t.Parallel()
	bin := filepath.Join(t.TempDir(), "container-fixture")
	execfixture.Write(t, bin, []byte("#!/bin/sh\nfor a in \"$@\"; do printf '%s\\0' \"$a\"; done\n"), 0o700)
	argv := liveTranscriptReadArgv(9, 1<<20)
	out, err := NewCLIRuntime(bin).ExecRead(context.Background(), "writer-name", argv, 1<<20)
	if err != nil {
		t.Fatalf("ExecRead = %v", err)
	}
	got := strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00")
	want := append([]string{"exec", "--user", "0:0", "writer-name"}, argv...)
	if !slices.Equal(got, want) {
		t.Errorf("argv = %q, want %q", got, want)
	}
}

// TestExecReadRefusesOutputPastItsCap: output past the cap fails the call
// and returns no prefix, so a caller never mistakes a truncated read for a
// whole one.
func TestExecReadRefusesOutputPastItsCap(t *testing.T) {
	t.Parallel()
	bin := filepath.Join(t.TempDir(), "container-fixture")
	execfixture.Write(t, bin, []byte("#!/bin/sh\nhead -c 4096 /dev/zero\n"), 0o700)
	rt := NewCLIRuntime(bin)
	out, err := rt.ExecRead(context.Background(), "writer-name", []string{"true"}, 4095)
	if err == nil || out != nil {
		t.Fatalf("ExecRead over the cap = %d bytes, %v; want refusal", len(out), err)
	}
	out, err = rt.ExecRead(context.Background(), "writer-name", []string{"true"}, 4096)
	if err != nil || len(out) != 4096 {
		t.Fatalf("ExecRead at the cap = %d bytes, %v; want 4096", len(out), err)
	}
}

// TestCreateContainerArgsTerminal: a Terminal spec adds --tty, the one
// create flag the sign-in guest needs, before the option terminator.
func TestCreateContainerArgsTerminal(t *testing.T) {
	t.Parallel()
	spec := ContainerSpec{Name: "x", Image: "img", NetworkDisabled: true, Size: testContainerSize, Command: []string{"agy"}}
	plain, err := createContainerArgs(spec)
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(plain, "--tty") {
		t.Errorf("args without Terminal = %q carry --tty", plain)
	}
	spec.Terminal = true
	args, err := createContainerArgs(spec)
	if err != nil {
		t.Fatal(err)
	}
	tty, end := slices.Index(args, "--tty"), slices.Index(args, "--")
	if tty < 0 || tty > end || slices.Contains(args, "--interactive") {
		t.Errorf("args with Terminal = %q, want --tty alone before --", args)
	}
}

// TestDecodeInspectTerminal: the terminal setting is observed only when the
// report carries it.
func TestDecodeInspectTerminal(t *testing.T) {
	t.Parallel()
	report := func(initProcess string) string {
		return `[{"id":"c","configuration":{"id":"c","initProcess":{"environment":[]` + initProcess +
			`},"ssh":false,"publishedPorts":[],"publishedSockets":[]},"status":{"state":"stopped"}}]`
	}
	for name, tc := range map[string]struct {
		initProcess        string
		terminal, observed bool
	}{
		"absent": {"", false, false},
		"false":  {`,"terminal":false`, false, true},
		"true":   {`,"terminal":true`, true, true},
	} {
		rep, err := decodeInspect([]byte(report(tc.initProcess)), "c")
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if rep.Terminal != tc.terminal || rep.TerminalObserved != tc.observed {
			t.Errorf("%s: terminal %v observed %v, want %v %v", name, rep.Terminal, rep.TerminalObserved, tc.terminal, tc.observed)
		}
	}
}

// TestStartAttached runs the CLI's attached start against a fixture that
// echoes its arguments, relays stdin, and exits with a chosen status.
func TestStartAttached(t *testing.T) {
	t.Parallel()
	bin := filepath.Join(t.TempDir(), "container-fixture")
	execfixture.Write(t, bin, []byte("#!/bin/sh\nprintf '%s\\n' \"$@\" >&2\ncat\nexit 5\n"), 0o700)
	rt := NewCLIRuntime(bin)

	var stdout, stderr bytes.Buffer
	status, err := rt.StartAttached(t.Context(), "guest", strings.NewReader("pasted-code\n"), &stdout, &stderr)
	if err != nil || status != 5 {
		t.Fatalf("StartAttached = %d, %v; want the CLI's status 5", status, err)
	}
	if got := stderr.String(); got != "start\n--attach\n--interactive\nguest\n" {
		t.Errorf("argv = %q", got)
	}
	if stdout.String() != "pasted-code\n" {
		t.Errorf("stdout = %q, want stdin relayed", stdout.String())
	}

	stderr.Reset()
	if status, err := rt.StartAttached(t.Context(), "guest", nil, nil, &stderr); err != nil || status != 5 {
		t.Fatalf("StartAttached without stdin = %d, %v", status, err)
	}
	if got := stderr.String(); got != "start\n--attach\nguest\n" {
		t.Errorf("argv without stdin = %q, want no --interactive", got)
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := rt.StartAttached(ctx, "guest", nil, nil, nil); err == nil {
		t.Error("StartAttached under an ended context returned a status")
	}
}
