package domain_test

import (
	"errors"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

// TestControlPlaneValidate: one refusal per rule the record keeps.
func TestControlPlaneValidate(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		mutate  func(*domain.ControlPlane)
		wantErr error
	}{
		{"standalone", func(*domain.ControlPlane) {}, nil},
		{"portable", func(c *domain.ControlPlane) { c.Mode = domain.ControlPlanePortable }, nil},
		{"missing id", func(c *domain.ControlPlane) { c.ID = "" }, domain.ErrEmptyID},
		{"missing mode", func(c *domain.ControlPlane) { c.Mode = "" }, domain.ErrInvalidControlPlane},
		{"unknown mode", func(c *domain.ControlPlane) { c.Mode = "replicated" }, domain.ErrInvalidControlPlane},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			plane := domain.ControlPlane{ID: "cp-1", Mode: domain.ControlPlaneStandalone}
			tc.mutate(&plane)
			if err := plane.Validate(); !errors.Is(err, tc.wantErr) || (tc.wantErr == nil) != (err == nil) {
				t.Fatalf("Validate() = %v, want %v", err, tc.wantErr)
			}
		})
	}
}

// TestEnrolledHostValidate: one refusal per rule the record keeps.
func TestEnrolledHostValidate(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 2, 9, 0, 0, 0, time.UTC)
	cases := []struct {
		name    string
		mutate  func(*domain.EnrolledHost)
		wantErr error
	}{
		{"valid", func(*domain.EnrolledHost) {}, nil},
		{"missing id", func(h *domain.EnrolledHost) { h.ID = "" }, domain.ErrEmptyID},
		{"empty public key", func(h *domain.EnrolledHost) { h.PublicKey = "" }, domain.ErrInvalidEnrolledHost},
		{"public key with surrounding space", func(h *domain.EnrolledHost) { h.PublicKey = " key" }, domain.ErrInvalidEnrolledHost},
		{"public key over two lines", func(h *domain.EnrolledHost) { h.PublicKey = "a\nb" }, domain.ErrInvalidEnrolledHost},
		{"missing enrolled_at", func(h *domain.EnrolledHost) { h.EnrolledAt = time.Time{} }, domain.ErrMissingTimestamp},
		{"enrolled_at not UTC", func(h *domain.EnrolledHost) {
			h.EnrolledAt = at.In(time.FixedZone("UTC+1", 3600))
		}, domain.ErrTimestampNotUTC},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			host := domain.EnrolledHost{ID: "studio", PublicKey: "ssh-ed25519 AAAA", EnrolledAt: at}
			tc.mutate(&host)
			if err := host.Validate(); !errors.Is(err, tc.wantErr) || (tc.wantErr == nil) != (err == nil) {
				t.Fatalf("Validate() = %v, want %v", err, tc.wantErr)
			}
		})
	}
}
