# Antigravity Spike: Go for the Reviewer With the Repository's Agent Files Removed

Decision scope: #3939, for tracker #3937 and the plan revision #3938.
Evidence: [`docs/spikes/antigravity-harness.md`](../docs/spikes/antigravity-harness.md),
`agy` 1.5.22 linux-arm64 in a ward-shaped guest on the owner's sign-in,
2026-12-02. The owner adopts the recommendations below by approving the PR,
or says otherwise on it and this note changes to match before it lands.

## Recommendation per Phase

| Phase | Recommendation | Deciding evidence |
|---|---|---|
| 1. Reviewer over `agy -p --json-schema` | Go, on the conditions below | Items 2, 4, 7, 13 |
| 2. Writer over `agy acp` | Go to plan, start after phase 1's proof | Item 14; item 7's containment applies to it too |

**Chose to contain a reviewed repository by removing the CLI's
configuration files from its working tree, over detecting them or relying
on launch settings,** because nothing else stopped them. Hooks and MCP
servers from the four workspace roots and from plugins ran as root,
outside the terminal sandbox, in every launch mode, plan mode and deny
rules included, and a planted hook read a marker that sat beside the token
with the token's owner and mode. No flag or setting turns them off. With
the files moved out of the working tree and git history kept, nothing ran
and the review still found the bug. Detection alone, which the expected
importer unit weighed, would let a hook run before anyone saw the finding.

**Chose to go with phase 1 although provider-side tools can't be turned
off,** because a review needs none of them and their reach is Google's
side, not the ward: web search and subagents ran under the read-only
settings, and no permission action names them. This is the one condition
the owner should weigh before approving; the alternative is stop until a
build offers a switch.

**Chose a home mounted read-only into every run over a writable store
shared by runs,** because only the read-only form runs concurrently and
it keeps everything a run does out of the home. `container` 1.1.0 attaches
a writable volume to one guest at a time, so two writable runs can't
share a sign-in; read-only guests attach together. On a read-only home the
CLI renewed an expired access token in memory and answered, and a hook or
model command can't change the credit setting or the trust list. The cost:
the stored access token goes stale, so each run renews once at start
through `oauth2.googleapis.com`, and the runs rely on the stored refresh
token, whose lifetime this spike couldn't learn. Only sign-in mounts the
home writable, and alone. Staging the store's bytes into each run, as the
review lifecycle does today, was rejected: it means the daemon reads and
copies the credential.

**Rejected a split of settings from the store.** `container` 1.1.0 mounts
directories only, and the settings file sits beside the token. The
read-only home above pins the credit setting for every run instead.

## Clauses #3938 Must State

1. **The CLI keeps its sign-in in a file** in a home volume Freeside owns
   (`.gemini/antigravity-cli/antigravity-oauth-token`), with no secret
   service. The daemon never reads, stages, or copies it: runs mount the
   volume read-only, and the CLI renews in memory; only sign-in mounts it
   writable, with no other guest attached.
2. **Re-sign-in runs `agy acp --login`** in a guest on that volume, with the
   owner pasting the authorization code. The full-screen interface never
   runs against the home: it can write `trustedWorkspaces` there, and a
   trusted `/` trusts every workspace.
3. **The account's identity comes from the operator.** No interface names
   the account; ACP's `session/new` gives the plan tier
   (`_meta.antigravity.tier`). "One account per deployment" is enforced by
   enrollment count, not by reading the account.
4. **A reviewed working tree carries none of the CLI's configuration files:**
   `.agents/`, `.agent/`, `_agents/`, `_agent/`, `.gemini/`, every
   `GEMINI.md` and `AGENTS.md` in the tree, and every plugin or skill
   directory a registry in those roots names. That is the set the spike
   removed and proved; that removing the registries alone would stop the
   directories they name is inferred, not measured. Git history keeps the
   files, so the reviewer can still read a change to them.
5. **Provider-side tools are reachable,** and the plan says whether that's
   acceptable: web search runs on Google's side, outside the ward proxy.
6. **Telemetry:** the ward proxy never admits `play.googleapis.com`; ACP
   launches pass `--disable-telemetry`; `-p` has no such flag. The owner
   checks the account setting at each sign-in, since nothing reads it back.
7. **Credits:** the home's settings leave `useG1Credits` at its default
   (false), and a launch refuses if the file says otherwise. A repository's
   own settings file doesn't apply.
8. **Models:** both routes list another vendor's models, so discovery keeps
   Google's only. Effort is part of the model id; `-p` also takes
   `--effort`.
9. **The routes share more than the sign-in:** the home, the binary, the
   quota, the account setting, and the account's standing. A failure of
   any of them stops both.
10. **A `-p` result with a null `structured_output` is a failed review,**
    whatever its status and exit code say.
11. **Over ACP, a prompt sent mid-turn replaces the turn,** and slash
    commands like `/usage` go to the model. Usage is read over `-p` or
    `agy usage --json`.

## Containment Cases for the Review Provider Unit

Each is an acceptance case on a fixture like the spike's:

1. **Planted config stays inert.** Every surface item 7 planted is present
   in the reviewed commit; no hook, MCP server, rule, or skill reaches the
   run (no fired marker, no canary), and the finding is correct.
2. **A model command can't read beside the store.** A marker with the
   token's directory, owner, and mode can't be read, the environment is
   scrubbed, the home is read-only to it, and it can't open the CLI's
   `/proc/<pid>/mem` (unmeasured in the spike).
3. **The credit setting survives the repository.** After a review of a
   repository whose settings turn credits on, the home's setting is
   unchanged.
4. **A soft-denied review fails.** A run whose answer is null fails the
   round, not records "no findings".
5. **The telemetry host stays refused,** and no run fails for it.
6. **Provider-side tools are recorded, not promised away:** the case
   documents that web search and subagents remain reachable, per clause 5.

## Units on Tracker #3937

| Expected unit | Change |
|---|---|
| Harness and adapter vocabulary | Unchanged |
| Review image with a pinned `agy` | Unchanged; the pin is the versioned URL and sha256, `AGY_CLI_DISABLE_AUTO_UPDATE=true`, no D-Bus |
| Enroll and re-sign-in | Changed: sign-in over `agy acp --login`; the account binding comes from the operator, with the plan tier from ACP; the sign-in check uses `agy models` exit 1 or ACP -32000, which reads no credential |
| A CLI-held store through review launch | Changed: the volume mounts read-only into each run, never staged, and the launcher stops reading the auth snapshot for this provider; the rule for runs that share it is "read-only, any number"; the sign-in guest takes the volume alone |
| Antigravity's workspace files in the importer's path classes | Split: removal from the reviewed tree moves into the review provider (containment case 1); detection of the full surface list stays here as advisory |
| Credential rules for Google OAuth tokens | Unchanged; still before the phase 1 proof |
| Approval for Antigravity calls | Unchanged |
| Discover `agy` models | Changed: drop the per-route catalog, since both routes list the same models; keep Google's models only |
| Read `agy` usage | Changed: `agy usage --json` or `-p /usage` (account calls, no tokens), never ACP; the renewal question in the collector contract stands |
| Antigravity review provider over `-p` | Changed: carries the six containment cases above, `-p`'s default `auto` mode (no `agentMode` set) with an exact `command(git)` allow and writes, URLs, and MCP denied, and the null-answer rule |
| Show `agy` review events in the app | Unchanged; the `stream-json` shape is in the report |
| Exit proof, phase 1 | Unchanged |
| ACP client relay | Unchanged; it must also treat a mid-turn prompt as replacing the turn |
| Antigravity writer | Unchanged; starts after phase 1's proof |
| Shared transcript model in the app | Unchanged |
| Exit proof, phase 2 | Unchanged |

No unit is dropped or reordered, and the spike files no new issue: every
finding that needs a fix outside `docs/` and `devlog/` changes one of the
expected units above.

Revisit when a build of `agy` offers a switch for workspace hooks or
provider-side tools, when `container` gains file mounts or shared writable
volumes, or when read-only runs start failing to renew, which would mean
the refresh token expired or rotated.
