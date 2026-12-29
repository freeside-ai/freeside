//go:build darwin && arm64 && cgo

package store

import (
	"errors"
	"testing"

	cp "github.com/freeside-ai/freeside/daemon/internal/cleanupprojection"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"golang.org/x/sys/unix"
)

func TestProjectionReleaseRollback(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s := openTemplateStore(t, Options{})
	f := projectionFixture(t, s)
	in := projectionInput()
	first, original := releaseOccurrence(t, s, f, cp.Release)
	a, err := s.ProjectCleanup(ctx, first, in, "")
	build, buildErr := unix.Sysctl("kern.osversion")
	automationOK(t, buildErr)
	if build != "26B131" || errors.Is(err, cp.ErrUnsupported) {
		if !errors.Is(err, cp.ErrUnsupported) || a != (cp.Advice{}) || receipts(t, s, first)[0].Disposition != "held" {
			t.Fatal("accepted unsupported host")
		}
		return
	}
	automationOK(t, err)
	if !a.Changed {
		t.Fatal("missing proposal")
	}
	bad, _ := releaseOccurrence(t, s, f, f.pin.Build)
	if _, err = s.ProjectCleanup(ctx, bad, in, ""); !errors.Is(err, domain.ErrAutomationDenied) {
		t.Fatal("accepted substitute", err)
	}
	if _, err = s.ProjectCleanup(ctx, first, in, ""); !errors.Is(err, domain.ErrAutomationDenied) {
		t.Fatal("stale retry", err)
	}
	restored, _ := releaseOccurrence(t, s, f, cp.Release)
	b, err := s.ProjectCleanup(ctx, restored, in, original)
	automationOK(t, err)
	if a != b {
		t.Fatal("release changed")
	}
	records := receipts(t, s, restored)
	if len(records) != 1 || records[0].RestoredFrom != original || records[0].Disposition != "changed" || records[0].Result != automationID(t, b) || len(receipts(t, s, first)) != 2 || receipts(t, s, bad)[0].Disposition != "held" {
		t.Fatal("missing evidence")
	}
}
