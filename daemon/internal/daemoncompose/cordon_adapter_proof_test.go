package daemoncompose

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec/claude"
)

func TestTheCordonedAdapterProofSettlesApartFromTheImagePass(t *testing.T) {
	t.Parallel()
	image := "ghcr.io/owner/project@sha256:" + domain.ImageRef(strings.Repeat("d", 64))
	notFinished := &cordonProofRetryError{errors.New("no host could launch it")}
	type held struct {
		ran bool
		err error
	}
	for name, tc := range map[string]struct {
		imageErr                                 error
		unpublished                              bool
		held                                     []held
		wantImageRetries, wantHeld, wantRechecks int
	}{
		"a cordoned proof that didn't finish leaves a passed image its recheck and is retried alone": {
			held: []held{{true, notFinished}, {true, nil}}, wantHeld: 2, wantRechecks: 2,
		},
		"a cordoned proof the daemon can't run doesn't fail the image's pass": {
			held: []held{{false, errors.New("read the recovery directory: disk failure")}}, wantHeld: 1, wantRechecks: 1,
		},
		"a cordoned retry outlasts the image losing its published proof": {
			imageErr: testAdapterProofOverran(), unpublished: true, held: []held{{true, notFinished}, {true, nil}},
			wantHeld: 2, wantRechecks: 1,
		},
		"a cordoned pass is rechecked while the image's adapter proof is retried": {
			imageErr: testAdapterProofOverran(), held: []held{{true, nil}},
			wantImageRetries: 1, wantHeld: 2, wantRechecks: 2,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				var (
					mu                              sync.Mutex
					imageRetries, heldRan, rechecks int
				)
				ward := newFakeWard()
				follower := newConformanceFollower(followerConfig{
					Ledger: ward, Retire: ward.retire, Start: image, Now: time.Now, Logger: slog.New(slog.DiscardHandler),
					Prove: func(_ context.Context, proved domain.ImageRef) error {
						ward.publish(proved, true)
						return tc.imageErr
					},
					ProveAdapter: func(context.Context, domain.ImageRef) error {
						mu.Lock()
						defer mu.Unlock()
						imageRetries++
						return nil
					},
					ProveHeld: func(context.Context) (bool, error) {
						mu.Lock()
						defer mu.Unlock()
						heldRan++
						if heldRan > len(tc.held) {
							return false, nil
						}
						return tc.held[heldRan-1].ran, tc.held[heldRan-1].err
					},
					AfterProof: func(context.Context) {
						mu.Lock()
						defer mu.Unlock()
						rechecks++
					},
				})
				t.Cleanup(func() { _ = follower.Close(context.Background()) })

				follower.request(image)
				time.Sleep(time.Minute)
				if tc.unpublished {
					ward.publish(image, false)
				}
				time.Sleep(24 * time.Hour)

				mu.Lock()
				defer mu.Unlock()
				if imageRetries != tc.wantImageRetries || heldRan != tc.wantHeld || rechecks != tc.wantRechecks {
					t.Fatalf("image adapter retries = %d, cordoned proof runs = %d, writer-role rechecks = %d, want %d, %d, and %d",
						imageRetries, heldRan, rechecks, tc.wantImageRetries, tc.wantHeld, tc.wantRechecks)
				}
				if follower.failedFor(image) {
					t.Fatal("the cordoned proof's result failed the image's pass")
				}
			})
		})
	}
}

func TestTheCordonedAdapterProofTriesTheDaemonsHostFirst(t *testing.T) {
	t.Parallel()
	hosts := cordonProofHosts(map[domain.ExecutionHostID]*cordonGate{
		"mini-b": {}, domain.DaemonHostID: {}, "builder-a": {},
	})
	var order []domain.ExecutionHostID
	for _, host := range hosts {
		order = append(order, host.ID)
	}
	if want := []domain.ExecutionHostID{domain.DaemonHostID, "builder-a", "mini-b"}; !slices.Equal(order, want) {
		t.Fatalf("hosts = %v, want %v", order, want)
	}
}

func TestCordonedAdapterProofRecoveryRefusesASeedOutsideItsSeedRoot(t *testing.T) {
	t.Parallel()
	id := domain.InvocationID(cordonAdapterProofPrefix + "0123456789abcdef")
	seedName := cordonAdapterSeedPrefix + "victim"
	for name, seedIn := range map[string]func(seedRoot, outside string) (root, seed string){
		"a seed that climbs out of the seed root through a link": func(seedRoot, _ string) (string, string) {
			return seedRoot, seedRoot + "/link/../" + seedName
		},
		"a seed under another directory": func(seedRoot, outside string) (string, string) {
			return seedRoot, filepath.Join(outside, seedName)
		},
		"a seed root that isn't absolute": func(_, _ string) (string, string) {
			return ".", seedName
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			seedRoot, outside := t.TempDir(), t.TempDir()
			kept := filepath.Join(outside, seedName, "kept")
			if err := os.MkdirAll(kept, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(filepath.Join(outside, "under"), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(filepath.Join(outside, "under"), filepath.Join(seedRoot, "link")); err != nil {
				t.Fatal(err)
			}
			root, seed := seedIn(seedRoot, outside)
			proof := &CordonAdapterProof{StateDir: t.TempDir(), SeedRoot: root, Logger: slog.New(slog.DiscardHandler)}
			intent := cordonAdapterProofIntent{Version: 1, InvocationID: id, Host: domain.DaemonHostID, Seed: seed, Recorded: true}
			intent.Export.RunID = claude.RunIDFor(id)
			if err := proof.writeIntent(intent); err != nil {
				t.Fatal(err)
			}

			if err := proof.Recover(t.Context()); err == nil {
				t.Fatal("recovery accepted a record whose seed is outside the seed root")
			}
			if _, err := os.Stat(kept); err != nil {
				t.Fatalf("recovery reached outside the seed root: %v", err)
			}
		})
	}
}
