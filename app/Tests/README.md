# Tests

Facts about the app's test support that no name carries, grouped by test target. The app writes no code comments (AGENTS.md, Code Comments). Testing rules are in `app/README.md` (Testing Conventions).

## FreesideAPITests

- `TolerantEnums.all` is generated from the client, so any new response enum joins the tolerance check without a test edit.

## FreesideConvergenceTests

- Disabled unless both `FREESIDE_CONVERGENCE_URL` values from a running `freeside-signet-dev` harness are set, so plain `swift test` needs no daemon.
- Every suite shares one daemon process and must carry `.serialized`: Swift Testing serializes only within a suite, and epoch rotation in one test looks like a restore to any concurrent test.
- `EphemeralDaemonClientTests` is the exception: it owns its own `freesided`, not the shared `freeside-signet-dev` harness, and is disabled unless `FREESIDE_EPHEMERAL_FREESIDED` names an executable `freesided`. It launches that binary as an `ephemeral` daemon on `127.0.0.1:0` with `-driver scenario -scenario live-writer` in a temporary root it creates and removes, keeps the credential in `InMemoryCredentialStore`, and plays one task through the client models: pairing with the startup code, the specification approval on a restarted daemon with the token paired before the restart, the writer's live transcript, and a steering message.
- It restarts before approving the specification because a restart while the `live-writer` implementer waits loses the attempt (`daemon/README.md`, Run A Scenario).
- `bash scripts/check.sh app ephemeral` builds `freesided` and runs it; in CI, the `convergence` job runs it right after the convergence pass, reusing that pass's test bundle (`EPHEMERAL_SKIP_BUILD`) and, on a harness-cache hit, the cached `freesided` (`EPHEMERAL_FREESIDED`). A test process that crashes can leave its loopback daemon running.

## FreesideCoreTests

### Screenshot Matrix and Determinism

- `ScreenshotFamily.all` classifies each surface by its longest matching dash-delimited prefix.
- `FREESIDE_SCREENSHOT_SHARD=<index>/<count>` (zero-based) splits the matrix across concurrent CI processes; unset renders the whole matrix.
- Recording validates unselected family files and rejects stray ones before rendering, while skipping decode of selected families so merge-conflicted files can be re-recorded. Comparison decodes every family file first so conflicts or broken files fail loudly.
- Decision cards render from their own validated store because validation bumps the served item's revision and would shift other surfaces sharing a store. The composer opens only on a settled sync, so composer goldens use a synced coordinator on its own server, keeping Submit enabled (gated on `.fresh`) and the sync round off the shared server.
- `ImageRenderer` draws static stand-ins for live `TextEditor`, `Menu`, and the iPhone navigation bar; toolbar actions and open sheets are covered by real-app screenshots. The expanded report scroll viewport is bounded because a full ax5 report exceeds the platform PNG height limit.
- The refreshed-history timeline is cached directly rather than added to `defaultTimelines` so its run-timeline surface resolves review labels without churning runs-list digests. Pending-stop IDs are pinned because prepared stops mint fresh UUIDs and the sheet orders entries by command ID.
- Freshness surfaces carry timestamp margins (fresh an hour ahead, stale just past the threshold) because the banner compares against wall clock at render time and slow runners render these last. Question and dispute open-foot surfaces, and other drawn-last surfaces, render after all others because glyph antialiasing depends on prior rasterization.
- Hosted-runner overrides layer over the universal baseline while local runs always use the baseline; recording is refused on hosted runners even without overrides so runner pixels cannot overwrite the baseline. Both digest files always ship, so a missing file fails rather than defaulting to empty overrides.

### Layout, Dynamic Type, and AppKit Probes

- Every window in the process shares one run loop, so a leftover Dynamic Type size leaks into other layout tests. Ordering a window front and settling reach other windows, so the test size is cleared around them and applied inside `ReaderHost.layout()` (lazy rows materialize after mount); `settle` lays out before each run-loop turn so updates do not draw at zero size outside `layout()`.
- `DrawRecorder` is `fileprivate` because the extension `@Observable` generates cannot see a `private` type.
- SwiftUI selectable text is backed by `NSTextField` on macOS 26 and by a private view on macOS 27 that reports its string only through the accessibility API.
- Inserting a view after an assistive client attaches can recurse in SwiftUI's label lookup when `accessibilityLabel` reaches selectable `Text` through a wrapper (`app/README.md`, Copyable Text). The recursion probe reads elements through `_accessibilityValueForAttribute:clientError:` (the first AppKit frame in crash reports) and interposes on the SwiftUI node's label method (the single Objective-C dispatch in the loop), returning `nil` on re-entry to report recursion instead of overflowing the stack.

### Concurrency and Toolchain Caveats

- `AppSessionTests` enforces that `ephemeral` launch resolution never probes the Keychain, even when following a readiness file: although `Debug` builds use their own bundle ID, an installed `prod` or `DebugProd` binary can run with `FREESIDE_ENV=ephemeral`, and the legacy macOS Keychain backend names every credential's service with the shared `ai.freeside.device-credential` prefix, so a probe could prompt for or migrate a `prod` item.
- `AttachmentLoaderTests` uses a never-firing sleep (exiting only via task cancellation) so requests held at a gate do not hit the real 15-second stall timeout on a loaded runner.
- `ModelBox` in `DecisionModelComprehensionTests` is safely `@unchecked Sendable` because it is assigned after the client and model are built and read only on the main actor.
- `DecisionSummaryPresentationTests` types arrays of concatenated `@Test` argument strings outside the macro because Swift 6.4's type solver fails without a contextual type.

## FreesideTestSupport

- `ManualClock` advances only under test control and records sleep requests in order (`ManualClock.sleepRequest(n)` counts every request, including already-due or cancelled ones). It checks cancellation under the lock `onCancel` takes (closing races before and after registration) and throws `CancellationError` immediately like `ContinuousClock`, so cancelling a task group does not block on clock advancement.
- `makeCommand` defaults its device to `DeviceIdentity.mock`, the store's default, so persisted entries survive the restore-time device re-gate; an unknown item triggers an authoritative rejection rather than a validation error.
