# Tests

Facts about the app's test support that no name carries, grouped by test target and file. The app writes no code comments (AGENTS.md, Code Comments). Testing rules are in `app/README.md` (Testing Conventions).

## FreesideAPITests

### `FreesideAPITests/TolerantEnumTests.swift`

- TolerantEnums.all is generated from the client, so a new response enum joins the tolerance check without a test edit.

## FreesideConvergenceTests

### `FreesideConvergenceTests/ConvergenceHarness.swift`

- The convergence suite runs only when both FREESIDE_CONVERGENCE_URL values from a running freeside-signet-dev are set; otherwise it is disabled so plain swift test needs no daemon.

### `FreesideConvergenceTests/RealDaemonConvergenceTests.swift`

- Every suite in FreesideConvergenceTests shares one daemon process and must carry .serialized, since Swift Testing serializes only within a suite and epoch rotation in one test reads as a restore to any test in flight.

## FreesideCoreTests

### `FreesideCoreTests/AccessibilityLabelRecursionTests.swift`

- Inserting a view after an assistive client has attached can recurse in SwiftUI's label lookup when an accessibilityLabel reaches a selectable Text through a wrapper; the fix is to make the view its own accessibility element before labelling it (app/README.md, Copyable Text).
- An assistive client's reads enter through _accessibilityValueForAttribute:clientError:, the first AppKit frame in the crash reports, so the probe reads elements through it.
- The label re-entry detector interposes on the SwiftUI node's label method, the one Objective-C dispatch in the recursion loop, and answers nil on re-entry so the recursion is reported instead of overflowing the stack and killing the test process.

### `FreesideCoreTests/AppSessionTests.swift`

- A Debug build shares the production Keychain identity, so ephemeral launch resolution must never load a Keychain item, even when it follows a readiness file.

### `FreesideCoreTests/AttachmentLoaderTests.swift`

- A never-firing loader sleep keeps a request held at a gate from timing out under the real 15-second stall timeout on a loaded run (#2694); it returns only by throwing when its task is cancelled.

### `FreesideCoreTests/DecisionModelComprehensionTests.swift`

- ModelBox is set after the client and model are built and read only on the main actor, which is what makes its unchecked Sendable safe.

### `FreesideCoreTests/DecisionSummaryPresentationTests.swift`

- Arrays of concatenated strings used as test arguments are typed apart from the @Test macro because Swift 6.4's type solver gives up on them when they have no contextual type.

### `FreesideCoreTests/ScreenshotFamilies.swift`

- A new screenshot surface is classified by adding its dash-delimited prefix to the matching family in ScreenshotFamily.all; the longest matching prefix wins.

### `FreesideCoreTests/ScreenshotRegressionTests.swift`

- A shard is selected by FREESIDE_SCREENSHOT_SHARD=<index>/<count> with a zero-based index so CI can render the matrix as concurrent processes; unset means the whole matrix.
- Unselected family files are validated and stray family files rejected before rendering, but selected families skip decoding so a file with merge-conflict markers can be re-recorded.
- Every family file is decoded before comparing the selected families, so a conflicted or broken file fails loudly on comparison.
- A decision card under test is drawn from its own validated store because validating raises the served item's revision, which would move every surface reading the shared store.
- ImageRenderer draws static stand-ins for the live TextEditor, Menu, and iPhone navigation bar; the toolbar action and open sheet are covered by real-app screenshots.
- The composer only opens on a settled sync, so goldens use a synced coordinator on its own server, keeping Submit enabled (gated on .fresh) and the sync round off the shared server.
- The expanded report scroll viewport is bounded because a full ax5 report exceeds the platform PNG height limit.
- The refreshed-history timeline is cached rather than added to defaultTimelines so its run-timeline surface resolves review labels as the app does without churning the runs-list digests.
- Freshness surfaces carry timestamps with margins (fresh an hour ahead, stale just past the threshold) because the banner compares against the wall clock at render time and a slow runner renders these last.
- The question and dispute open-foot surfaces, and other surfaces marked drawn last, render after all others because a glyph's antialiasing depends on what was rasterized before it.
- Pending-stop ids are pinned because the sheet orders entries by command id and a prepared Stop takes a fresh UUID.
- Hosted-runner overrides layer on the universal baseline; a local run always uses the baseline.
- Recording is refused on hosted runners even when no override applies so runner pixels cannot replace the universal baseline.
- Both digest files always ship, so a failed lookup means the bundle is wrong; reading it as no overrides would compare a hosted runner to the wrong digests.

### `FreesideCoreTests/SpecApprovalReaderLayoutTests.swift`

- Every window in the process shares the run loop these layout tests run, so a Dynamic Type size left set reaches any other test's window.
- Ordering a window front and settling it reach other windows, so the test size must be cleared around them.
- The test type size is set in layout(), not around a settle, because every window shares the run loop and lazy rows materialize after mount.
- DrawRecorder is fileprivate because the extension generated by @Observable cannot see a private type.
- SwiftUI selectable text is an NSTextField on macOS 26; on macOS 27 it is a private view that reports its string only through the accessibility API.
- settle lays out before each run of the run loop, because an update the run loop picks up first draws outside ReaderHost.layout() at no size.

## FreesideTestSupport

### `FreesideTestSupport/ManualClock.swift`

- ManualClock moves only when a test advances it and records every sleep request in order so tests assert deadlines instead of timing; a cancelled sleep throws CancellationError at once, as ContinuousClock does, so a task group that cancels a sleeping child does not wait for the clock to advance.
- ManualClock checks cancellation under the lock that onCancel takes, so a cancel landing before the sleeper is pending is seen in the sleep and one landing after finds it pending.
- ManualClock.sleepRequest(n) counts every sleep request, including one cancelled or already due when made.

### `FreesideTestSupport/TestSupport.swift`

- makeCommand defaults its device to DeviceIdentity.mock, the store default, so a persisted entry survives the restore-time device re-gate; an unknown item draws the authoritative rejection, never a validation error.
