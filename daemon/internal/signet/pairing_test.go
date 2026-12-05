package signet_test

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

// pairingCodeAlphabet mirrors the service's Crockford base32 alphabet; the
// duplication is deliberate, pinning the displayed-code contract from
// outside the package.
const pairingCodeAlphabet = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"

// TestMintPairingCodeDisplaysPlaintextPersistsDigest: the mint returns the
// one-time plaintext for the daemon host to display and persists only the
// keyed digest; minting is daemon-internal bookkeeping, so it must not bump
// the server revision (no client cache invalidates because a code exists).
func TestMintPairingCodeDisplaysPlaintextPersistsDigest(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFixture(t)
	before := f.revision(t)

	plaintext, code, err := f.service.MintPairingCode(ctx)
	if err != nil {
		t.Fatalf("MintPairingCode: %v", err)
	}
	if len(plaintext) != 8 {
		t.Errorf("plaintext length = %d, want 8", len(plaintext))
	}
	for _, c := range plaintext {
		if !strings.ContainsRune(pairingCodeAlphabet, c) {
			t.Errorf("plaintext %q contains %q outside the unambiguous alphabet", plaintext, c)
		}
	}
	if !strings.HasPrefix(string(code.CodeHash), "sha256:") || strings.Contains(string(code.CodeHash), plaintext) {
		t.Errorf("code hash %q must be a digest carrying no plaintext", code.CodeHash)
	}
	if got := code.ExpiresAt.Sub(code.CreatedAt); got != 10*time.Minute {
		t.Errorf("code TTL = %v, want 10m", got)
	}
	var stored domain.PairingCode
	if err := f.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		stored, err = tx.GetPairingCode(ctx, code.CodeHash)
		return err
	}); err != nil {
		t.Fatalf("GetPairingCode: %v", err)
	}
	if stored.ConsumedAt != nil || stored.DeviceID != nil {
		t.Errorf("minted code is already consumed: %+v", stored)
	}
	if after := f.revision(t); after != before {
		t.Errorf("minting moved the server revision %d -> %d", before, after)
	}
}

// TestPairGrantsDeviceAndOneTimeToken: a successful redemption creates the
// active device, returns the token in its documented format, and stores only
// the token's digest as the verifier; the grant's snapshot carries the
// pairing transaction's own store-stamped metadata.
func TestPairGrantsDeviceAndOneTimeToken(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFixture(t)
	plaintext, _, err := f.service.MintPairingCode(ctx)
	if err != nil {
		t.Fatalf("MintPairingCode: %v", err)
	}

	grant, err := f.service.Pair(ctx, plaintext, "Ben's iPad")
	if err != nil {
		t.Fatalf("Pair: %v", err)
	}
	parts := strings.Split(grant.DeviceToken, ".")
	if len(parts) != 3 || parts[0] != "fsd1" {
		t.Fatalf("token %q, want fsd1.<device_id_b64>.<secret>", grant.DeviceToken)
	}
	rawID, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		t.Fatalf("token device_id segment: %v", err)
	}
	device := grant.Device.Device
	if domain.DeviceID(rawID) != device.ID {
		t.Errorf("token embeds device %q, grant names %q", rawID, device.ID)
	}
	if device.Status != domain.DeviceActive || device.DisplayName != "Ben's iPad" || device.RevokedAt != nil {
		t.Errorf("granted device = %+v, want an active device with the requested label", device)
	}
	if grant.Device.EntityVersion != 1 {
		t.Errorf("granted entity_version = %d, want 1", grant.Device.EntityVersion)
	}
	if grant.Device.AsOfRevision != f.revision(t) {
		t.Errorf("granted as_of_revision = %d, want the pairing transaction's revision %d",
			grant.Device.AsOfRevision, f.revision(t))
	}
	if grant.NtfySubscription.ServerURL != "https://ntfy.example" ||
		!strings.HasPrefix(grant.NtfySubscription.Topic, "fs-") {
		t.Errorf("granted ntfy subscription = %+v, want the configured server and a private topic",
			grant.NtfySubscription)
	}

	// The daemon stores the token's sha256 digest, never the token: the
	// verifier row must be a digest and must not contain either plaintext.
	var credential domain.DeviceCredential
	if err := f.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		credential, err = tx.GetDeviceCredential(ctx, device.ID)
		return err
	}); err != nil {
		t.Fatalf("GetDeviceCredential: %v", err)
	}
	if credential.Kind != domain.CredentialHash {
		t.Errorf("credential kind = %q, want %q", credential.Kind, domain.CredentialHash)
	}
	if !strings.HasPrefix(credential.Credential, "sha256:") ||
		strings.Contains(credential.Credential, parts[2]) {
		t.Errorf("stored credential %q must be a digest carrying no token material", credential.Credential)
	}
}

// TestPairGrantTopicsArePrivatePerDevice pins issue #131's non-enumerability
// boundary: each code holder receives only its new device's distinct topic,
// and the synchronized Device snapshot does not grow a topic field.
func TestPairGrantTopicsArePrivatePerDevice(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFixture(t)
	grants := make([]signet.PairingGrant, 0, 2)
	for _, name := range []string{"First", "Second"} {
		code, _, err := f.service.MintPairingCode(ctx)
		if err != nil {
			t.Fatalf("MintPairingCode: %v", err)
		}
		grant, err := f.service.Pair(ctx, code, name)
		if err != nil {
			t.Fatalf("Pair(%s): %v", name, err)
		}
		grants = append(grants, grant)
	}
	if grants[0].NtfySubscription.Topic == grants[1].NtfySubscription.Topic {
		t.Fatalf("two devices received the same topic %q", grants[0].NtfySubscription.Topic)
	}
	for _, grant := range grants {
		encoded, err := json.Marshal(grant.Device)
		if err != nil {
			t.Fatalf("marshal DeviceSnapshot: %v", err)
		}
		if strings.Contains(string(encoded), grant.NtfySubscription.Topic) {
			t.Errorf("device snapshot exposes private topic: %s", encoded)
		}
	}
}

// TestPairRequiresUsableNtfyBeforeConsumingCode ensures the code remains
// redeemable when notification composition is absent: a failed grant must
// not create a device or burn the caller's one-time authenticator.
func TestPairRequiresUsableNtfyBeforeConsumingCode(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFixture(t)
	code, _, err := f.service.MintPairingCode(ctx)
	if err != nil {
		t.Fatalf("MintPairingCode: %v", err)
	}
	invalid := map[string]*signet.NtfyConfig{
		"absent channel": nil,
		"URL credentials": {
			BaseURL: "https://publisher-value@ntfy.example", TopicKey: testTopicKey,
		},
		"remote cleartext": {
			BaseURL: "http://ntfy.example", TopicKey: testTopicKey,
		},
		"query base": {
			BaseURL: "https://ntfy.example/base?route=shared", TopicKey: testTopicKey,
		},
		"fragment base": {
			BaseURL: "https://ntfy.example/base#shared", TopicKey: testTopicKey,
		},
		"out-of-range base port": {
			BaseURL: "https://ntfy.example:99999", TopicKey: testTopicKey,
		},
		"weak topic key": {
			BaseURL: "https://ntfy.example", TopicKey: []byte("weak"),
		},
	}
	for name, cfg := range invalid {
		t.Run(name, func(t *testing.T) {
			options := []signet.Option{
				signet.WithPairingKey(testPairingKey),
				signet.WithClock(func() time.Time { return *f.now }),
			}
			if cfg != nil {
				options = append(options, signet.WithNtfy(*cfg))
			}
			if _, err := signet.NewService(f.store, options...).Pair(ctx, code, name); err == nil {
				t.Fatalf("Pair with %s succeeded", name)
			} else if strings.Contains(err.Error(), "publisher-value") {
				t.Fatalf("Pair with %s leaked URL credential material: %v", name, err)
			}
		})
	}
	if _, err := f.service.Pair(ctx, code, "Configured retry"); err != nil {
		t.Fatalf("Pair after configuration failure consumed the code: %v", err)
	}
}

// TestPairRejectsExpiredConsumedUnknownCodes is §5.14 test 13 plus the
// unknown-code case: none of the three may create a device, none may move
// the server revision, and all three surface as the same undifferentiated
// rejection.
func TestPairRejectsExpiredConsumedUnknownCodes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFixture(t)

	expiredCode, _, err := f.service.MintPairingCode(ctx)
	if err != nil {
		t.Fatalf("mint expired-case code: %v", err)
	}
	*f.now = f.now.Add(10 * time.Minute) // exactly the TTL boundary: already expired

	consumedCode, _, err := f.service.MintPairingCode(ctx)
	if err != nil {
		t.Fatalf("mint consumed-case code: %v", err)
	}
	if _, err := f.service.Pair(ctx, consumedCode, "First device"); err != nil {
		t.Fatalf("consume code: %v", err)
	}

	before := f.revision(t)
	for name, code := range map[string]string{
		"expired":  expiredCode,
		"consumed": consumedCode,
		"unknown":  "AAAAAAAA",
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := f.service.Pair(ctx, code, "Intruder"); !errors.Is(err, signet.ErrPairingRejected) {
				t.Fatalf("Pair error = %v, want ErrPairingRejected", err)
			}
		})
	}
	if after := f.revision(t); after != before {
		t.Errorf("rejected pairings moved the server revision %d -> %d", before, after)
	}
}

// TestPreviewPairingReturnsFactsWithoutConsuming: a live code previews to
// the four facts the pairing screen shows, the preview neither consumes the
// code nor moves the server revision, and the same code then pairs, its
// grant carrying the same facts.
func TestPreviewPairingReturnsFactsWithoutConsuming(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFixture(t)
	plaintext, code, err := f.service.MintPairingCode(ctx)
	if err != nil {
		t.Fatalf("MintPairingCode: %v", err)
	}
	before := f.revision(t)

	facts, err := f.service.PreviewPairing(ctx, plaintext)
	if err != nil {
		t.Fatalf("PreviewPairing: %v", err)
	}
	want := signet.PairingFacts{
		HostDisplayName: "fixture-host.local",
		CodeExpiresAt:   code.ExpiresAt.UTC(),
		ConnectionMode:  domain.ConnectionLoopback,
		GrantedScope:    domain.DeviceScopeOperator,
	}
	if facts != want {
		t.Errorf("facts = %+v, want %+v", facts, want)
	}
	if again, err := f.service.PreviewPairing(ctx, strings.ToLower(plaintext)); err != nil || again != want {
		t.Errorf("second (hand-typed) preview = %+v, %v; want the same facts", again, err)
	}
	if after := f.revision(t); after != before {
		t.Errorf("preview moved the server revision %d -> %d", before, after)
	}

	grant, err := f.service.Pair(ctx, plaintext, "Previewed device")
	if err != nil {
		t.Fatalf("Pair after preview: %v", err)
	}
	if grant.Facts != want {
		t.Errorf("grant facts = %+v, want the previewed %+v", grant.Facts, want)
	}
}

// TestPreviewPairingRejectsExpiredConsumedUnknownCodes is
// TestPairRejectsExpiredConsumedUnknownCodes's preview twin: the same three
// codes surface as the same undifferentiated rejection, and no preview moves
// the server revision.
func TestPreviewPairingRejectsExpiredConsumedUnknownCodes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFixture(t)

	expiredCode, _, err := f.service.MintPairingCode(ctx)
	if err != nil {
		t.Fatalf("mint expired-case code: %v", err)
	}
	*f.now = f.now.Add(10 * time.Minute) // exactly the TTL boundary: already expired

	consumedCode, _, err := f.service.MintPairingCode(ctx)
	if err != nil {
		t.Fatalf("mint consumed-case code: %v", err)
	}
	if _, err := f.service.Pair(ctx, consumedCode, "First device"); err != nil {
		t.Fatalf("consume code: %v", err)
	}

	before := f.revision(t)
	for name, code := range map[string]string{
		"expired":  expiredCode,
		"consumed": consumedCode,
		"unknown":  "AAAAAAAA",
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := f.service.PreviewPairing(ctx, code); !errors.Is(err, signet.ErrPairingRejected) {
				t.Fatalf("PreviewPairing error = %v, want ErrPairingRejected", err)
			}
		})
	}
	if after := f.revision(t); after != before {
		t.Errorf("rejected previews moved the server revision %d -> %d", before, after)
	}
}

// TestPairingFailsClosedWithoutHostFacts: a composition that never supplied
// WithHostFacts must not hand out an empty host name; preview and redemption
// both refuse, and the refusal is a configuration error, not a code
// rejection, so nothing is consumed.
func TestPairingFailsClosedWithoutHostFacts(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFixture(t)
	plaintext, _, err := f.service.MintPairingCode(ctx)
	if err != nil {
		t.Fatalf("MintPairingCode: %v", err)
	}
	unconfigured := signet.NewService(f.store,
		signet.WithPairingKey(testPairingKey),
		signet.WithClock(func() time.Time { return *f.now }),
		signet.WithNtfy(signet.NtfyConfig{
			BaseURL: "https://ntfy.example", TopicKey: testTopicKey,
		}),
	)
	if _, err := unconfigured.PreviewPairing(ctx, plaintext); err == nil || errors.Is(err, signet.ErrPairingRejected) {
		t.Fatalf("PreviewPairing without host facts = %v, want a configuration error", err)
	}
	if _, err := unconfigured.Pair(ctx, plaintext, "Unconfigured"); err == nil || errors.Is(err, signet.ErrPairingRejected) {
		t.Fatalf("Pair without host facts = %v, want a configuration error", err)
	}
	if _, err := f.service.Pair(ctx, plaintext, "Configured"); err != nil {
		t.Fatalf("the refused pairing consumed the code: %v", err)
	}
}

// TestPairSingleDevicePerCode is §5.14 test 14's redemption-policy half: one
// code yields exactly one device, the second attempt failing with the same
// undifferentiated rejection and no state change. The racing-writers half
// (two concurrent consumes, one winner) is pinned at the store layer by
// TestConsumePairingCodeSingleWinner; SQLite serializes writers, so the
// sequential second attempt exercises the same conditional-update path a
// raced loser hits.
func TestPairSingleDevicePerCode(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFixture(t)
	plaintext, code, err := f.service.MintPairingCode(ctx)
	if err != nil {
		t.Fatalf("MintPairingCode: %v", err)
	}

	winner, err := f.service.Pair(ctx, plaintext, "Winner")
	if err != nil {
		t.Fatalf("first Pair: %v", err)
	}
	after := f.revision(t)
	if _, err := f.service.Pair(ctx, plaintext, "Loser"); !errors.Is(err, signet.ErrPairingRejected) {
		t.Fatalf("second Pair error = %v, want ErrPairingRejected", err)
	}
	if got := f.revision(t); got != after {
		t.Errorf("losing attempt moved the server revision %d -> %d", after, got)
	}
	var stored domain.PairingCode
	if err := f.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		stored, err = tx.GetPairingCode(ctx, code.CodeHash)
		return err
	}); err != nil {
		t.Fatalf("GetPairingCode: %v", err)
	}
	if stored.DeviceID == nil || *stored.DeviceID != winner.Device.Device.ID {
		t.Errorf("code consumption records %v, want the winner %q", stored.DeviceID, winner.Device.Device.ID)
	}
}

// TestPairNormalizesTypedCodes: the code is hand-typed off the daemon host,
// so Crockford base32's decoding tolerance applies: lowercase, the aliased
// glyphs the minted alphabet excludes (O for 0, I and L for 1), and grouping
// separators all redeem the same code.
func TestPairNormalizesTypedCodes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFixture(t)

	variant := func(canonical string) string {
		typed := strings.ToLower(canonical)
		typed = strings.ReplaceAll(typed, "0", "O")
		typed = strings.ReplaceAll(typed, "1", "l")
		return typed[:4] + "-" + typed[4:]
	}
	for i := 0; ; i++ {
		plaintext, _, err := f.service.MintPairingCode(ctx)
		if err != nil {
			t.Fatalf("MintPairingCode: %v", err)
		}
		typed := variant(plaintext)
		if _, err := f.service.Pair(ctx, typed, "Typed by hand"); err != nil {
			t.Fatalf("Pair(%q) for minted %q: %v", typed, plaintext, err)
		}
		// Keep drawing until a code exercised at least one aliased glyph, so
		// the run cannot pass on case-folding alone; 0/1 appear in ~2/5 of
		// 8-char draws, making the retry bound generous.
		if strings.ContainsAny(plaintext, "01") {
			break
		}
		if i > 100 {
			t.Fatal("no minted code contained an aliased glyph after 100 draws")
		}
	}
}

// TestPairClampsBackwardsClock: a clock rewound past the mint must not turn
// a valid, unexpired code into a rejected redemption (the domain validator
// pins consumed_at >= created_at); the redemption instant clamps to the
// code's created_at, the same rule Revoke applies to revoked_at.
func TestPairClampsBackwardsClock(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFixture(t)
	plaintext, code, err := f.service.MintPairingCode(ctx)
	if err != nil {
		t.Fatalf("MintPairingCode: %v", err)
	}
	*f.now = code.CreatedAt.Add(-time.Hour)

	grant, err := f.service.Pair(ctx, plaintext, "Paired under skew")
	if err != nil {
		t.Fatalf("Pair under a backwards clock: %v", err)
	}
	if !grant.Device.Device.PairedAt.Equal(code.CreatedAt) {
		t.Errorf("paired_at = %v, want clamped to the code's created_at %v",
			grant.Device.Device.PairedAt, code.CreatedAt)
	}
	var stored domain.PairingCode
	if err := f.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		stored, err = tx.GetPairingCode(ctx, code.CodeHash)
		return err
	}); err != nil {
		t.Fatalf("GetPairingCode: %v", err)
	}
	if stored.ConsumedAt == nil || !stored.ConsumedAt.Equal(code.CreatedAt) {
		t.Errorf("consumed_at = %v, want clamped to created_at %v", stored.ConsumedAt, code.CreatedAt)
	}
}

// TestPairRejectsEmptyDisplayNameBeforeConsuming: a structurally invalid
// request must fail before the code is spent, so the client can retry with a
// fixed label.
func TestPairRejectsEmptyDisplayNameBeforeConsuming(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFixture(t)
	plaintext, _, err := f.service.MintPairingCode(ctx)
	if err != nil {
		t.Fatalf("MintPairingCode: %v", err)
	}

	if _, err := f.service.Pair(ctx, plaintext, ""); !errors.Is(err, domain.ErrEmptyField) {
		t.Fatalf("Pair error = %v, want ErrEmptyField", err)
	}
	if _, err := f.service.Pair(ctx, plaintext, "Recovered"); err != nil {
		t.Fatalf("Pair after rejected label: %v", err)
	}
}

func TestPairingWithoutAKeyRejectsAsAnUnknownCode(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFixture(t)
	const plaintext = "ABCDEFGH"
	unkeyedHash := hmac.New(sha256.New, nil)
	unkeyedHash.Write([]byte(plaintext))
	if err := f.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		return tx.MintPairingCode(ctx, domain.PairingCode{
			CodeHash:  domain.Digest(contentaddr.Format(unkeyedHash.Sum(nil))),
			CreatedAt: *f.now, ExpiresAt: f.now.Add(10 * time.Minute),
		})
	}); err != nil {
		t.Fatalf("seed a code under the empty key: %v", err)
	}
	keyless := signet.NewService(f.store,
		signet.WithHostFacts(testHostFacts),
		signet.WithClock(func() time.Time { return *f.now }),
		signet.WithNtfy(signet.NtfyConfig{BaseURL: "https://ntfy.example", TopicKey: testTopicKey}),
	)
	if _, _, err := keyless.MintPairingCode(ctx); err == nil {
		t.Error("MintPairingCode without a key succeeded")
	}
	if _, err := keyless.PreviewPairing(ctx, plaintext); !errors.Is(err, signet.ErrPairingRejected) {
		t.Errorf("PreviewPairing without a key = %v, want ErrPairingRejected", err)
	}
	if _, err := keyless.Pair(ctx, plaintext, "Keyless"); !errors.Is(err, signet.ErrPairingRejected) {
		t.Errorf("Pair without a key = %v, want ErrPairingRejected", err)
	}
}

func TestPairingCodeHashIsKeyedByThePairingKey(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFixture(t)
	plaintext, code, err := f.service.MintPairingCode(ctx)
	if err != nil {
		t.Fatalf("MintPairingCode: %v", err)
	}
	plain := sha256.Sum256([]byte(plaintext))
	if code.CodeHash == domain.Digest(contentaddr.Format(plain[:])) {
		t.Errorf("code hash %q is the unkeyed sha256 of the code", code.CodeHash)
	}
	otherKey := signet.NewService(f.store,
		signet.WithPairingKey([]byte("a-different-pairing-key")),
		signet.WithHostFacts(testHostFacts),
		signet.WithClock(func() time.Time { return *f.now }),
		signet.WithNtfy(signet.NtfyConfig{BaseURL: "https://ntfy.example", TopicKey: testTopicKey}),
	)
	if _, err := otherKey.Pair(ctx, plaintext, "Other key"); !errors.Is(err, signet.ErrPairingRejected) {
		t.Fatalf("Pair under another key = %v, want ErrPairingRejected", err)
	}
	if _, err := f.service.Pair(ctx, plaintext, "Minting key"); err != nil {
		t.Fatalf("Pair under the minting key: %v", err)
	}
}

func TestPairIssuesA256BitSecretAndStoresTheWholeTokenDigest(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFixture(t)
	plaintext, _, err := f.service.MintPairingCode(ctx)
	if err != nil {
		t.Fatalf("MintPairingCode: %v", err)
	}
	grant, err := f.service.Pair(ctx, plaintext, "Digest check")
	if err != nil {
		t.Fatalf("Pair: %v", err)
	}
	parts := strings.Split(grant.DeviceToken, ".")
	if len(parts) != 3 {
		t.Fatalf("token %q has %d segments, want 3", grant.DeviceToken, len(parts))
	}
	secret, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil || len(secret) != 32 {
		t.Errorf("token secret decodes to %d bytes (err %v), want 32 unpadded base64url bytes", len(secret), err)
	}
	var credential domain.DeviceCredential
	if err := f.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		credential, err = tx.GetDeviceCredential(ctx, grant.Device.Device.ID)
		return err
	}); err != nil {
		t.Fatalf("GetDeviceCredential: %v", err)
	}
	whole := sha256.Sum256([]byte(grant.DeviceToken))
	if want := contentaddr.Format(whole[:]); credential.Credential != want {
		t.Errorf("stored credential = %q, want the sha256 of the whole token %q", credential.Credential, want)
	}
}
