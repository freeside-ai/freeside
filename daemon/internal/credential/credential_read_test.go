package credential_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/claudetoken"
	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/credential"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

const (
	readSentinelToken = "sk-ant-" + "oat-READ-SENTINEL-0123456789abcdefghijklmnopqrstuv"
	readIdentity      = domain.AuthIdentityID("claude-main")
	readVolume        = "claude-main-auth"
)

type credentialReadRig struct {
	*probeRig
	volumes map[string]func() (runnerio.SetupTokenRead, error)
	read    []string
}

func newCredentialReadRig(t *testing.T) *credentialReadRig {
	t.Helper()
	return &credentialReadRig{
		probeRig: newProbeRig(t),
		volumes:  map[string]func() (runnerio.SetupTokenRead, error){},
	}
}

func (r *credentialReadRig) reader() credential.CredentialReader {
	return credential.CredentialReader{
		Store: r.st,
		ReadSetupToken: func(_ context.Context, volume string) (runnerio.SetupTokenRead, error) {
			r.read = append(r.read, volume)
			answer, ok := r.volumes[volume]
			if !ok {
				r.t.Fatalf("unexpected credential read of %q", volume)
			}
			return answer()
		},
		Now: func() time.Time { return r.clock },
	}
}

func (r *credentialReadRig) enrollment(id domain.ClientEnrollmentID) domain.ClientEnrollment {
	r.t.Helper()
	ctx := context.Background()
	var enrollment domain.ClientEnrollment
	if err := r.st.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		enrollment, err = tx.GetClientEnrollment(ctx, id)
		return err
	}); err != nil {
		r.t.Fatal(err)
	}
	return enrollment
}

func stored(t *testing.T, tokenDigest, treeDigest domain.Digest) func() (runnerio.SetupTokenRead, error) {
	t.Helper()
	token, err := runnerio.NewSetupToken([]byte(readSentinelToken))
	if err != nil {
		t.Fatal(err)
	}
	return func() (runnerio.SetupTokenRead, error) {
		return runnerio.SetupTokenRead{Token: token, TokenDigest: tokenDigest, TreeDigest: treeDigest}, nil
	}
}

func assertRefused(t *testing.T, token runnerio.SetupToken, err, want error) {
	t.Helper()
	if !errors.Is(err, want) {
		t.Errorf("read = %v, want %v", err, want)
	}
	if len(token.Reveal()) != 0 {
		t.Error("a refused read handed back a token")
	}
	if err != nil && strings.Contains(fmt.Sprintf("%v %+v %#v", err, err, err), readSentinelToken) {
		t.Error("a refusal carries the token")
	}
}

func TestCredentialReaderReturnsTheRecordedStore(t *testing.T) {
	t.Parallel()
	tokenHash, tree := probeDigest("token bytes"), probeDigest("volume tree")
	for name, recorded := range map[string]domain.Digest{"auth add": tokenHash, "auth adopt": tree} {
		t.Run(name, func(t *testing.T) {
			r := newCredentialReadRig(t)
			enrollment := r.enrollment(r.enrollClaude(readIdentity, recorded))
			r.volumes[readVolume] = stored(t, tokenHash, tree)
			reader := r.reader()
			for how, read := range map[string]func(context.Context, domain.ClientEnrollmentID, int) (runnerio.SetupToken, error){
				"held": reader.Read, "unheld": reader.ReadUnheld,
			} {
				token, err := read(context.Background(), enrollment.ID, 1)
				if err != nil || string(token.Reveal()) != readSentinelToken {
					t.Errorf("%s read = %v, want the stored token", how, err)
				}
			}
			if len(r.read) != 2 || r.read[0] != readVolume || r.read[1] != readVolume {
				t.Errorf("volumes read = %v, want the generation's volume once per read", r.read)
			}
		})
	}
}

func TestCredentialReaderRefuses(t *testing.T) {
	t.Parallel()
	tokenHash, tree := probeDigest("token bytes"), probeDigest("volume tree")
	ctx := context.Background()

	t.Run("not a Claude Code setup-token enrollment", func(t *testing.T) {
		r := newCredentialReadRig(t)
		codex := r.enrollCodex("codex-main", "/codex/auth.json", tokenHash)
		token, err := r.reader().Read(ctx, codex, 1)
		assertRefused(t, token, err, credential.ErrCredentialReadUnsupported)
		token, err = r.reader().ReadUnheld(ctx, codex, 1)
		assertRefused(t, token, err, credential.ErrCredentialReadUnsupported)
		if len(r.read) != 0 {
			t.Errorf("volumes read = %v, want none", r.read)
		}
	})

	t.Run("an enrollment the store does not hold", func(t *testing.T) {
		r := newCredentialReadRig(t)
		r.enrollClaude(readIdentity, tokenHash)
		for _, read := range []func(context.Context, domain.ClientEnrollmentID, int) (runnerio.SetupToken, error){
			r.reader().Read, r.reader().ReadUnheld,
		} {
			token, err := read(ctx, "claude-other/claude_code", 1)
			if err == nil || len(token.Reveal()) != 0 {
				t.Fatalf("read of an unknown enrollment = %v with a token", err)
			}
		}
		if len(r.read) != 0 {
			t.Errorf("volumes read = %v, want none", r.read)
		}
	})

	t.Run("live mutation lease", func(t *testing.T) {
		r := newCredentialReadRig(t)
		enrollment := r.enrollment(r.enrollClaude(readIdentity, tokenHash))
		r.volumes[readVolume] = stored(t, tokenHash, tree)
		lease, err := r.adapters.Leaser.Acquire(ctx, readIdentity, "refresh-in-flight", r.clock, r.clock.Add(time.Minute))
		if err != nil {
			t.Fatal(err)
		}
		token, err := r.reader().Read(ctx, enrollment.ID, 1)
		assertRefused(t, token, err, credential.ErrCredentialReadMutationLeaseLive)
		if len(r.read) != 0 {
			t.Errorf("volumes read = %v, want none under a live mutation lease", r.read)
		}
		current, err := r.adapters.Leaser.Get(ctx, readIdentity)
		if err != nil || current.Holder != lease.Holder || current.Fence != lease.Fence || !current.HeldAt(r.clock) {
			t.Errorf("mutation lease after the read = %+v, %v; want the mutator's own", current, err)
		}
	})

	t.Run("another generation is current", func(t *testing.T) {
		r := newCredentialReadRig(t)
		id := r.enrollClaude(readIdentity, tokenHash)
		enrollment := r.enrollment(id)
		r.volumes[readVolume] = stored(t, tokenHash, tree)
		if err := r.appendGeneration(readIdentity, id, tokenHash, r.clock); err != nil {
			t.Fatal(err)
		}
		r.clock = r.clock.Add(time.Hour)
		token, err := r.reader().Read(ctx, enrollment.ID, 1)
		assertRefused(t, token, err, credential.ErrCredentialReadGenerationChanged)
		token, err = r.reader().ReadUnheld(ctx, enrollment.ID, 1)
		assertRefused(t, token, err, credential.ErrCredentialReadGenerationChanged)
		if len(r.read) != 0 {
			t.Errorf("volumes read = %v, want none for a superseded generation", r.read)
		}
		if token, err := r.reader().Read(ctx, enrollment.ID, 2); err != nil || string(token.Reveal()) != readSentinelToken {
			t.Errorf("read of the current generation = %v, want its token", err)
		}
	})

	t.Run("generation changed during the read", func(t *testing.T) {
		r := newCredentialReadRig(t)
		id := r.enrollClaude(readIdentity, tokenHash)
		enrollment := r.enrollment(id)
		answer := stored(t, tokenHash, tree)
		r.volumes[readVolume] = func() (runnerio.SetupTokenRead, error) {
			ahead := r.clock.Add(2 * credential.DefaultCredentialReadHold)
			if err := r.appendGeneration(readIdentity, id, tokenHash, ahead); err != nil {
				t.Fatal(err)
			}
			return answer()
		}
		token, err := r.reader().Read(ctx, enrollment.ID, 1)
		assertRefused(t, token, err, credential.ErrCredentialReadGenerationChanged)
	})

	t.Run("generation changed during an unheld read", func(t *testing.T) {
		r := newCredentialReadRig(t)
		id := r.enrollClaude(readIdentity, tokenHash)
		enrollment := r.enrollment(id)
		answer := stored(t, tokenHash, tree)
		r.volumes[readVolume] = func() (runnerio.SetupTokenRead, error) {
			if err := r.appendGeneration(readIdentity, id, tokenHash, r.clock); err != nil {
				t.Fatal(err)
			}
			return answer()
		}
		token, err := r.reader().ReadUnheld(ctx, enrollment.ID, 1)
		assertRefused(t, token, err, credential.ErrCredentialReadGenerationChanged)
	})

	t.Run("read hold ended during the read", func(t *testing.T) {
		r := newCredentialReadRig(t)
		enrollment := r.enrollment(r.enrollClaude(readIdentity, tokenHash))
		answer := stored(t, tokenHash, tree)
		r.volumes[readVolume] = func() (runnerio.SetupTokenRead, error) {
			r.clock = r.clock.Add(credential.DefaultCredentialReadHold)
			return answer()
		}
		token, err := r.reader().Read(ctx, enrollment.ID, 1)
		assertRefused(t, token, err, credential.ErrCredentialReadHoldEnded)
	})

	t.Run("store matches neither recorded digest", func(t *testing.T) {
		r := newCredentialReadRig(t)
		enrollment := r.enrollment(r.enrollClaude(readIdentity, probeDigest("recorded")))
		r.volumes[readVolume] = stored(t, tokenHash, tree)
		token, err := r.reader().Read(ctx, enrollment.ID, 1)
		assertRefused(t, token, err, credential.ErrCredentialReadDigestMismatch)
		token, err = r.reader().ReadUnheld(ctx, enrollment.ID, 1)
		assertRefused(t, token, err, credential.ErrCredentialReadDigestMismatch)
		if marks := r.marks(enrollment.ID, 1); len(marks) != 0 {
			t.Errorf("a credential read recorded marks: %+v", marks)
		}
	})

	t.Run("volume read failed", func(t *testing.T) {
		r := newCredentialReadRig(t)
		enrollment := r.enrollment(r.enrollClaude(readIdentity, tokenHash))
		r.volumes[readVolume] = func() (runnerio.SetupTokenRead, error) {
			return runnerio.SetupTokenRead{}, runnerio.ErrCredentialStoreAbsent
		}
		token, err := r.reader().Read(ctx, enrollment.ID, 1)
		assertRefused(t, token, err, runnerio.ErrCredentialStoreAbsent)
		token, err = r.reader().ReadUnheld(ctx, enrollment.ID, 1)
		assertRefused(t, token, err, runnerio.ErrCredentialStoreAbsent)
	})
}

func TestCredentialReaderReadsOnlyUnderTheReadHold(t *testing.T) {
	t.Parallel()
	tokenHash, tree := probeDigest("token bytes"), probeDigest("volume tree")
	ctx := context.Background()
	for name, recorded := range map[string]domain.Digest{"success": tokenHash, "refusal": probeDigest("recorded")} {
		t.Run(name, func(t *testing.T) {
			r := newCredentialReadRig(t)
			enrollment := r.enrollment(r.enrollClaude(readIdentity, recorded))
			acquireMutation := func() error {
				_, err := r.adapters.Leaser.Acquire(ctx, readIdentity, "mutator", r.clock, r.clock.Add(time.Minute))
				return err
			}
			answer := stored(t, tokenHash, tree)
			r.volumes[readVolume] = func() (runnerio.SetupTokenRead, error) {
				var held *store.ReadHeldError
				if err := acquireMutation(); !errors.As(err, &held) {
					t.Errorf("a mutation started during the read: %v", err)
				}
				if lease, err := r.adapters.Leaser.Get(ctx, readIdentity); err != nil || lease.HeldAt(r.clock) {
					t.Errorf("mutation lease during the read = %+v, %v; want none live", lease, err)
				}
				return answer()
			}
			_, _ = r.reader().Read(ctx, enrollment.ID, 1)
			if len(r.read) != 1 {
				t.Fatalf("volumes read = %v, want exactly one", r.read)
			}
			if err := acquireMutation(); err != nil {
				t.Errorf("a mutation cannot start after the read, so the hold was not released: %v", err)
			}
		})
	}
}

func TestCredentialReaderUnheldTakesNoHold(t *testing.T) {
	t.Parallel()
	r := newCredentialReadRig(t)
	tokenHash := probeDigest("token bytes")
	enrollment := r.enrollment(r.enrollClaude(readIdentity, tokenHash))
	ctx := context.Background()
	answer := stored(t, tokenHash, probeDigest("volume tree"))
	r.volumes[readVolume] = func() (runnerio.SetupTokenRead, error) {
		if _, err := r.adapters.Leaser.Acquire(ctx, readIdentity, "mutator", r.clock, r.clock.Add(time.Minute)); err != nil {
			t.Errorf("an unheld read blocked a mutation, so it took a hold: %v", err)
		}
		return answer()
	}
	if _, err := r.reader().ReadUnheld(ctx, enrollment.ID, 1); err != nil {
		t.Errorf("unheld read = %v", err)
	}
}

func TestCredentialReaderCancelsAReadThatOutlivesTheHold(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newCredentialReadRig(t)
		enrollment := r.enrollment(r.enrollClaude(readIdentity, probeDigest("token bytes")))
		reader := r.reader()
		reader.HoldDuration = 30 * time.Second
		start := time.Now()
		reader.Now = func() time.Time { return r.clock.Add(time.Since(start)) }
		reader.ReadSetupToken = func(ctx context.Context, _ string) (runnerio.SetupTokenRead, error) {
			<-ctx.Done()
			return runnerio.SetupTokenRead{}, ctx.Err()
		}
		token, err := reader.Read(context.Background(), enrollment.ID, 1)
		assertRefused(t, token, err, context.DeadlineExceeded)
		if waited := time.Since(start); waited != 30*time.Second {
			t.Errorf("the read ran %s, want it cancelled at the 30s hold window", waited)
		}
	})
}

func TestCredentialReaderRequiresItsDependencies(t *testing.T) {
	t.Parallel()
	r := newCredentialReadRig(t)
	enrollment := r.enrollment(r.enrollClaude(readIdentity, probeDigest("token bytes")))
	r.volumes[readVolume] = stored(t, probeDigest("token bytes"), "")
	ctx := context.Background()
	for name, mutate := range map[string]func(*credential.CredentialReader){
		"store":         func(c *credential.CredentialReader) { c.Store = nil },
		"volume reader": func(c *credential.CredentialReader) { c.ReadSetupToken = nil },
		"clock":         func(c *credential.CredentialReader) { c.Now = nil },
		"negative hold": func(c *credential.CredentialReader) { c.HoldDuration = -time.Second },
	} {
		reader := r.reader()
		mutate(&reader)
		if _, err := reader.Read(ctx, enrollment.ID, 1); err == nil {
			t.Errorf("a reader with no usable %s read a credential", name)
		}
		if _, err := reader.ReadUnheld(ctx, enrollment.ID, 1); (err == nil) != (name == "clock" || name == "negative hold") {
			t.Errorf("an unheld reader with no usable %s = %v", name, err)
		}
	}
}

func TestCredentialReaderRefusesAClaudeCodeEnrollmentThatIsNotSetupToken(t *testing.T) {
	t.Parallel()
	r := newCredentialReadRig(t)
	identity, bootstrap := claudeEnrollmentFixture(readIdentity, "acct-claude-main")
	identity.Interim.AuthStoreVolume = readVolume
	bootstrap.Enrollment.AuthMethod = domain.AuthMethodOAuth
	bootstrap.Binding.AuthStoreVolume = readVolume
	expiry := enrollmentTestAt.Add(24 * time.Hour)
	r.bootstrap(identity, bootstrap, &expiry)
	ctx := context.Background()
	token, err := r.reader().Read(ctx, bootstrap.Enrollment.ID, 1)
	assertRefused(t, token, err, credential.ErrCredentialReadUnsupported)
	token, err = r.reader().ReadUnheld(ctx, bootstrap.Enrollment.ID, 1)
	assertRefused(t, token, err, credential.ErrCredentialReadUnsupported)
	if len(r.read) != 0 {
		t.Errorf("volumes read = %v, want none", r.read)
	}
}

func TestCredentialReaderReleasesItsHoldWhenTheCallerCancels(t *testing.T) {
	t.Parallel()
	r := newCredentialReadRig(t)
	tokenHash := probeDigest("token bytes")
	enrollment := r.enrollment(r.enrollClaude(readIdentity, tokenHash))
	ctx, cancel := context.WithCancel(context.Background())
	answer := stored(t, tokenHash, probeDigest("volume tree"))
	r.volumes[readVolume] = func() (runnerio.SetupTokenRead, error) {
		cancel()
		return answer()
	}
	if token, err := r.reader().Read(ctx, enrollment.ID, 1); err == nil || len(token.Reveal()) != 0 {
		t.Fatalf("a read whose caller cancelled = %v with a token", err)
	}
	if _, err := r.adapters.Leaser.Acquire(
		context.Background(), readIdentity, "mutator", r.clock, r.clock.Add(time.Minute),
	); err != nil {
		t.Errorf("a cancelled read kept its hold: %v", err)
	}
}

func TestCredentialReaderRefusalIsItsFixedSentence(t *testing.T) {
	t.Parallel()
	tokenHash := probeDigest("token bytes")
	for name, tc := range map[string]struct {
		during func(*credentialReadRig, domain.ClientEnrollmentID)
		want   error
	}{
		"hold ended": {
			during: func(r *credentialReadRig, _ domain.ClientEnrollmentID) {
				r.clock = r.clock.Add(credential.DefaultCredentialReadHold)
			},
			want: credential.ErrCredentialReadHoldEnded,
		},
		"generation changed": {
			during: func(r *credentialReadRig, id domain.ClientEnrollmentID) {
				ahead := r.clock.Add(2 * credential.DefaultCredentialReadHold)
				if err := r.appendGeneration(readIdentity, id, tokenHash, ahead); err != nil {
					t.Fatal(err)
				}
			},
			want: credential.ErrCredentialReadGenerationChanged,
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := newCredentialReadRig(t)
			id := r.enrollClaude(readIdentity, tokenHash)
			answer := stored(t, tokenHash, probeDigest("volume tree"))
			r.volumes[readVolume] = func() (runnerio.SetupTokenRead, error) {
				tc.during(r, id)
				return answer()
			}
			_, err := r.reader().Read(context.Background(), id, 1)
			if err == nil || err.Error() != tc.want.Error() {
				t.Errorf("refusal = %v, want exactly %q", err, tc.want)
			}
		})
	}
}

func TestCredentialReadsOnOneIdentityEachTakeTheirOwnHold(t *testing.T) {
	t.Parallel()
	r := newCredentialReadRig(t)
	tokenHash := probeDigest("token bytes")
	enrollment := r.enrollment(r.enrollClaude(readIdentity, tokenHash))
	ctx := context.Background()
	answer := stored(t, tokenHash, probeDigest("volume tree"))
	nested := false
	r.volumes[readVolume] = func() (runnerio.SetupTokenRead, error) {
		if !nested {
			nested = true
			if token, err := r.reader().Read(ctx, enrollment.ID, 1); err != nil || string(token.Reveal()) != readSentinelToken {
				t.Errorf("a read beside another = %v, want its token", err)
			}
		}
		return answer()
	}
	if token, err := r.reader().Read(ctx, enrollment.ID, 1); err != nil || string(token.Reveal()) != readSentinelToken {
		t.Errorf("a read whose neighbour finished first = %v, want its token", err)
	}
}

func TestCredentialReaderUsesHostStoreAndCopiesForward(t *testing.T) {
	t.Parallel()
	tokenDigest := domain.Digest(contentaddr.Sum([]byte(readSentinelToken)))
	treeDigest := probeDigest("volume tree")
	for name, recorded := range map[string]domain.Digest{"auth add": tokenDigest, "auth adopt": treeDigest} {
		t.Run(name, func(t *testing.T) {
			r := newCredentialReadRig(t)
			id := r.enrollClaude(readIdentity, recorded)
			r.volumes[readVolume] = stored(t, tokenDigest, treeDigest)
			hostTokens, err := claudetoken.Open(filepath.Join(t.TempDir(), "claude-tokens"))
			if err != nil {
				t.Fatal(err)
			}
			var logs bytes.Buffer
			reader := r.reader()
			reader.HostTokens = hostTokens
			reader.Logger = slog.New(slog.NewTextHandler(&logs, nil))

			token, err := reader.Read(context.Background(), id, 1)
			if err != nil || string(token.Reveal()) != readSentinelToken {
				t.Fatalf("first read = %v, want the stored token", err)
			}
			if len(r.read) != 1 {
				t.Fatalf("volumes read after copy-forward = %v, want 1", r.read)
			}
			if !strings.Contains(logs.String(), "claude token read from the credential volume") ||
				!strings.Contains(logs.String(), "reason=absent") ||
				!strings.Contains(logs.String(), "claude token copied to the host store") {
				t.Errorf("logs = %s, want fallback and copy-forward entries", logs.String())
			}
			if strings.Contains(logs.String(), readSentinelToken) {
				t.Error("logs leaked token bytes")
			}

			for how, read := range map[string]func(context.Context, domain.ClientEnrollmentID, int) (runnerio.SetupToken, error){
				"held": reader.Read, "unheld": reader.ReadUnheld,
			} {
				token, err := read(context.Background(), id, 1)
				if err != nil || string(token.Reveal()) != readSentinelToken {
					t.Errorf("host %s read = %v, want the copied token", how, err)
				}
			}
			if len(r.read) != 1 {
				t.Errorf("volumes read after host reads = %v, want still 1", r.read)
			}
		})
	}
}

func TestCredentialReaderReplacesStaleAndDamagedHostEntries(t *testing.T) {
	t.Parallel()
	tokenDigest := domain.Digest(contentaddr.Sum([]byte(readSentinelToken)))
	treeDigest := probeDigest("volume tree")
	staleToken := "sk-ant-" + "oat-STALE-SENTINEL-0123456789abcdefghijklmnopqrstuv"

	for _, tc := range []struct {
		name       string
		prepare    func(t *testing.T, dir string, hostTokens *claudetoken.Store)
		wantReason string
	}{
		{
			name: "not matching",
			prepare: func(t *testing.T, _ string, hostTokens *claudetoken.Store) {
				if err := hostTokens.Write(readVolume, []byte(staleToken), []domain.Digest{probeDigest("old tree")}); err != nil {
					t.Fatal(err)
				}
			},
			wantReason: "reason=not_matching",
		},
		{
			name: "damaged",
			prepare: func(t *testing.T, dir string, hostTokens *claudetoken.Store) {
				if err := hostTokens.Write(readVolume, []byte(readSentinelToken), []domain.Digest{treeDigest}); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, readVolume+".token"), []byte(staleToken), 0o600); err != nil {
					t.Fatal(err)
				}
			},
			wantReason: "reason=damaged",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newCredentialReadRig(t)
			id := r.enrollClaude(readIdentity, tokenDigest)
			r.volumes[readVolume] = stored(t, tokenDigest, treeDigest)
			dir := filepath.Join(t.TempDir(), "claude-tokens")
			hostTokens, err := claudetoken.Open(dir)
			if err != nil {
				t.Fatal(err)
			}
			tc.prepare(t, dir, hostTokens)

			var logs bytes.Buffer
			reader := r.reader()
			reader.HostTokens = hostTokens
			reader.Logger = slog.New(slog.NewTextHandler(&logs, nil))

			token, err := reader.Read(context.Background(), id, 1)
			if err != nil || string(token.Reveal()) != readSentinelToken {
				t.Fatalf("fallback read = %v, want volume token", err)
			}
			if len(r.read) != 1 {
				t.Fatalf("volumes read = %v, want 1", r.read)
			}
			if !strings.Contains(logs.String(), tc.wantReason) {
				t.Errorf("logs = %s, want %s", logs.String(), tc.wantReason)
			}
			if strings.Contains(logs.String(), readSentinelToken) || strings.Contains(logs.String(), staleToken) {
				t.Error("logs leaked token bytes")
			}

			token, err = reader.Read(context.Background(), id, 1)
			if err != nil || string(token.Reveal()) != readSentinelToken {
				t.Fatalf("read after heal = %v, want healed host token", err)
			}
			if len(r.read) != 1 {
				t.Errorf("volumes read after heal = %v, want still 1", r.read)
			}
		})
	}
}

func TestCredentialReaderCopiesForwardOnlyAVerifiedVolumeRead(t *testing.T) {
	t.Parallel()
	r := newCredentialReadRig(t)
	tokenDigest := domain.Digest(contentaddr.Sum([]byte(readSentinelToken)))
	id := r.enrollClaude(readIdentity, probeDigest("different recorded digest"))
	r.volumes[readVolume] = stored(t, tokenDigest, probeDigest("volume tree"))
	hostTokens, err := claudetoken.Open(filepath.Join(t.TempDir(), "claude-tokens"))
	if err != nil {
		t.Fatal(err)
	}
	reader := r.reader()
	reader.HostTokens = hostTokens

	token, err := reader.Read(context.Background(), id, 1)
	assertRefused(t, token, err, credential.ErrCredentialReadDigestMismatch)
	if _, err := hostTokens.Read(readVolume); !errors.Is(err, claudetoken.ErrAbsent) {
		t.Errorf("host store after failed digest check = %v, want ErrAbsent", err)
	}
}

func TestCredentialReaderReturnsTokenWhenHostWriteFails(t *testing.T) {
	t.Parallel()
	r := newCredentialReadRig(t)
	tokenDigest := domain.Digest(contentaddr.Sum([]byte(readSentinelToken)))
	id := r.enrollClaude(readIdentity, tokenDigest)
	r.volumes[readVolume] = stored(t, tokenDigest, probeDigest("volume tree"))
	hostTokens, err := claudetoken.OpenReadOnly(filepath.Join(t.TempDir(), "claude-tokens"))
	if err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	reader := r.reader()
	reader.HostTokens = hostTokens
	reader.Logger = slog.New(slog.NewTextHandler(&logs, nil))

	token, err := reader.Read(context.Background(), id, 1)
	if err != nil || string(token.Reveal()) != readSentinelToken {
		t.Fatalf("read when host write fails = %v, want verified volume token", err)
	}
	if !strings.Contains(logs.String(), "claude token not copied to the host store") {
		t.Errorf("logs = %s, want copy failure warning", logs.String())
	}
	if strings.Contains(logs.String(), readSentinelToken) {
		t.Error("logs leaked token bytes")
	}
}
