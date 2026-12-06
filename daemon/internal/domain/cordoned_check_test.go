package domain_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func validCordonedCheckAdmission() domain.CordonedCheckAdmission {
	ended := time.Date(2026, 8, 3, 12, 5, 0, 0, time.UTC)
	return domain.CordonedCheckAdmission{
		InvocationID: "verify-run-1", RunID: "run-1",
		IsolationClass:             domain.BackendCordonedHostProcess,
		ExecutionHostID:            domain.DaemonHostID,
		BackendConfigurationDigest: domain.Digest("sha256:" + strings.Repeat("a", 64)),
		OperatingMode:              domain.ModeUnattended,
		Commands:                   2,
		AdmittedAt:                 time.Date(2026, 8, 3, 12, 0, 0, 0, time.UTC),
		EndedAt:                    &ended,
	}
}

func TestCordonedCheckAdmissionValidate(t *testing.T) {
	t.Parallel()
	if err := validCordonedCheckAdmission().Validate(); err != nil {
		t.Fatalf("cordoned admission on the daemon's host: %v", err)
	}
	uncordoned := validCordonedCheckAdmission()
	uncordoned.IsolationClass, uncordoned.ExecutionHostID = domain.BackendUncordonedSimulatorHostProcess, "mini-1"
	if err := uncordoned.Validate(); err != nil {
		t.Fatalf("uncordoned admission on another host: %v", err)
	}
	holding := validCordonedCheckAdmission()
	holding.EndedAt = nil
	if err := holding.Validate(); err != nil {
		t.Fatalf("admission still holding its place: %v", err)
	}
	for name, test := range map[string]struct {
		mutate  func(*domain.CordonedCheckAdmission)
		wantErr error
	}{
		"no invocation":             {func(a *domain.CordonedCheckAdmission) { a.InvocationID = "" }, domain.ErrEmptyID},
		"no run":                    {func(a *domain.CordonedCheckAdmission) { a.RunID = "" }, domain.ErrEmptyID},
		"no host":                   {func(a *domain.CordonedCheckAdmission) { a.ExecutionHostID = "" }, domain.ErrEmptyID},
		"ward class":                {func(a *domain.CordonedCheckAdmission) { a.IsolationClass = domain.BackendFreshVMReadOnlyVolumeHandoff }, domain.ErrInvalidCordonedCheck},
		"uncordoned on daemon host": {func(a *domain.CordonedCheckAdmission) { a.IsolationClass = domain.BackendUncordonedDesktopHostProcess }, domain.ErrUncordonedOnDaemonOwnerHost},
		"unbound configuration":     {func(a *domain.CordonedCheckAdmission) { a.BackendConfigurationDigest = "sha256:short" }, domain.ErrConformanceConfigurationUnbound},
		"unknown mode":              {func(a *domain.CordonedCheckAdmission) { a.OperatingMode = "" }, domain.ErrInvalidOperatingMode},
		"no commands":               {func(a *domain.CordonedCheckAdmission) { a.Commands = 0 }, domain.ErrInvalidCordonedCheck},
		"no admitted_at":            {func(a *domain.CordonedCheckAdmission) { a.AdmittedAt = time.Time{} }, domain.ErrMissingTimestamp},
		"non-UTC admitted_at":       {func(a *domain.CordonedCheckAdmission) { a.AdmittedAt = a.AdmittedAt.In(time.FixedZone("x", 3600)) }, domain.ErrTimestampNotUTC},
		"non-UTC ended_at": {func(a *domain.CordonedCheckAdmission) {
			ended := a.EndedAt.In(time.FixedZone("x", 3600))
			a.EndedAt = &ended
		}, domain.ErrTimestampNotUTC},
		"ended before admitted": {func(a *domain.CordonedCheckAdmission) {
			ended := a.AdmittedAt.Add(-time.Second)
			a.EndedAt = &ended
		}, domain.ErrInvalidCordonedCheck},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			admission := validCordonedCheckAdmission()
			test.mutate(&admission)
			if err := admission.Validate(); !errors.Is(err, test.wantErr) {
				t.Fatalf("Validate() = %v, want %v", err, test.wantErr)
			}
		})
	}
}

func TestVerificationCommandValidate(t *testing.T) {
	t.Parallel()
	class := domain.BackendCordonedHostProcess
	host := domain.DaemonHostID
	unplaced := domain.VerificationCommand{InvocationID: "verify-run-1", RunID: "run-1", Ordinal: 0, Room: "build"}
	if err := unplaced.Validate(); err != nil {
		t.Fatalf("command with no placement: %v", err)
	}
	placed := unplaced
	placed.IsolationClass, placed.ExecutionHostID = &class, &host
	if err := placed.Validate(); err != nil {
		t.Fatalf("placed command: %v", err)
	}
	unknownClass := domain.RunnerBackendClass("future_class")
	emptyHost := domain.ExecutionHostID("")
	for name, test := range map[string]struct {
		mutate  func(*domain.VerificationCommand)
		wantErr error
	}{
		"no invocation":    {func(c *domain.VerificationCommand) { c.InvocationID = "" }, domain.ErrEmptyID},
		"no run":           {func(c *domain.VerificationCommand) { c.RunID = "" }, domain.ErrEmptyID},
		"no room":          {func(c *domain.VerificationCommand) { c.Room = "" }, domain.ErrEmptyID},
		"negative ordinal": {func(c *domain.VerificationCommand) { c.Ordinal = -1 }, domain.ErrNegativeSize},
		"class alone":      {func(c *domain.VerificationCommand) { c.ExecutionHostID = nil }, domain.ErrInvalidCordonedCheck},
		"host alone":       {func(c *domain.VerificationCommand) { c.IsolationClass = nil }, domain.ErrInvalidCordonedCheck},
		"unknown class":    {func(c *domain.VerificationCommand) { c.IsolationClass = &unknownClass }, domain.ErrInvalidCordonedCheck},
		"empty host":       {func(c *domain.VerificationCommand) { c.ExecutionHostID = &emptyHost }, domain.ErrInvalidCordonedCheck},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			command := placed
			test.mutate(&command)
			if err := command.Validate(); !errors.Is(err, test.wantErr) {
				t.Fatalf("Validate() = %v, want %v", err, test.wantErr)
			}
		})
	}
}
