package credential

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/claudetoken"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

const DefaultIntegrityProbeHold = 2 * time.Minute

type IntegritySkipReason string

const (
	IntegritySkipMutationLeaseLive   IntegritySkipReason = "mutation_lease_live"
	IntegritySkipReadHoldUnavailable IntegritySkipReason = "read_hold_unavailable"
	IntegritySkipStoreAbsent         IntegritySkipReason = "store_absent"
	IntegritySkipObservationFailed   IntegritySkipReason = "observation_failed"
	IntegritySkipObservationUnstable IntegritySkipReason = "observation_unstable"
	IntegritySkipReadHoldEnded       IntegritySkipReason = "read_hold_ended"
	IntegritySkipGenerationChanged   IntegritySkipReason = "generation_changed"
	IntegritySkipSignInCheckOff      IntegritySkipReason = "sign_in_check_off"
	IntegritySkipOtherHost           IntegritySkipReason = "other_host"
)

var AllIntegritySkipReasons = []IntegritySkipReason{
	IntegritySkipMutationLeaseLive,
	IntegritySkipReadHoldUnavailable,
	IntegritySkipStoreAbsent,
	IntegritySkipObservationFailed,
	IntegritySkipObservationUnstable,
	IntegritySkipReadHoldEnded,
	IntegritySkipGenerationChanged,
	IntegritySkipSignInCheckOff,
	IntegritySkipOtherHost,
}

func (r IntegritySkipReason) valid() bool {
	switch r {
	case IntegritySkipMutationLeaseLive, IntegritySkipReadHoldUnavailable,
		IntegritySkipStoreAbsent, IntegritySkipObservationFailed,
		IntegritySkipObservationUnstable,
		IntegritySkipReadHoldEnded, IntegritySkipGenerationChanged,
		IntegritySkipSignInCheckOff, IntegritySkipOtherHost:
		return true
	default:
		return false
	}
}

type CodexStoreIntegrity struct {
	ContentDigest domain.Digest
	Truncated     bool
}

type AntigravitySignIn string

const (
	AntigravitySignedIn  AntigravitySignIn = "signed_in"
	AntigravitySignedOut AntigravitySignIn = "signed_out"
)

type IntegrityProbeResult struct {
	AuthIdentityID        domain.AuthIdentityID
	EnrollmentID          domain.ClientEnrollmentID
	Ordinal               int
	ExecutionHostID       domain.ExecutionHostID
	Skipped               IntegritySkipReason
	Err                   error
	CorruptionChecked     bool
	CorruptionUnconfirmed bool
	Marks                 []domain.GenerationIntegrityMark
	SignInChecked         bool
	SignedOut             bool
}

type IntegrityProbe struct {
	Store                  *store.Store
	ObserveSetupToken      func(ctx context.Context, volume string) (runnerio.SetupTokenIntegrity, error)
	ObserveCodexStore      func(path string) (CodexStoreIntegrity, error)
	CheckAntigravitySignIn func(ctx context.Context, volume string) (AntigravitySignIn, error)
	HostTokens             *claudetoken.Store
	Now                    func() time.Time
	HoldDuration           time.Duration
}

type storeObservation struct {
	digests   []domain.Digest
	truncated bool
}

type probeTarget struct {
	identity    domain.AuthIdentityID
	enrollments []domain.ClientEnrollment
}

type signInTarget struct {
	enrollment domain.ClientEnrollment
	generation domain.EnrollmentGeneration
}

func (p IntegrityProbe) Run(ctx context.Context) ([]IntegrityProbeResult, error) {
	if p.Store == nil || p.ObserveSetupToken == nil || p.ObserveCodexStore == nil || p.Now == nil {
		return nil, errors.New("credential integrity probe: nil dependency")
	}
	if p.HoldDuration == 0 {
		p.HoldDuration = DefaultIntegrityProbeHold
	}
	if p.HoldDuration < 0 {
		return nil, errors.New("credential integrity probe: negative hold duration")
	}
	targets, signIns, err := p.targets(ctx)
	if err != nil {
		return nil, fmt.Errorf("credential integrity probe: %w", err)
	}
	var results []IntegrityProbeResult
	for _, target := range targets {
		results = append(results, p.probeIdentity(ctx, target)...)
	}
	for _, target := range signIns {
		results = append(results, p.checkSignIn(ctx, target))
	}
	return results, nil
}

func (p IntegrityProbe) targets(ctx context.Context) ([]probeTarget, []signInTarget, error) {
	var (
		targets []probeTarget
		signIns []signInTarget
	)
	err := p.Store.Read(ctx, func(tx *store.ReadTx) error {
		identities, err := tx.ListAuthIdentities(ctx)
		if err != nil {
			return err
		}
		for _, identity := range identities {
			enrollments, err := tx.ListClientEnrollments(ctx, identity.ID)
			if err != nil {
				return err
			}
			target := probeTarget{identity: identity.ID}
			for _, enrollment := range enrollments {
				generations, err := tx.CurrentEnrollmentGenerations(ctx, enrollment.ID)
				if err != nil {
					return err
				}
				if enrollment.AuthMethod.SignsInPerHost() {
					for _, generation := range generations {
						signIns = append(signIns, signInTarget{enrollment: enrollment, generation: generation})
					}
					continue
				}
				if len(generations) != 0 {
					target.enrollments = append(target.enrollments, enrollment)
				}
			}
			if len(target.enrollments) != 0 {
				targets = append(targets, target)
			}
		}
		return nil
	})
	return targets, signIns, err
}

func (p IntegrityProbe) probeIdentity(ctx context.Context, target probeTarget) []IntegrityProbeResult {
	skipAll := func(reason IntegritySkipReason, err error) []IntegrityProbeResult {
		results := make([]IntegrityProbeResult, 0, len(target.enrollments))
		for _, enrollment := range target.enrollments {
			results = append(results, IntegrityProbeResult{
				AuthIdentityID: target.identity, EnrollmentID: enrollment.ID, Skipped: reason, Err: err,
			})
		}
		return results
	}
	holder, err := newIntegrityProbeHolder()
	if err != nil {
		return skipAll(IntegritySkipReadHoldUnavailable, err)
	}
	observeCtx, cancel := context.WithTimeout(ctx, p.HoldDuration)
	defer cancel()
	acquiredAt := p.Now()
	var hold domain.AuthStoreReadHold
	err = p.Store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		var err error
		hold, err = tx.AcquireAuthStoreReadHold(ctx, target.identity, holder, acquiredAt, acquiredAt.Add(p.HoldDuration))
		return err
	})
	if errors.Is(err, store.ErrLeaseHeld) {
		return skipAll(IntegritySkipMutationLeaseLive, err)
	}
	if err != nil {
		return skipAll(IntegritySkipReadHoldUnavailable, err)
	}
	defer p.releaseHold(ctx, hold)

	results := make([]IntegrityProbeResult, 0, len(target.enrollments))
	for _, enrollment := range target.enrollments {
		results = append(results, p.probeEnrollment(observeCtx, enrollment, holder))
	}
	return results
}

func (p IntegrityProbe) releaseHold(ctx context.Context, hold domain.AuthStoreReadHold) {
	releaseCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	_ = p.Store.WriteInternal(releaseCtx, func(tx *store.InternalTx) error {
		return tx.ReleaseAuthStoreReadHold(
			releaseCtx, hold.AuthIdentityID, hold.Holder, hold.AcquiredAt, p.Now())
	})
}

func (p IntegrityProbe) probeEnrollment(
	ctx context.Context, enrollment domain.ClientEnrollment, holder domain.InvocationID,
) IntegrityProbeResult {
	result := IntegrityProbeResult{AuthIdentityID: enrollment.AuthIdentityID, EnrollmentID: enrollment.ID}
	skip := func(reason IntegritySkipReason, err error) IntegrityProbeResult {
		result.Skipped, result.Err = reason, err
		return result
	}
	var generation domain.EnrollmentGeneration
	if err := p.Store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		generation, err = tx.CurrentEnrollmentGeneration(ctx, enrollment.ID)
		return err
	}); err != nil {
		return skip(IntegritySkipObservationFailed, err)
	}
	result.Ordinal = generation.Ordinal

	observe := func() (storeObservation, IntegritySkipReason, error) {
		seen, err := p.observe(ctx, enrollment, generation)
		switch {
		case errors.Is(err, runnerio.ErrCredentialStoreAbsent):
			return seen, IntegritySkipStoreAbsent, err
		case err != nil:
			return seen, IntegritySkipObservationFailed, err
		}
		return seen, "", nil
	}
	seen, reason, err := observe()
	if reason != "" {
		return skip(reason, err)
	}
	findings, corruptionChecked := classifyIntegrity(enrollment, generation, seen)
	corruptionUnconfirmed := false
	if slices.Contains(findings, domain.CredentialIntegrityCorruption) {
		again, reason, err := observe()
		if reason != "" {
			return skip(reason, err)
		}
		if again.truncated != seen.truncated {
			return skip(IntegritySkipObservationUnstable, nil)
		}
		if !slices.Equal(again.digests, seen.digests) {
			findings = slices.DeleteFunc(findings, func(finding domain.CredentialIntegrityFinding) bool {
				return finding == domain.CredentialIntegrityCorruption
			})
			corruptionChecked, corruptionUnconfirmed = false, true
		}
	}

	var marks []domain.GenerationIntegrityMark
	reason, err = p.confirmUnderHold(ctx, enrollment, holder, generation.Ordinal, func(
		tx *store.InternalTx, observedAt time.Time,
	) error {
		marks = nil
		for _, finding := range findings {
			mark, err := tx.RecordGenerationIntegrityMark(ctx, domain.GenerationIntegrityMark{
				EnrollmentID: enrollment.ID, Ordinal: generation.Ordinal,
				Finding: finding, ObservedAt: observedAt,
			})
			if err != nil {
				return err
			}
			marks = append(marks, mark)
		}
		return nil
	})
	if err != nil {
		return skip(IntegritySkipObservationFailed, err)
	}
	if reason != "" {
		return skip(reason, nil)
	}
	result.CorruptionChecked = corruptionChecked
	result.CorruptionUnconfirmed = corruptionUnconfirmed
	result.Marks = marks
	return result
}

func (p IntegrityProbe) confirmUnderHold(
	ctx context.Context, enrollment domain.ClientEnrollment, holder domain.InvocationID, ordinal int,
	record func(tx *store.InternalTx, observedAt time.Time) error,
) (IntegritySkipReason, error) {
	var reason IntegritySkipReason
	err := p.Store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		reason = ""
		observedAt := p.Now().UTC()
		hold, err := tx.GetAuthStoreReadHold(ctx, enrollment.AuthIdentityID, holder)
		if err != nil {
			return err
		}
		if !hold.HeldAt(observedAt) {
			reason = IntegritySkipReadHoldEnded
			return nil
		}
		current, err := tx.CurrentEnrollmentGeneration(ctx, enrollment.ID)
		if err != nil {
			return err
		}
		if current.Ordinal != ordinal {
			reason = IntegritySkipGenerationChanged
			return nil
		}
		return record(tx, observedAt)
	})
	return reason, err
}

func (p IntegrityProbe) checkSignIn(ctx context.Context, target signInTarget) IntegrityProbeResult {
	enrollment, generation := target.enrollment, target.generation
	result := IntegrityProbeResult{
		AuthIdentityID: enrollment.AuthIdentityID, EnrollmentID: enrollment.ID,
		Ordinal: generation.Ordinal, ExecutionHostID: generation.ExecutionHostID,
	}
	skip := func(reason IntegritySkipReason, err error) IntegrityProbeResult {
		result.Skipped, result.Err = reason, err
		return result
	}
	if generation.ExecutionHostID != domain.DaemonHostID {
		return skip(IntegritySkipOtherHost, nil)
	}
	if p.CheckAntigravitySignIn == nil {
		return skip(IntegritySkipSignInCheckOff, nil)
	}
	holder, err := newIntegrityProbeHolder()
	if err != nil {
		return skip(IntegritySkipReadHoldUnavailable, err)
	}
	observeCtx, cancel := context.WithTimeout(ctx, p.HoldDuration)
	defer cancel()
	acquiredAt := p.Now()
	expiresAt := acquiredAt.Add(p.HoldDuration)
	var hold domain.CLIHeldHomeHold
	err = p.Store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		var err error
		hold, err = tx.AcquireCLIHeldHomeHold(
			ctx, enrollment.ID, generation.ExecutionHostID, generation.Ordinal, holder, acquiredAt, &expiresAt)
		return err
	})
	switch {
	case errors.Is(err, store.ErrLeaseHeld):
		return skip(IntegritySkipMutationLeaseLive, err)
	case errors.Is(err, store.ErrStaleWrite):
		return skip(IntegritySkipGenerationChanged, err)
	case err != nil:
		return skip(IntegritySkipReadHoldUnavailable, err)
	}
	defer p.releaseHomeHold(ctx, hold)

	answer, err := p.CheckAntigravitySignIn(observeCtx, generation.AuthStoreVolume)
	if err != nil {
		return skip(IntegritySkipObservationFailed, err)
	}
	signedOut, ok := signedOutOf(answer)
	if !ok {
		return skip(IntegritySkipObservationFailed, fmt.Errorf("sign-in check answered %q", answer))
	}
	reason, err := p.confirmSignIn(observeCtx, hold, signedOut)
	if err != nil {
		return skip(IntegritySkipObservationFailed, err)
	}
	if reason != "" {
		return skip(reason, nil)
	}
	result.SignInChecked, result.SignedOut = true, signedOut
	return result
}

func (p IntegrityProbe) confirmSignIn(
	ctx context.Context, taken domain.CLIHeldHomeHold, signedOut bool,
) (IntegritySkipReason, error) {
	var reason IntegritySkipReason
	err := p.Store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		reason = ""
		observedAt := p.Now().UTC()
		hold, err := tx.GetCLIHeldHomeHold(ctx, taken.EnrollmentID, taken.ExecutionHostID, taken.Holder)
		if err != nil {
			return err
		}
		if !hold.HeldAt(observedAt) {
			reason = IntegritySkipReadHoldEnded
			return nil
		}
		current, err := tx.CurrentEnrollmentGenerationOn(ctx, taken.EnrollmentID, taken.ExecutionHostID)
		if err != nil {
			return err
		}
		if current.Ordinal != taken.Generation {
			reason = IntegritySkipGenerationChanged
			return nil
		}
		if !signedOut {
			return nil
		}
		return tx.RecordSignInLapse(ctx, domain.SignInLapse{
			EnrollmentID: taken.EnrollmentID, Generation: taken.Generation, ObservedAt: observedAt,
		})
	})
	return reason, err
}

func (p IntegrityProbe) releaseHomeHold(ctx context.Context, hold domain.CLIHeldHomeHold) {
	releaseCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	_ = p.Store.WriteInternal(releaseCtx, func(tx *store.InternalTx) error {
		return tx.ReleaseCLIHeldHomeHold(
			releaseCtx, hold.EnrollmentID, hold.ExecutionHostID, hold.Holder, hold.AcquiredAt, p.Now())
	})
}

func signedOutOf(answer AntigravitySignIn) (signedOut, ok bool) {
	switch answer {
	case AntigravitySignedIn:
		return false, true
	case AntigravitySignedOut:
		return true, true
	}
	return false, false
}

func (p IntegrityProbe) observe(
	ctx context.Context, enrollment domain.ClientEnrollment, generation domain.EnrollmentGeneration,
) (storeObservation, error) {
	switch enrollment.HarnessClient {
	case domain.HarnessClientClaudeCode:
		digests, hostErr := p.observeHostToken(generation)
		if hostErr == nil {
			return storeObservation{digests: digests}, nil
		}
		seen, err := p.ObserveSetupToken(ctx, generation.AuthStoreVolume)
		if errors.Is(err, runnerio.ErrCredentialStoreAbsent) {
			return observeHostTokenAlone(hostErr, err)
		}
		if err != nil {
			return storeObservation{}, err
		}
		return storeObservation{
			digests:   []domain.Digest{seen.TokenDigest, seen.TreeDigest},
			truncated: seen.Truncated,
		}, nil
	case domain.HarnessClientCodexCLI:
		seen, err := p.ObserveCodexStore(generation.AuthStoreVolume)
		if err != nil {
			return storeObservation{}, err
		}
		return storeObservation{digests: []domain.Digest{seen.ContentDigest}, truncated: seen.Truncated}, nil
	case domain.HarnessClientAntigravityCLI:
	}
	return storeObservation{}, fmt.Errorf("harness client %q has no integrity observation", enrollment.HarnessClient)
}

var (
	errHostTokenAbsent  = errors.New("host token entry is absent")
	errHostTokenCorrupt = errors.New("host token entry is damaged or does not match its generation")
)

func (p IntegrityProbe) observeHostToken(generation domain.EnrollmentGeneration) ([]domain.Digest, error) {
	if p.HostTokens == nil {
		return nil, errHostTokenAbsent
	}
	entry, err := p.HostTokens.Read(generation.AuthStoreVolume)
	switch {
	case errors.Is(err, claudetoken.ErrAbsent), errors.Is(err, claudetoken.ErrInvalidName):
		return nil, errHostTokenAbsent
	case errors.Is(err, claudetoken.ErrDamaged):
		return nil, errHostTokenCorrupt
	case err != nil:
		return nil, err
	}
	if generation.StoreManifestDigest == nil || !entry.Matches(*generation.StoreManifestDigest) {
		return nil, errHostTokenCorrupt
	}
	if _, err := runnerio.NewSetupToken(entry.Token); err != nil {
		return nil, errHostTokenCorrupt
	}
	return append([]domain.Digest{entry.TokenDigest}, entry.VolumeDigests...), nil
}

func observeHostTokenAlone(hostErr, volumeAbsent error) (storeObservation, error) {
	switch {
	case errors.Is(hostErr, errHostTokenAbsent):
		return storeObservation{}, volumeAbsent
	case errors.Is(hostErr, errHostTokenCorrupt):
		return storeObservation{}, nil
	}
	return storeObservation{}, hostErr
}

func classifyIntegrity(
	enrollment domain.ClientEnrollment, generation domain.EnrollmentGeneration, seen storeObservation,
) (findings []domain.CredentialIntegrityFinding, corruptionChecked bool) {
	if seen.truncated {
		findings = append(findings, domain.CredentialIntegrityTruncation)
	}
	if enrollment.RefreshStrategy != domain.RefreshExternal {
		return findings, false
	}
	if generation.StoreManifestDigest == nil || !slices.Contains(seen.digests, *generation.StoreManifestDigest) {
		findings = append(findings, domain.CredentialIntegrityCorruption)
	}
	return findings, true
}

func newIntegrityProbeHolder() (domain.InvocationID, error) {
	var token [16]byte
	if _, err := rand.Read(token[:]); err != nil {
		return "", errors.New("mint credential integrity probe holder")
	}
	return domain.InvocationID("credential-integrity-probe-" + hex.EncodeToString(token[:])), nil
}
