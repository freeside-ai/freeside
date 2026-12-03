# Antigravity in the Harness, Vendor, and Auth Vocabulary

Decision scope: #3943, the first unit on tracker #3937, written against plan
revision 146 (#3938). Evidence: #3939's
[spike note](2026-12-02-1100-antigravity-spike.md) and #3938's
[note](2026-12-02-1149-antigravity-third-harness.md). Planning chose the
names on 2026-12-03; the owner can change any of them before the PR lands.

The unit adds names and the rules they break, and no behavior: nothing can
enroll, admit, launch, route to, or discover an Antigravity agent until its
own unit on #3937 lands.

## The Names

| Enum | Member | Value |
|---|---|---|
| `HarnessClientKind` | `HarnessClientAntigravityCLI` | `antigravity_cli` |
| `AgentVendor` | `AgentVendorAntigravity` | `antigravity` |
| `AuthProvider` | `AuthProviderGoogle` | `google` |
| `AuthMethod` | `AuthMethodCLIHeld` | `cli_held` |
| Lineage group | `LineageGroupGoogle` | `google` |

Each follows the members beside it: the client is named for the executable
(`claude_code`, `codex_cli`), the vendor for the product whose instruction
mechanism it is, the provider for the account's owner (`openai`), and the
lineage group for the model's maker (`anthropic`, `openai`). The method is
named for who holds the sign-in, because #3938 kept the credential mode at
`subscription_contained` and put the difference in the method.

## The Rules

**A generation records a store manifest digest exactly when its method's
store is digested.** `AuthMethod.StoreDigested()` is false only for
`cli_held`, whose store the daemon never reads, so it has no bytes to
digest. A generation doesn't carry its method, so the rule sits where the
expiry rule already does, in `ValidateEnrollmentGenerationBinding`, which
every store write and read runs. `EnrollmentGeneration.Validate` accepts no
digest and still refuses a malformed one.

**A lease's generation binding carries a digest exactly when the
enrollment's method is digested,** and `AppendEnrollmentGeneration` refuses
either mismatch, the bootstrap append included. Acquiring the lease doesn't
check this, because the binding doesn't carry the method and the append is
the only reader of a binding's digest; the PR confirms that by listing every
use of the field. So a bound setup-token or OAuth lease with no digest is
now taken and refused only at its append, not at acquisition. Nothing
produces one: every writer of a binding sets the digest it computed. The
first unit that writes a binding with no digest, and any later reader of a
binding's digest, has to gate it against the method too.

**`cli_held` pairs only with `antigravity_cli`, `subscription_contained`,
and a `google` identity,** each way: that client takes no other method, and
a Google identity takes no other client. The Claude and Codex pairs gain no
check.

**An Antigravity launch gets the Google lineage group only for a model id
starting `gemini-`.** Any other model under that client gets none, which
reads as unknown, never as a difference, so another vendor's model reached
through `agy` can't fill a lineup slot (owner answer 3 on #3938). If model
discovery (#3950) finds a Google id without that prefix, it reads as
unknown until this rule changes.

## Choices

**Chose `*Digest` over an empty-string digest,** because the golden
convention renders an optional field as a pointer that marshals to null,
and an empty `Digest` would read as a malformed value to every existing
`contentaddr.Valid` check rather than as an absent one. The pointer also
makes the compiler name every reader, so each one had to say what no digest
means; each refuses with a named error.

**Chose no digest over a sentinel digest,** because a sentinel is a
well-formed value that a store comparison could match by accident, and it
would claim bytes the daemon never read.

**Chose to rebuild `client_enrollment_generations` with a nullable column
over adding a second column beside the old one,** because a second column
leaves the `NOT NULL` one to fill with a placeholder for every `cli_held`
row, which is the sentinel again, and splits one fact across two columns.
The rebuild keeps every row, constraint, and the primary key, and follows
0139's hold-table shape rather than 0148's rename: 0148's table has no
inbound foreign key, while `generation_integrity_marks` references this
one.

**Chose to check client and provider only for the new pairs, over a check
for every harness,** because the Claude and Codex pairs have no such check
today, and adding one would refuse stored enrollments the plan revision
never reviewed. The issue keeps that out of scope.

## Refute-First Record

Each claim below was a way the change could be wrong; each is disproved by
the check named.

- **A reader dereferences a nil digest.** Disproved by listing every
  non-test use of `StoreManifestDigest`: each dereference sits behind a nil
  check that refuses by name (`ErrGenerationUndigested`, a store binding
  mismatch, a credential-read mismatch, or an integrity finding).
- **Something besides the append trusts a binding's digest.** Disproved by
  the same listing: only `store/client_enrollment.go` reads it.
- **The rebuild loses a constraint.** Disproved by diffing 0160's
  `CREATE TABLE` against `0120_baseline.sql`: only the digest line differs.
  No migration since 0120 touches the table, and it has no index or
  trigger.
- **The rebuild breaks the integrity marks' foreign key.** Disproved by the
  migration test: rows and their digests survive, `foreign_key_check` is
  empty, and a mark on a missing generation is refused.
- **Stored bodies stop decoding.** Disproved by the stored-state corpus,
  including the set written at the merge base, which resumes on this build.
- **The two append refusals pass for another reason.** Disproved by
  disabling the store's digest-presence check: both refusal tests fail.
- **The older migration tests can't rewind past 0160.** Confirmed by the
  fresh-context review and the full store run, and fixed: the shared rewind
  forgets 0160, as 0139's rewind forgets 0139, since the rerun rebuilds the
  table and the nullable column admits every older row.
- **Lease acquisition admits a store-read binding with no digest.**
  Confirmed and allowed: no writer produces one, and the append refuses it
  before any generation records the mutation.
