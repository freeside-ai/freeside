// Package publish owns all GitHub credentials (docs/plan.md §5.1). Only this
// package uses the App private key and mints installation tokens, and
// write-scoped tokens are revealed only here. Keystore hands decrypted
// AppCredentials to cmd/freesided, which reads only the App's identity to pick
// a registration. Other packages receive read-scoped tokens through
// TokenSource and send them only to GitHub: project-image clone and identity
// requests (WorkflowAuditPermissions), research issue reads in specify and
// open-issue listing for duplicate search (IssueReadPermissions,
// OpenIssueLister), issue claim reads (IssueReadPermissions,
// IssueClaimReader), and prelaunch issue reads (IssueInspectionPermissions).
// cmd/freesided and daemoncompose compose Minter and choose each consumer's
// source. No GitHub write credential ever enters any workspace (§5.4).
//
// Subsystems:
//
//   - App auth and minting: Registrar runs the manifest flow and stores the
//     private key in protected storage (Keystore, §10), kept structurally
//     disjoint from the state directory so keys stay out of backup checkpoints
//     (§5.10; recovery may require reauthentication) and workspace mounts.
//     AppJWT builds App JWTs, InstallationResolver maps a repository owner to
//     a trusted registration and installation, Minter mints trust-gated
//     per-repository tokens with pinned minimum permission sets
//     (PublishPermissions, FollowUpFilingPermissions, IssueReadPermissions,
//     IssueInspectionPermissions, WorkflowAuditPermissions), Recorder stores a
//     per-mint audit record (MintRecord) naming the registration, and Secret
//     redacts credential values.
//   - Onboarding and hygiene: CredentialOnboarder coordinates public
//     registration and per-machine-key onboarding (personal manifest,
//     key-settings, and native installation actions without owning CLI
//     effects; verifying imported keys against canonical App identity and
//     visibility; polling installation discovery). CredentialDoctor checks
//     containment, expected key presence, visibility, janitor coverage, legacy
//     layout, and detectable cross-registration key reuse. Public registrations
//     require the always-on InstallationJanitor: a successful exhaustive pass
//     activates their runtime gate, unsolicited owner installations are
//     audit-recorded and removed, and bounded cycles keep deletion churn from
//     starving reconciliation.
//   - Publication identity, reconciliation, and outbox (§5.9, §5.11):
//     DeriveIdentity derives a publication identity purely from the
//     candidate's digests, naming the default branch and PR marker; an
//     operator-declared head branch is frozen in the intent. Publisher records
//     the intent in IntentLedger, keyed by invocation ID, before dispatch,
//     then checks for each external effect under that identity before creating
//     it. Reconciler reconciles the branch and PR per resource with
//     conditional requests and no global cursor. StoreLedger commits each
//     intent durably before dispatch, and DrainPendingPublications
//     idempotently converges pending intents onto their branch, PR, and
//     store-inbox Outcome by resolving each candidate through a
//     CandidateResolver.
//   - Daemon-side git transport (§5.9): Transport materializes the daemon's
//     base checkout at an exact commit (FetchBase, failing closed unless the
//     remote's base branch holds it) and pushes the importer's re-authored
//     candidate head (PushHead) or moves an existing branch to a successor
//     head (UpdateHead), so Publisher converges against a head GitHub
//     actually holds. Every invocation runs through netRunner, the hardened
//     per-lane git runner: it applies internal/gitrun's shared transport
//     baseline, a fully replaced environment, no hooks or user config, one
//     allowed protocol scheme, and single-ref pushes leased on the expected
//     remote tip (absent for PushHead, the old head for UpdateHead), and
//     returns transport errors carrying a classified refusal with no output
//     streams. The installation token crosses only as a per-invocation header
//     config file in a cordon-denied credentials directory, removed on
//     return, never in argv or any process environment.
//   - The git mirror: with TransportOptions.MirrorDir set, FetchBase downloads
//     base branches into one bare mirror per canonical repository ID and
//     copies each checkout out of it. Only Transport writes a mirror, and one
//     process owns the directory. Every checkout still asks the remote for the
//     branch's tip first, because the handoff merge needs that tip in the
//     checkout and because a mirror alone would keep accepting a commit a
//     rewrite dropped. Equal tips download nothing. The copy is a git fetch
//     over file://, so git verifies it, it holds only what the base branch
//     reaches, and it shares no file with the mirror: a writer on the daemon's
//     account could change the mirror through a hardlink or an alternate. A
//     mirror that can't be opened, updated, or copied is replaced by a fresh
//     download, never repaired, and stays in place until that download is
//     complete. Downloads of one repository wait for each other, so each takes
//     its token when it starts, and one that receives nothing for two minutes
//     is dropped.
//
// The workflow audit (GitHubWorkflowAuditor) records each workflow and local
// action file in its evidence in one of two forms, named by the entry's form.
// A .yml or .yaml file goes in the yaml_comments_removed form: lines holding
// only a comment are dropped with their line endings, trailing comments with
// the whitespace before them, every other byte stays, and no blob SHA is
// kept, so a change to YAML comments alone leaves workflow_audit_digest
// unchanged. The lexical pass in removeYAMLCommentCandidates only guesses at
// block scalars and quotes, so yamlWithoutComments accepts its result only
// when yaml.v3 decodes the file before and after as exactly one document with
// matching node trees. Every other file keeps the raw form, its bytes and
// blob SHA, so any byte change to it changes the digest. The facts the audit
// derives and issueCommentClosureDigest still read raw bytes.
//
// The publication gate never compares that digest. domain.EvaluateTrustLimits
// checks the fresh audit's privilege facts, gathered from every job a
// Freeside branch can start (pull-request, review, merge-queue, deployment,
// deployment-status, and workflow_run events, branch creation, and a push
// to any branch but the audited base branch), against the
// profile's limits. Publication, repair, and recovery audit the target tip
// and, when different, the live default branch and the authorized base.
// Only the target tip supplies PullRequestChecks. Review replies to the PR
// conversation recheck the default branch's issue_comment workflows.
// evaluateReviewedSettings compares the fresh evidence with the evidence of
// the audit the profile names (the reviewed audit) for the four settings no
// limit describes: platform dynamic workflows, environments while
// allow_environment_secrets is true, runners while allow_self_hosted_ci is
// true, and the workflows enabled rulesets require, with their enforcement
// and branch conditions. Missing or unreadable reviewed evidence refuses. The analysis
// records the first workflow and job that grants each privilege, visiting
// jobs in name order and attributing a local action's grant to the job that
// calls it, and the publisher asks GitHub for the last commit that touched
// that workflow; a failed lookup leaves the commit unnamed and the refusal
// stands.
//
// Facts about GitHub and git this package relies on, which no unit test here
// can check:
//
//   - GitHub's workflow parser ignores every span yaml.v3 reads as a YAML
//     comment, so the yaml_comments_removed form leaves out nothing GitHub
//     runs.
//   - GitHub's create-ref API names a commit the repository already holds, so
//     a candidate's HeadSHA must exist there before publication; Publisher
//     creates refs and never uploads git objects.
//   - GitHub accepts an installation token over git HTTPS as basic auth with
//     user x-access-token, which writeCredentialConfig encodes into
//     http.extraHeader. Base64 characters need no quoting in a git config
//     value.
//   - git reports and matches config section and variable names in lowercase,
//     so the transport's config allowlist is written and compared in
//     lowercase.
//   - GitHub authorizes issue comments under the issues permission, so
//     FollowUpFilingPermissions (issues: write, metadata: read) covers the
//     issue comment dispatcher that daemoncompose builds on the filing token
//     source. Replies to pull-request review threads need pull_requests, which
//     PublishPermissions grants, so the external review replier runs on the
//     publish token source.
//   - GitHub parses Markdown inside a raw HTML <code> element. The set
//     inertClaimUnits encodes came from GitHub's renderer (POST /markdown,
//     mode gfm) on 2026-11-18 rather than a specification;
//     devlog/2026-11-18-1040-inert-markdown-claims.md gives the reason for
//     each member.
//
// Lane: publish. See docs/plan.md §5.5 (the CI trust boundary), §5.9
// (durability: effectively-once), §5.11 (GitHub integration), and §10
// (registration and protected storage).
package publish
