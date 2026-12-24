package cordon

import (
	"testing"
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
