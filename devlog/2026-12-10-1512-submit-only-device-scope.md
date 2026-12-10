# Give Signet Devices a Scope, With `submit_only` Beside `operator`

Every paired device now carries an immutable `scope`. `operator` is the
authority every device has had; `submit_only` reads `GET /sync/revision`
and sends `submit_task` with no attachment, and Signet refuses it
everything else. The daemon host fixes the scope when it mints the pairing
code (`freesided pairing-code -scope`), and `POST /pairing` copies it to the
device. The revision read also names each served project's repository, so a
submit-only client can match an issue to a project. Work unit: #4496
(tracker #4499; plan §5.14, Device scope). The change is Tier A by path
(client authority, and migration 0165 rewrites stored bodies).

## Decisions

- **Keep `unknown` out of the domain enum, over mirroring the wire enum.**
  The OpenAPI `DeviceScope` lists `unknown` so an app tolerates a later
  member; the daemon never stores or grants it. `domain.AllDeviceScopes` is
  `operator` and `submit_only`, and a stored row with any other value fails
  `decode`, so the bearer check answers 401 rather than reading it as
  `operator`.
- **Raise the compatibility level to 4 and keep the floor at 0, over raising
  the floor.** The break is the one-value `DeviceScope` (`[operator]`)
  widening. A level 3 app meets it only in a pairing preview of a
  `submit_only` code, where failing to decode is the refusal it should give.
  With an `operator` code it pairs as before and ignores `scope` and `repo`.
  #4528 took level 3 first, so this unit takes 4. The reasoning is in
  `api/README.md` (Compatibility Level).
- **A control-socket request with no `scope` mints `operator`, and the CLI
  omits the field for `operator`.** The app runs its bundled `freesided`
  against whichever daemon is running, and an older daemon refuses an
  unknown request field. Omitting it keeps Get Code working when the app is
  newer than the daemon; `-scope submit_only` against an older daemon still
  fails closed with a 400. `TestPairingCodeOmitsTheOperatorScopeForAnOlderDaemon`
  pins the omission. The line `pairing-code` prints keeps its shape and
  names no scope, because Get Code parses it strictly; the app reads the
  scope from the pairing preview instead.
- **Store the scope in the JSON body with no column, over adding one.**
  Nothing selects devices by scope. Migration 0165 writes `operator` into
  every `devices` and `pairing_codes` body, the codes too because one
  minted before the update must still decode. The field sits last in `Device` and
  `PairingCode` so a backfilled body is byte-identical to a re-encoded one
  (`TestDeviceScopeMigrationGivesStoredDevicesAndCodesOperator`).
- **Recheck scope before the replay lookup, and leave revocation on replay
  to the bearer check.** The decision and `submit_task` transactions read
  the device's scope first, so a replay never returns a result for a kind
  the scope refuses; their active-status check stays after the lookup, as
  before. The other commands already gated status before replay and now
  gate scope there too.
- **Gate at three layers, with default-deny at the route.** `authenticated`
  admits only `operator`, so a route added later refuses `submit_only`
  until it opts in through `openToSubmitOnly` (two routes do). `POST
  /commands` refuses a kind the scope may not send before dispatch, and
  each write transaction rechecks through the gates in
  `internal/signet/device.go`. The route-walk, per-kind, and service-level
  tests in `device_scope_test.go` are built from the route table and
  `domain.AllCommandKinds`, so a new route or kind is covered without
  editing them.
- **Declare the 403 per route, over one global response.** Each operator-only
  operation and `GET /sync/revision` lists `ScopeRefused`, so the generated
  client decodes it as declared.
- **`delivery_dispatch.go` joins the Tier A list, and the gate call sites
  don't.** It decides which devices are sent card content. The gate
  functions sit in files already listed (`signet/device.go`,
  `signet/http.go`, `domain/device.go`), and the tests named above fail if a
  call site picks the wrong gate.

## Refute-First Findings

Checks: four mutations (route admission, the command-kind gate, the
operator-command transaction gate, the owed-delivery filter) each failed
their test; one fresh-context reviewer read the diff.

- **"A stored device without a scope authenticates as `operator`."**
  Disproved by trace: `GetDevice` runs `decode`, which calls `Validate`
  (`store/kernel.go:91`); the read errors and the bearer check answers 401.
  A zero scope that reached `admits` would be refused too.
- **"A `submit_only` token reaches another route, kind, or write."**
  Disproved by the route walk, the per-kind HTTP and service tests, and the
  reviewer's trace of every write transaction.
- **"Scope changes after pairing."** Disproved: `ValidateDeviceTransition`
  and `ValidatePairingCodeTransition` refuse it, and the pairing request
  decodes strictly with no scope field.
- **"A new CLI breaks Get Code against an older daemon."** Confirmed by
  trace (reviewer): the CLI always sent `"scope"`. Fixed by omitting it for
  `operator`, as above.
- **"The device list shows notifications on for a `submit_only` device."**
  Confirmed: an operator can turn on another device's switch, and the entry
  reported it. Fixed: `notifications_enabled` is the effective state and
  now reads false for a scope that receives no deliveries.
- **"Test notifications reach a `submit_only` device."** Allowed by
  decision: `freesided notify-test` and an operator's own test notice
  publish a fixed test message with no card content. The plan's rule is
  about owed deliveries, which carry card content.
- **"A `submit_only` device can choose task lines."** Allowed by decision:
  plan §5.4 (Admitted Agents, revision 154) lets its `submit_task` carry
  task lines, which admission re-gates as for any operator choice.
- **"The app trusts the preview's scope, not the grant's."** Allowed: the
  code's scope can't change between preview and redemption, and editing
  the code clears the preview.

Revisit when a third scope is proposed, or when a route other than the two
named needs to serve `submit_only`.
