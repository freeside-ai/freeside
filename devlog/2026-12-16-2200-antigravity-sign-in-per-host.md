# Antigravity Signs In per Host

Scope: #4720, plan revision 172. The issue states the rules, and the owner
approved splitting them from #4638. The agent chose the mechanisms below while
implementing them; the owner can veto any of them before the PR lands.

Revision 155 let one Antigravity account be signed in on every host, but the
records couldn't say so. An enrollment had one current generation, one
approval, and one identity lease. A sign-in on one host would have superseded
the runs on every other.

## Decisions

**The generation names the host, and everything else follows it.** Chose this
over an enrollment per host, because the account has one quota and one model
catalog, and splitting the enrollment would split both. Approvals needed no
host column: each is keyed by its generation.

**The enrollment-wide "current generation" read refuses a CLI-held
enrollment.** Chose this over defaulting to the daemon's host. A caller that
forgot to name a host now fails; a default would have quietly run one host's
launch on another's sign-in.

**The home has its own lease and holds, not the identity's.** The
identity-wide lease stays as it is for Claude, Codex, and handoff, and refuses
a CLI-held store. Widening it with a host would have changed the exclusion
those three rely on. A hold may name no end, because a cordoned run's end is
proved, not timed. A clock would otherwise free the home under a live run.

**A sign-in recorded before this change is current nowhere.** Chose this over
assigning it to the daemon's host. It was made in a Ward volume, and the row
doesn't say which home it wrote in a way the new check may trust. The cost is
one more sign-in and approval. Its volume name is still read, only as the
place the daemon's host signs in next.

**One gate, `RequireAntigravityCallApproved`, serves first use and recovery.**
It checks the exact host and generation, a live approval for the kind, no
integrity mark, and no recorded lapse. A refusal about the sign-in itself
carries `ErrNoAntigravitySignIn`, which closes only that host. A kind the
approval doesn't name refuses the call alone.

**Placement asks for a live approval, not for a kind.** No approval kind
covers a writer launch yet. Placement therefore requires a current, unlapsed
sign-in with a live approval, and the call that takes the hold checks the
kind. The writer's kinds arrive with the writer phase.

**A launch that waits for a sign-in leaves the launch order.** Otherwise one
signed-out harness would hold back every Claude launch queued behind it. The
cost falls on a launch that finds one host signed out and its signed-in host
full: a later launch can take the next free place there first. Keeping it in
the order would hold Claude launches off the signed-out host, which has room
for them.

**An admission whose sign-in ended before it started is admitted again** once
a host is signed in, on that sign-in or on the agent its task has moved to.
It never ran, so replacing it loses nothing. An attended admission is never
replaced, so it is refused and held instead. Both ask the driver first,
because only the driver knows whether the attempt started, and a started run
is left alone. A sign-in that ends after this check is caught by the call that
takes the hold on the home.

**A signed-out answer records the lapse wherever the daemon gets one.** Review
found that only the integrity probe recorded it, and the daemon runs that
probe with no sign-in check. The model list and the usage reading already read
that answer, so they record it too.

**A retry after a credential failure skips only the host whose sign-in
failed.** An operator may retry on the same enrollment because another host
holds a good sign-in. Admission then treats the failed one as a missing
sign-in on its host rather than refusing the whole retry.

**Usage is sampled on the daemon's host first, then the lowest host ID.** The
reading is the same from every host, so a fixed order beats rotation: it keeps
one collector's backoff and history on one sign-in. Until #4638 ports the
call off the Ward, a sample chosen on an extra host is refused and backs off.

**Removing a host ends its approval and refuses during a sign-in.** The host
columns have no foreign key, so history keeps the ID of a host that is gone.

## A Limit for #4638

The daemon's host can hold a current generation made in a Ward volume. #4638
must not let it serve a cordoned launch, whose home is a directory on the
host, not a volume. The generation's recorded store locator tells them apart.

Revisit the approval rule for placement when the writer's call kinds are
named, and the usage order if a provider ever reports usage per sign-in.
