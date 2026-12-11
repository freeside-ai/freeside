package main

import (
	"bytes"
	"encoding/json"
	"io"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/operations"
)

func TestDoctorCommandReportsTheCordonedClass(t *testing.T) {
	t.Parallel()
	dbPath := filepath.Join(t.TempDir(), "freeside.db")
	seedTemplateStore(t, dbPath)
	backend := "sha256:" + strings.Repeat("a", 64)
	cordoned := "sha256:" + strings.Repeat("c", 64)
	if err := runDoctorCommand(t.Context(), []string{
		"-db", dbPath, "-backend-configuration-digest", backend, "-cordon-configuration-digest", "c",
	}, io.Discard, io.Discard); err == nil || !strings.Contains(err.Error(), "-cordon-configuration-digest") {
		t.Fatalf("doctor with a malformed cordon digest = %v", err)
	}
	var out bytes.Buffer
	err := runDoctorCommand(t.Context(), []string{
		"-db", dbPath, "-backend-configuration-digest", backend, "-cordon-configuration-digest", cordoned,
	}, &out, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "unhealthy") {
		t.Fatalf("doctor = %v, want an unhealthy report", err)
	}
	var report operations.DoctorReport
	if err := json.Unmarshal(out.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(report.Findings, func(f operations.DoctorFinding) bool { return f.Code == "cordoned_conformance" })
	if i < 0 || report.Findings[i].Healthy || !strings.Contains(report.Findings[i].Detail, cordoned) {
		t.Fatalf("findings = %+v, want an unhealthy cordoned_conformance naming %s", report.Findings, cordoned)
	}
}
