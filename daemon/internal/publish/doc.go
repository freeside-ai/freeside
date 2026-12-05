// Package publish owns all GitHub credentials (docs/plan.md §5.1). It
// alone uses the App private key and mints installation tokens, and a
// write-scoped token is revealed only inside this package. The Keystore
// hands decrypted AppCredentials to cmd/freesided, which reads only the
// App's identity from them to choose a registration. Other packages
// receive read-scoped tokens through TokenSource and send them only to
// GitHub: the project-image clone and identity requests
// (WorkflowAuditPermissions), research issue reads in specify and the
// duplicate search's open-issue listing (IssueReadPermissions,
// OpenIssueLister), and the prelaunch issue read
// (IssueInspectionPermissions). cmd/freesided composes the Minter and
// chooses each consumer's source. No GitHub write credential ever
// enters any workspace (§5.4).
//
// This unit (issue #80) is App authentication with contained
// credentials: registration via the manifest flow (Registrar), with
// the private key landing directly in protected storage (Keystore,
// §10); App JWT construction (AppJWT); repository-owner resolution to
// a trusted registration and installation (InstallationResolver);
// trust-gated per-repository installation tokens with the pinned
// minimum permission sets (Minter, PublishPermissions,
// FollowUpFilingPermissions, IssueReadPermissions,
// IssueInspectionPermissions); a per-mint audit
// record naming the registration (MintRecord, Recorder); and the
// redaction boundary every credential value lives behind (Secret).
// Public registration and per-machine-key onboarding (issue #248) composes
// those seams through CredentialOnboarder: it emits the personal manifest,
// key-settings, and native installation actions without owning CLI effects;
// verifies imported keys against canonical App identity and visibility; and
// polls installation discovery. CredentialDoctor checks containment, expected
// key presence, visibility, janitor coverage, legacy layout, and detectable
// cross-registration key reuse.
// Public registrations additionally require the always-on
// InstallationJanitor: a successful exhaustive pass activates their runtime
// gate, unsolicited owner installations are audit-recorded then removed, and
// bounded cycles prevent deletion churn from monopolizing reconciliation.
// The credentials directory is structurally disjoint from
// the state directory, so the key stays out of backup checkpoints
// (§5.10; recovery may require reauthentication) and workspace mounts.
//
// Deterministic publication identities and reconciliation (issue #81,
// §5.9, §5.11): a publication identity derives purely from the
// candidate's digests (DeriveIdentity), naming the default branch and the PR
// marker. An operator may declare the head branch, frozen in the intent;
// every external effect is check-before-create under that
// identity (Publisher), with the intent recorded through the outbox
// port (IntentLedger) keyed by invocation ID before dispatch; and the
// branch and PR reconcile per resource with conditional requests
// (Reconciler), no global cursor.
//
// Effectively-once publication with kill tests (issue #82, §5.9): the
// store-backed outbox ledger (StoreLedger) durably commits each intent
// before dispatch; the recovery drain (DrainPendingPublications) re-
// converges every pending intent onto its one branch, PR, and recorded
// outcome (Outcome, on the store inbox) idempotently, resolving the full
// candidate through a CandidateResolver (the Wave 2 engine in
// production); and the kill-test matrix proves convergence across a
// daemon death at each boundary. The engine-composed transaction that
// rides the intent write on the workflow decision remains Wave 2.
//
// Daemon-side git transport (issue #277, §5.9): Transport materializes
// the daemon-owned base checkout at an exact commit (FetchBase, fail-
// closed unless the remote's base branch holds it) and places the
// importer's re-authored candidate head on the managed repository
// (PushHead), so Publisher converges against a head GitHub actually
// holds. Every invocation runs under the hardened per-lane git runner
// (netRunner): internal/gitrun's shared transport baseline, a fully replaced
// environment, no hooks or user config,
// protocol access closed to a single scheme, create-only single-ref
// pushes, and the installation token crossing only as a per-invocation
// header config file in a credentials directory the cordon denies,
// removed when the invocation returns — never argv, never any process's
// environment — with transport errors carrying a classified refusal and
// no output streams.
//
// Facts about GitHub and git the package relies on, which no test here
// can check:
//
//   - GitHub's create-ref API names a commit the repository already
//     holds, so a candidate's HeadSHA must exist there before
//     publication; the publisher creates refs and never uploads git
//     objects.
//   - GitHub accepts an installation token over git HTTPS as basic auth
//     with the user x-access-token, which writeCredentialConfig encodes
//     into the http.extraHeader line. The base64 alphabet needs no
//     quoting in a git config value.
//   - git reports and matches config section and variable names
//     lowercased, so the transport's config allowlist is written and
//     compared in lowercase.
//   - GitHub authorizes issue comments under the issues permission, so
//     the follow-up filing set (issues: write, metadata: read) covers the
//     issue comment dispatcher, which daemoncompose builds on the filing
//     token source. Replies to pull-request review threads need the
//     pull_requests permission, which PublishPermissions grants, so the
//     external review replier runs on the publish token source.
//   - GitHub parses Markdown inside a raw-HTML <code> element. The set
//     inertClaimUnits encodes was taken from GitHub's renderer (POST
//     /markdown, mode gfm) on 2026-11-18, not from a specification;
//     devlog/2026-11-18-1040-inert-markdown-claims.md gives the reason
//     for each member.
//
// Later units: the EvidencePublisher (1B, §5.15).
//
// Lane: publish. See docs/plan.md §5.5 (the CI trust boundary), §5.9
// (durability: effectively-once), §5.11 (GitHub integration), and §10
// (registration and protected storage).
package publish
