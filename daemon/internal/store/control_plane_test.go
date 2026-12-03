package store_test

import (
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func readControlPlane(t *testing.T, s *store.Store) domain.ControlPlane {
	t.Helper()
	var plane domain.ControlPlane
	if err := s.Read(t.Context(), func(tx *store.ReadTx) error {
		var err error
		plane, err = tx.ControlPlane(t.Context())
		return err
	}); err != nil {
		t.Fatalf("ControlPlane: %v", err)
	}
	return plane
}

// TestControlPlaneSeededStandalone: the migration seeds one standalone
// control plane with a generated id, and every mode round-trips with the
// id kept and the server revision unmoved.
func TestControlPlaneSeededStandalone(t *testing.T) {
	t.Parallel()
	s := openStore(t, store.Options{})
	seeded := readControlPlane(t, s)
	if seeded.Mode != domain.ControlPlaneStandalone || seeded.ID == "" {
		t.Fatalf("seeded control plane = %+v, want standalone with an id", seeded)
	}
	revision := serverRevision(t, s)
	for _, mode := range domain.AllControlPlaneModes {
		if err := s.WriteInternal(t.Context(), func(tx *store.InternalTx) error {
			return tx.SetControlPlaneMode(t.Context(), mode)
		}); err != nil {
			t.Fatalf("SetControlPlaneMode(%q): %v", mode, err)
		}
		if got, want := readControlPlane(t, s), (domain.ControlPlane{ID: seeded.ID, Mode: mode}); got != want {
			t.Fatalf("after SetControlPlaneMode(%q) = %+v, want %+v", mode, got, want)
		}
	}
	if err := s.WriteInternal(t.Context(), func(tx *store.InternalTx) error {
		return tx.SetControlPlaneMode(t.Context(), "replicated")
	}); !errors.Is(err, domain.ErrInvalidControlPlane) {
		t.Fatalf("SetControlPlaneMode(unknown) = %v, want ErrInvalidControlPlane", err)
	}
	if got := serverRevision(t, s); got != revision {
		t.Fatalf("server revision moved from %d to %d", revision, got)
	}
}

// TestEnrolledHosts: a host round-trips and lists, and a second host with
// the same id or the same public key is refused.
func TestEnrolledHosts(t *testing.T) {
	t.Parallel()
	s := openStore(t, store.Options{})
	at := time.Date(2026, 12, 2, 9, 0, 0, 0, time.UTC)
	studio := domain.EnrolledHost{ID: "studio", PublicKey: "ssh-ed25519 AAAAstudio", EnrolledAt: at}
	laptop := domain.EnrolledHost{ID: "laptop", PublicKey: "ssh-ed25519 AAAAlaptop", EnrolledAt: at.Add(time.Hour)}
	add := func(host domain.EnrolledHost) error {
		return s.WriteInternal(t.Context(), func(tx *store.InternalTx) error {
			return tx.AddEnrolledHost(t.Context(), host)
		})
	}
	for _, host := range []domain.EnrolledHost{studio, laptop} {
		if err := add(host); err != nil {
			t.Fatalf("AddEnrolledHost(%q): %v", host.ID, err)
		}
	}
	for name, host := range map[string]domain.EnrolledHost{
		"same id":         {ID: studio.ID, PublicKey: "ssh-ed25519 AAAAother", EnrolledAt: at},
		"same public key": {ID: "other", PublicKey: laptop.PublicKey, EnrolledAt: at},
	} {
		if err := add(host); !errors.Is(err, domain.ErrEnrolledHostExists) {
			t.Fatalf("AddEnrolledHost(%s) = %v, want ErrEnrolledHostExists", name, err)
		}
	}
	var (
		got    domain.EnrolledHost
		listed []domain.EnrolledHost
	)
	if err := s.Read(t.Context(), func(tx *store.ReadTx) error {
		var err error
		if got, err = tx.EnrolledHost(t.Context(), studio.ID); err != nil {
			return err
		}
		if _, err := tx.EnrolledHost(t.Context(), "absent"); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("EnrolledHost(absent) = %v, want ErrNotFound", err)
		}
		listed, err = tx.ListEnrolledHosts(t.Context())
		return err
	}); err != nil {
		t.Fatalf("read enrolled hosts: %v", err)
	}
	if got != studio {
		t.Fatalf("EnrolledHost = %+v, want %+v", got, studio)
	}
	if want := []domain.EnrolledHost{laptop, studio}; !reflect.DeepEqual(listed, want) {
		t.Fatalf("ListEnrolledHosts = %+v, want %+v", listed, want)
	}
}
