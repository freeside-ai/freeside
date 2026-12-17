# Reuse Only the Initial Publication Handoff

The integration profile for #4817 counted 51,944 Git calls. Many tests
start by importing the same change into the same base. Share that initial
export and import within the test process. Key it by workspace bytes and
import options, which include the base commit, policy, and commit message.
Copy the handoff for each test and decode the manifest again so edits to
one replay cannot change the next.

Reconciliation also costs time, but a snapshot taken after publication
would replace the engine, store, and forge that individual scenarios
configure. Keep those transitions live. A handoff test also fetches the
imported commit to fast-forward its base. It needs its own checkout even
when another case already built the same replay. Supplying the base
explicitly keeps that path independent of test order.

Revisit the key before letting a custom exporter, checkout, or policy
source opt in. This choice affects test fixtures only. The daemon still
starts each command in a fresh workspace.
