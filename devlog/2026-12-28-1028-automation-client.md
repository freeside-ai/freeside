# Keep Recorded Automation Evidence Separate From Authority

For #5084, a paired operator reads one partial snapshot. Internal progress
can change at the same sync revision, so clients refetch while viewing,
after a control, and on reconnect. A heartbeat alone cannot keep the view
current. Only bootstrap advances the full cache.

A designation digest identifies the recorded holder without exposing
operator or installation strings. The last matching snapshot describes
recorded grants. Each occurrence resolves its own immutable pin. Unknown
source freshness, pending releases, and rollback stay unavailable until
a producer supplies them. A positive receipt confirms one obligation.
It says nothing about another host or the occurrence as a whole.

Only a live adapter can offer controls. Signet checks the paired device
before replay and binds a new request to the current project, repository,
role, generation, epoch, and control revision inside the receipt transaction.
Reconciliation can revisit uncertain attempts under the current pin and
valid grant. It cannot introduce a target. The production daemon supplies
no adapter. Device last-seen accounting remains common to authenticated
requests and does not advance the sync revision.

The two new response union arms raise the level to 10. The floor stays
at 8 because both arms are exclusive to the new command. Revisit the
floor if an older request can ever receive either arm.

## Refutation

The initial envelope decoder accepted null decision fields and normalized
malformed command IDs. Decode the original bytes against the three allowed
fields before accepting a control. Match member names exactly because
the shared decoder otherwise accepts case variants. A project-local revision also survives
transfer to another alias, so check the latest repository-wide designation
and return a replacement without naming an unserved successor.

Served project IDs can contain whitespace that an automation scope rejects.
Keep those projects visible with unavailable controls. Looking up records
for such a scope would fail the entire read and every stale replacement.

A head alone did not identify the target of verification. Keep its target
tip alongside it. A retry can target a different tip under the same
obligation, so resolve each attempt's own payload for its head and tip.
Two tracker edits for one merge also need their tracker numbers to make
partial success actionable. Expose those and numeric CI targets, keeping
private locations and raw edits out of the response.
A retry timestamp survives its deadline, so compare it
with the read time before describing an obligation as waiting.
