# The Leased Live Test Names Its Own Volume

Work unit: #1611. Tier A: the test checks the ward's credential
containment, and the change alters what its fixture feeds the
identity-to-volume binding check.

## Decision

Chose to set the volume on the fake leaser in
`TestLiveLeasedMutationAndReadOnlyProbe` over changing the binding check or
the fake's default.

- **The check was right.** The ward refuses a leased handoff whose identity
  is bound to one auth-store volume while the writer mounts another. The
  test made its own per-run volume and never told the fake leaser, so the
  fake reported an identity bound to `provider-cred`. That is the mismatch
  the check exists to refuse, so the check stays as it is.
- **The default stays.** The offline tests' shared fixture mounts a volume
  named `provider-cred`, and the fake's default matches it. Removing the
  default would change those fixtures and catch nothing new.
- **No offline test.** `TestHandoffLeasedLifecycle` covers the leased path
  on the fake runtime. Another test of this fixture would only test the
  fake.

## Finding

The binding check arrived on 2026-07-28 (`b8f8cf591`), after the live test,
and CI skips the live suite, so nothing flagged the break. From then on the
test stopped at the check and never reached the leased mutation, the lease
release, or the refused write on the read-only mount. With the volume set,
it passes on Apple `container` 1.1.0 with no other change, so the gap hid
no second fault in what the test asserts.
