// Package operations composes the already-proven daemon primitives into the
// operator-facing setup, onboarding, and doctor workflows.
//
// The image-upkeep host fault and a project's readiness card are Advisory
// because a Blocking item holds every unattended attempt: an upkeep fault
// leaves runs whose image still serves their base able to run, and a project
// that isn't ready is held by the per-project readiness gate, not the
// operating gate. For the same reason, the credential-integrity and
// cordoned-conformance findings stay out of converge: a marked credential
// converges per generation, and a host that failed its cordoned pass holds
// only the cordoned class there.
//
// Setup creates only the owner-private state; installing the static binary
// and the supervisor definition stays a one-time privileged packaging step,
// and the stateful daemon paths are always owned by the invoking non-root
// operator.
package operations
