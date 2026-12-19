#if os(macOS)
    import AppKit
    import FreesideAPI
    import HTTPTypes
    import OpenAPIRuntime
    import SwiftUI
    import Testing

    @testable import FreesideCore
    @testable import FreesideModel

    @Suite(.serialized) @MainActor struct ScreenshotRegressionTests {
        private struct Surface {
            let name: String
            let width: CGFloat?
            let colorScheme: ColorScheme
            let contrast: LaunchInputs.Contrast?
            let nativeAppearance: Bool
            let makeView: @MainActor () throws -> AnyView

            init(
                name: String,
                width: CGFloat? = nil,
                colorScheme: ColorScheme = .light,
                contrast: LaunchInputs.Contrast? = nil,
                nativeAppearance: Bool = false,
                view: @autoclosure @escaping @MainActor () throws -> AnyView
            ) {
                self.name = name
                self.width = width
                self.colorScheme = colorScheme
                self.contrast = contrast
                self.nativeAppearance = nativeAppearance
                self.makeView = view
            }
        }

        private struct TextSize {
            let name: String
            let value: DynamicTypeSize
        }

        private struct RefusingPairingCodeSource: PairingCodeSource {
            func mint(scope: PairingCodeScope) async throws(PairingCodeFailure) -> MintedPairingCode {
                throw .refused(exitStatus: 1)
            }
        }

        private struct UnreachableTransport: ClientTransport {
            struct Outage: Error {}

            func send(
                _ request: HTTPRequest, body: HTTPBody?, baseURL: URL, operationID: String
            ) async throws -> (HTTPResponse, HTTPBody?) {
                throw Outage()
            }
        }

        private let canvasWidth: CGFloat = 960
        private static let detailColumnWidth = DecisionCardComposition.Scale.columnCap + 48
        private static let updateDrainStop = Components.Schemas.UnattendedStop(
            kind: .update_drain, item_id: nil, command_id: nil,
            since: AttentionFixtures.createdInstant.addingTimeInterval(17 * 3_600))
        private let baselineOperatingSystemKey = "macOS-27.2"
        private let screenshotNow = AttentionFixtures.createdInstant.addingTimeInterval(18 * 3_600)
        private let screenshotTimeZone = TimeZone(identifier: "UTC") ?? .current
        private let textSizes = [
            TextSize(name: "xsmall", value: .xSmall),
            TextSize(name: "large", value: .large),
            TextSize(name: "xxxlarge", value: .xxxLarge),
            TextSize(name: "ax1", value: .accessibility1),
            TextSize(name: "ax3", value: .accessibility3),
            TextSize(name: "ax5", value: .accessibility5),
        ]
        private static let smokeKeys: Set<String> = [
            "decision-spec_approval-large",
            "decision-spec_approval-dark-large",
            "decision-review_dispute-large",
            "decision-ready_for_final_review-large",
            "decision-ready_for_final_review-xxxlarge",
            "decision-ready_for_final_review-ax1",
            "decision-ready_for_final_review-ax5",
            "decision-finding_adjudication-large",
            "decision-agent_question-large",
            "decision-system_health-large",
            "decision-execution_failure-large",
            "task-page-working-large",
            "task-page-working-dark-large",
            "task-hold-callout-820-light-large",
            "task-approval-820-light-large",
            "review-evidence-antigravity-failed-820-light-large",
            "run-timeline-large",
            "agent-transcript-finished-dark-large",
            "unified-list-large",
            "unified-list-xxxlarge",
            "unified-list-ax1",
            "unified-list-ax5",
            "unified-list-dark-large",
            "unified-list-dark-ax5",
            "tasks-names-light-standard-large",
            "tasks-names-light-increased-large",
            "message-composer-large",
            "message-composer-ax5",
            "discuss-composer-phone-dark-large",
            "new-task-sheet-phone-ax5",
            "attachment-states-large",
            "routing-large",
            "usage-large",
            "system-health-dark-large",
            "pairing-large",
            "menu-panel-running-large",
        ]

        private static let smokeSizeNames: Set<String> = Set(
            smokeKeys.compactMap { $0.split(separator: "-").last.map(String.init) }
        )

        private struct ScreenshotShard: Equatable {
            let index: Int
            let count: Int

            static func parse(_ selector: String?) throws -> ScreenshotShard? {
                guard let selector else { return nil }
                let parts = selector.split(separator: "/", omittingEmptySubsequences: false)
                guard parts.count == 2, let index = Int(parts[0]), let count = Int(parts[1]),
                    count >= 1, (0..<count).contains(index)
                else { throw ScreenshotError.invalidShardSelection(selector) }
                return ScreenshotShard(index: index, count: count)
            }
        }

        private static func shardKeys(
            _ keys: some Collection<String>, index: Int, count: Int
        ) -> Set<String> {
            Set(keys.sorted().enumerated().filter { $0.offset % count == index }.map(\.element))
        }

        @Test func screenshotMetricsUseTheirOwnTextStyleBaseline() {
            FreesideFont.$screenshotDynamicTypeSize.withValue(.large) {
                #expect(screenshotMetricBase(28, relativeTo: .title) == 28)
                #expect(screenshotMetricBase(4, relativeTo: .callout) == 4)
            }
            FreesideFont.$screenshotDynamicTypeSize.withValue(.accessibility5) {
                #expect(screenshotMetricBase(28, relativeTo: .title) == 58)
                #expect(screenshotMetricBase(4, relativeTo: .callout) == 9)
            }
        }

        @Test func surfacesMatchRecordedPixels() async throws {
            _ = FreesideFont.registration
            let environment = ProcessInfo.processInfo.environment
            let recording = environment["FREESIDE_RECORD_SCREENSHOTS"] == "1"
            let shard = try ScreenshotShard.parse(environment["FREESIDE_SCREENSHOT_SHARD"])
            let selectedFamilies = try ScreenshotFamily.parseSelection(
                environment["FREESIDE_SCREENSHOT_FAMILY"])
            if shard != nil, selectedFamilies != nil {
                throw ScreenshotError.familyAndShardConflict
            }
            let overrides = try loadOverrides()
            if recording {
                guard shard == nil else { throw ScreenshotError.shardedRecordingRefused }
                try validateRecordingHost(hosted: isHostedRunner)
                try validateRecordingOperatingSystem(
                    operatingSystemKey, baselineKey: baselineOperatingSystemKey)
                let targetFamilies = selectedFamilies ?? ScreenshotFamily.all
                let targetSet = Set(targetFamilies)
                try verifyBundleHasNoUnknownFamilyFiles()
                _ = try loadManifest(
                    families: ScreenshotFamily.all.filter { !targetSet.contains($0) },
                    overrides: [:])
                let resourcesDir = URL(fileURLWithPath: #filePath)
                    .deletingLastPathComponent()
                    .appendingPathComponent("Resources", isDirectory: true)
                let priorByFamily: [ScreenshotFamily: [String: String]?] = Dictionary(
                    uniqueKeysWithValues: targetFamilies.map { family in
                        let url = resourcesDir.appendingPathComponent(family.fileName)
                        let decoded = (try? Data(contentsOf: url)).flatMap {
                            try? JSONDecoder().decode([String: String].self, from: $0)
                        }
                        return (family, decoded)
                    })
                var recordedByFamily: [ScreenshotFamily: [String: String]] = [:]
                try await ScreenshotCapture.record {
                    let actual = try await captureSurfaces(
                        expected: [:],
                        recording: true,
                        orderedFamilies: selectedFamilies,
                        runMountedCountdown: false)
                    let grouped = try ScreenshotFamily.partition(actual, allowedFamilies: targetSet)
                    recordedByFamily = grouped
                    return targetFamilies.map { family in
                        (
                            url: resourcesDir.appendingPathComponent(family.fileName),
                            manifest: grouped[family] ?? [:]
                        )
                    }
                }
                let stale = ScreenshotFamily.staleOverrides(
                    recordedByFamily: recordedByFamily,
                    priorByFamily: priorByFamily,
                    overrides: overrides)
                if !stale.isEmpty {
                    throw ScreenshotError.staleOverrides(stale)
                }
            } else if let shard {
                let expected = try loadManifest(overrides: overrides)
                let slice = Self.shardKeys(expected.keys, index: shard.index, count: shard.count)
                let actual = try await captureSurfaces(expected: expected, recording: false) { key in
                    expected[key] == nil ? shard.index == 0 : slice.contains(key)
                }
                #expect(Set(actual.keys).intersection(expected.keys) == slice)
                if shard.index == 0 {
                    expectWholeMatrix(expected)
                }
            } else if let selectedFamilies {
                _ = try loadManifest(overrides: [:])
                let expected = try loadManifest(families: selectedFamilies, overrides: overrides)
                let actual = try await captureSurfaces(
                    expected: expected,
                    recording: false,
                    orderedFamilies: selectedFamilies,
                    runMountedCountdown: false)
                let extraExpected = Set(expected.keys).subtracting(actual.keys).sorted()
                #expect(
                    extraExpected.isEmpty,
                    "Recorded digest keys not rendered by selected families: \(extraExpected.joined(separator: ", "))")
                #expect(actual.count == expected.count)
            } else {
                let expected = try loadManifest(overrides: overrides)
                let actual = try await captureSurfaces(expected: expected, recording: false)
                #expect(actual.count == expected.count)
                expectWholeMatrix(actual)
            }
        }

        private func expectWholeMatrix(_ digests: [String: String]) {
            #expect(digests.count == Self.smokeKeys.count)
            #expect(Set(digests.values).count == digests.count)
        }

        @Test func insertingASurfaceUnderAnAssistiveClientDoesNotRecurse() async throws {
            guard let timeZone = TimeZone(secondsFromGMT: 0) else { throw ScreenshotError.missingGMT }
            let environment = ProcessInfo.processInfo.environment
            let shard = try ScreenshotShard.parse(environment["FREESIDE_SCREENSHOT_SHARD"])
            let selectedFamilies = try ScreenshotFamily.parseSelection(
                environment["FREESIDE_SCREENSHOT_FAMILY"])
            if shard != nil, selectedFamilies != nil {
                throw ScreenshotError.familyAndShardConflict
            }
            let clock = ContinuousClock()
            let fixturesStarted = clock.now
            let allSurfaces = try await insertionSurfaces()
            let fixtures = fixturesStarted.duration(to: clock.now)
            let tracing = environment["FREESIDE_SCREENSHOT_TRACE"] == "1"
            var totals = InsertionTotals()
            let surfaces: [Surface]
            if let selectedFamilies {
                let allowed = Set(selectedFamilies)
                surfaces = try allSurfaces.filter {
                    allowed.contains(try ScreenshotFamily.family(ofSurface: $0.name))
                }
            } else {
                surfaces = allSurfaces
            }
            let slice = shard.map {
                Self.shardKeys(surfaces.map(\.name), index: $0.index, count: $0.count)
            }
            var inserted: Set<String> = []
            var recursing: [String: [String]] = [:]
            for surface in surfaces where slice?.contains(surface.name) ?? true {
                inserted.insert(surface.name)
                let width = surface.width ?? canvasWidth
                let buildStarted = clock.now
                let built = try surface.makeView()
                let build = buildStarted.duration(to: clock.now)
                let view =
                    built
                    .environment(\.locale, Locale(identifier: "en_US_POSIX"))
                    .environment(\.calendar, Calendar(identifier: .gregorian))
                    .environment(\.timeZone, timeZone)
                    .environment(\.pinnedNow, screenshotNow)
                    .transformEnvironment(\.horizontalSizeClass) { if width <= 430 { $0 = .compact } }
                let probeStarted = clock.now
                let measurement = try AccessibilityInsertionProbe.measuredInsertion(of: view, width: width)
                let probe = probeStarted.duration(to: clock.now)
                var one = InsertionTotals()
                one.add(build: build, probe: probe, measurement)
                totals.add(build: build, probe: probe, measurement)
                if tracing { print("INSERTION_SURFACE \(surface.name) \(one.summary)") }
                if !measurement.recursing.isEmpty { recursing[surface.name] = measurement.recursing }
            }
            let selection = shard.map { "\($0.index)/\($0.count)" } ?? "all"
            print(
                "INSERTION_SUMMARY slice=\(selection) surfaces=\(inserted.count) fixtures=\(InsertionTotals.seconds(fixtures)) \(totals.summary)"
            )
            if let shard, let slice {
                #expect(inserted == slice)
                #expect(!inserted.isEmpty, "slice \(shard.index)/\(shard.count) inserted no surface")
            }
            #expect(recursing.isEmpty, "label lookups recursed on: \(recursing)")
        }

        private struct InsertionTotals {
            var build = Duration.zero
            var setup = Duration.zero
            var activation = Duration.zero
            var settle = Duration.zero
            var walk = Duration.zero
            var teardown = Duration.zero
            var nodes = 0

            mutating func add(build: Duration, probe: Duration, _ measurement: AccessibilityInsertionProbe.Measurement)
            {
                self.build += build
                setup += measurement.setup
                activation += measurement.activation
                settle += measurement.settle
                walk += measurement.walk
                teardown += probe - measurement.setup - measurement.activation - measurement.settle - measurement.walk
                nodes += measurement.nodes
            }

            var summary: String {
                "build=\(Self.seconds(build)) setup=\(Self.seconds(setup)) activation=\(Self.seconds(activation)) settle=\(Self.seconds(settle)) walk=\(Self.seconds(walk)) teardown=\(Self.seconds(teardown)) nodes=\(nodes)"
            }

            static func seconds(_ duration: Duration) -> String {
                let (whole, fraction) = duration.components
                return String(format: "%.3f", Double(whole) + Double(fraction) / 1e18)
            }
        }

        private func insertionSurfaces() async throws -> [Surface] {
            try await makeSurfaces(at: .large).filter { $0.colorScheme == .light }
        }

        private func captureSurfaces(
            expected: [String: String],
            recording: Bool,
            orderedFamilies: [ScreenshotFamily]? = nil,
            runMountedCountdown: Bool = true,
            rendersKey: (String) -> Bool = { _ in true }
        ) async throws -> [String: String] {
            var actual: [String: String] = [:]
            let allowedFamilies = orderedFamilies.map(Set.init)

            for size in textSizes where Self.smokeSizeNames.contains(size.name) {
                let suffix = "-\(size.name)"
                let sizeKeys = Self.smokeKeys.filter { $0.hasSuffix(suffix) }
                let hasMatchingKey = try sizeKeys.contains { key in
                    guard rendersKey(key) else { return false }
                    guard let allowedFamilies else { return true }
                    return allowedFamilies.contains(try ScreenshotFamily.family(ofKey: key))
                }
                guard hasMatchingKey else { continue }

                try await FreesideFont.$screenshotDynamicTypeSize.withValue(size.value) {
                    let primary = try await makeSurfaces(at: size.value).filter {
                        Self.smokeKeys.contains("\($0.name)\(suffix)")
                    }
                    let supplementals = [
                        try await makeUnavailableAttachmentSurface(at: size.value),
                        try await makeImageAttachmentSurface(at: size.value),
                    ].filter {
                        Self.smokeKeys.contains("\($0.name)\(suffix)")
                    }

                    struct RenderItem {
                        let surface: Surface
                        let key: String
                        let family: ScreenshotFamily
                        let isSupplemental: Bool
                    }

                    var items: [RenderItem] = []
                    items.reserveCapacity(primary.count + supplementals.count)
                    for surface in primary {
                        let family = try ScreenshotFamily.family(ofSurface: surface.name)
                        items.append(
                            RenderItem(
                                surface: surface, key: "\(surface.name)-\(size.name)",
                                family: family, isSupplemental: false))
                    }
                    for surface in supplementals {
                        let family = try ScreenshotFamily.family(ofSurface: surface.name)
                        items.append(
                            RenderItem(
                                surface: surface, key: "\(surface.name)-\(size.name)",
                                family: family, isSupplemental: true))
                    }

                    let orderedItems: [RenderItem]
                    if let orderedFamilies {
                        var byFamily: [ScreenshotFamily: [RenderItem]] = [:]
                        for item in items where allowedFamilies?.contains(item.family) ?? true {
                            byFamily[item.family, default: []].append(item)
                        }
                        orderedItems = orderedFamilies.flatMap { byFamily[$0] ?? [] }
                    } else {
                        orderedItems = items
                    }

                    for item in orderedItems {
                        guard rendersKey(item.key) else { continue }
                        let image: CGImage
                        if item.isSupplemental {
                            image = try await render(
                                try item.surface.makeView(),
                                at: size.value,
                                width: item.surface.width ?? canvasWidth,
                                colorScheme: item.surface.colorScheme,
                                key: item.key)
                        } else {
                            image = try await render(
                                try item.surface.makeView(),
                                at: size.value,
                                width: item.surface.width ?? canvasWidth,
                                colorScheme: item.surface.colorScheme,
                                contrast: item.surface.contrast,
                                nativeAppearance: item.surface.nativeAppearance,
                                key: item.key)
                        }
                        actual[item.key] = try digest(image)
                        if ProcessInfo.processInfo.environment["FREESIDE_DUMP_SCREENSHOTS"] == "1" {
                            _ = try dump(image, named: item.key)
                        }
                        if !recording, expected[item.key] != actual[item.key] {
                            let dump = try dump(image, named: item.key)
                            let expectedDigest = expected[item.key] ?? "missing"
                            let actualDigest = actual[item.key] ?? "missing"
                            Issue.record(
                                "Screenshot mismatch for \(item.key): expected \(expectedDigest), got \(actualDigest); inspect \(dump.path) and record only after review."
                            )
                        }
                        if !item.isSupplemental {
                            await Task.yield()
                        }
                    }
                }
            }

            if runMountedCountdown {
                guard
                    let pairingRepetitions = Int(
                        ProcessInfo.processInfo.environment["FREESIDE_PAIRING_PROBE_REPETITIONS"] ?? "1"),
                    pairingRepetitions > 0
                else { throw ScreenshotError.invalidDiagnosticSelection }
                for repetition in 0..<pairingRepetitions {
                    if pairingRepetitions > 1 { print("PAIRING_PROBE repetition=\(repetition + 1)") }
                    for remaining in [30.0, 270.0, 330.0, 870.0] {
                        try mountedTimelineMatchesWallClock(remaining: remaining)
                    }
                }
            }

            return actual
        }

        @Test func probeScreenshotDeterminism() async throws {
            let environment = ProcessInfo.processInfo.environment
            guard let selection = environment["FREESIDE_SCREENSHOT_PROBE_KEYS"] else { return }
            guard environment["FREESIDE_RECORD_SCREENSHOTS"] != "1" else {
                throw ScreenshotError.diagnosticRecordingRefused
            }
            _ = FreesideFont.registration
            let keys = Set(selection.split(separator: ",").map(String.init))
            var found: Set<String> = []
            let mode = environment["FREESIDE_SCREENSHOT_PROBE_MODE"] ?? "selected"
            let probeContrast = environment["FREESIDE_SCREENSHOT_PROBE_CONTRAST"].flatMap(
                LaunchInputs.Contrast.init(rawValue:))
            if environment["FREESIDE_SCREENSHOT_PROBE_CONTRAST"] != nil, probeContrast == nil {
                throw ScreenshotError.invalidDiagnosticSelection
            }
            guard let repetitions = Int(environment["FREESIDE_SCREENSHOT_PROBE_REPETITIONS"] ?? "1"), repetitions > 0
            else {
                throw ScreenshotError.invalidDiagnosticSelection
            }
            guard ["selected", "reverse", "construct", "render", "prefix", "contrast"].contains(mode) else {
                throw ScreenshotError.invalidDiagnosticSelection
            }
            for size in textSizes where keys.contains(where: { $0.hasSuffix("-\(size.name)") }) {
                try await FreesideFont.$screenshotDynamicTypeSize.withValue(size.value) {
                    let surfaces = try await makeSurfaces(at: size.value)
                    let extras: [Surface]
                    if mode == "prefix" {
                        extras = Array(surfaces.prefix { !keys.contains("\($0.name)-\(size.name)") })
                    } else {
                        extras = mode == "construct" || mode == "render" ? try await makeSurfaces(at: size.value) : []
                    }
                    let extraViews = try extras.map { try $0.makeView() }
                    if mode == "render" || mode == "prefix" {
                        for (surface, view) in zip(extras, extraViews) {
                            _ = try await render(
                                view, at: size.value, width: surface.width ?? canvasWidth,
                                colorScheme: surface.colorScheme, contrast: surface.contrast,
                                nativeAppearance: surface.nativeAppearance,
                                key: "extra-\(surface.name)-\(size.name)")
                        }
                    }
                    let selected = surfaces.filter { keys.contains("\($0.name)-\(size.name)") }
                    for surface in mode == "reverse" ? Array(selected.reversed()) : selected {
                        let key = "\(surface.name)-\(size.name)"
                        let view = try surface.makeView()
                        var firstDigest: String?
                        for repetition in 0..<repetitions {
                            if mode == "contrast" {
                                _ = try await render(
                                    view, at: size.value, width: surface.width ?? canvasWidth,
                                    colorScheme: surface.colorScheme, contrast: .increased,
                                    nativeAppearance: surface.nativeAppearance, key: "increased-\(key)")
                            }
                            let image = try await render(
                                view, at: size.value, width: surface.width ?? canvasWidth,
                                colorScheme: surface.colorScheme, contrast: probeContrast ?? surface.contrast,
                                nativeAppearance: surface.nativeAppearance, key: key)
                            let actual = try digest(image)
                            print("SCREENSHOT_RESULT \(key) \(image.width)x\(image.height) \(actual)")
                            if let firstDigest {
                                #expect(actual == firstDigest, "\(key), repetition \(repetition + 1)")
                            } else {
                                firstDigest = actual
                            }
                            _ = try dump(image, named: repetitions == 1 ? key : "\(key)-repeat-\(repetition + 1)")
                        }
                        found.insert(key)
                    }
                    withExtendedLifetime(extraViews) {}
                }
            }
            guard found == keys, !found.isEmpty else {
                throw ScreenshotError.invalidDiagnosticSelection
            }
        }

        @Test func recordingIsRefusedOnAHostedRunner() throws {
            try validateRecordingHost(hosted: false)
            #expect(throws: ScreenshotError.self) {
                try validateRecordingHost(hosted: true)
            }
        }

        @Test func explicitContrastReachesCaptureWithoutPersistentWrites() async throws {
            let prior = UserDefaults.standard.object(forKey: "FreesideContrast") as? String
            for nativeAppearance in [false, true] {
                let view = AnyView(Color.rule.frame(height: 8))
                let standard = try await render(
                    view, at: .large, width: 8, colorScheme: .light,
                    contrast: .standard, nativeAppearance: nativeAppearance)
                let increased = try await render(
                    view, at: .large, width: 8, colorScheme: .light,
                    contrast: .increased, nativeAppearance: nativeAppearance)
                #expect(try digest(standard) != digest(increased))
                await #expect(throws: ScreenshotCapture.Failure.self) {
                    _ = try await render(
                        view, at: .large, width: 0, colorScheme: .light,
                        contrast: .increased, nativeAppearance: nativeAppearance)
                }
                #expect(LaunchInputs.screenshotIncreasedContrast == nil)
                #expect(UserDefaults.standard.object(forKey: "FreesideContrast") as? String == prior)
            }
        }

        @Test func recordingRequiresTheDesignatedBaselineOperatingSystem() throws {
            try validateRecordingOperatingSystem(
                "macOS-27.2", baselineKey: "macOS-27.2")
            #expect(throws: ScreenshotError.self) {
                try validateRecordingOperatingSystem(
                    "macOS-26.7", baselineKey: "macOS-27.2")
            }
        }

        @Test func matrixSizesCoverEveryLayoutBreakpointButRepeatNone() async throws {
            #expect(Self.smokeKeys.count <= 40)
            let sizeNames = Set(textSizes.map(\.name))
            for key in Self.smokeKeys {
                let suffix = try #require(key.split(separator: "-").last.map(String.init))
                #expect(sizeNames.contains(suffix), "\(key) has unknown text size suffix")
            }
            #expect(Self.smokeSizeNames == ["large", "xxxlarge", "ax1", "ax5"])
            #expect(Self.smokeSizeNames.isDisjoint(with: ["xsmall", "ax3"]))
            let smokeSurfaceNames = Set(
                Self.smokeKeys.compactMap { key -> String? in
                    guard let dash = key.lastIndex(of: "-") else { return nil }
                    return String(key[..<dash])
                })
            let smokeSurfaces = try await makeSurfaces(at: .large).filter {
                smokeSurfaceNames.contains($0.name)
            }
            #expect(smokeSurfaces.contains { $0.colorScheme == .light })
            #expect(smokeSurfaces.contains { $0.colorScheme == .dark })
            #expect(smokeSurfaces.contains { ($0.width ?? canvasWidth) <= 430 })
            #expect(smokeSurfaces.contains { ($0.width ?? canvasWidth) > 430 })
            #expect(Self.smokeKeys.contains("tasks-names-light-standard-large"))
            #expect(Self.smokeKeys.contains("tasks-names-light-increased-large"))
        }

        @Test func digestFilesResolveAndAMissingOneFailsLoudly() throws {
            #expect(!(try loadManifest(overrides: try loadOverrides()).isEmpty))
            #expect(throws: ScreenshotError.self) {
                try digestFileURL(named: "NoSuchDigestFile")
            }
        }

        @Test func everyMatrixSurfaceBelongsToOneFamilyAndFamilyFilesCoverTheMatrix() async throws {
            let names = ScreenshotFamily.all.map(\.name)
            #expect(Set(names).count == names.count, "duplicate family names in ScreenshotFamily.all")
            let allPrefixes = ScreenshotFamily.all.flatMap(\.prefixes)
            #expect(Set(allPrefixes).count == allPrefixes.count, "duplicate prefixes in ScreenshotFamily.all")
            try verifyBundleHasNoUnknownFamilyFiles()

            let primary = try await makeSurfaces(at: .large)
            let supplementals = [
                try await makeUnavailableAttachmentSurface(at: .large),
                try await makeImageAttachmentSurface(at: .large),
            ]
            var surfaceNames: Set<String> = []
            for surface in primary + supplementals {
                _ = try ScreenshotFamily.family(ofSurface: surface.name)
                surfaceNames.insert(surface.name)
            }
            let validSizeNames = Set(textSizes.map(\.name))
            for key in Self.smokeKeys {
                let dash = try #require(key.lastIndex(of: "-"), "\(key) lacks a text-size suffix")
                let surfaceName = String(key[..<dash])
                let sizeName = String(key[key.index(after: dash)...])
                #expect(surfaceNames.contains(surfaceName), "\(key) names no surface")
                #expect(validSizeNames.contains(sizeName), "\(key) names no valid text size")
            }

            var seenKeys: Set<String> = []
            for family in ScreenshotFamily.all {
                let familyKeys = Set(try loadManifest(families: [family], overrides: [:]).keys)
                #expect(!familyKeys.isEmpty, "family '\(family.name)' has no recorded keys")
                #expect(seenKeys.isDisjoint(with: familyKeys), "family '\(family.name)' shares keys with another file")
                seenKeys.formUnion(familyKeys)
            }
            #expect(seenKeys == Self.smokeKeys)
        }

        @Test func familyValidationRejectsUnclassifiedAmbiguousMisplacedDuplicateAndUnknownFiles() throws {
            do {
                _ = try ScreenshotFamily.family(ofSurface: "unlisted-new-surface")
                Issue.record("An unclassified surface must fail")
            } catch let error as ScreenshotFamilyError {
                #expect(error == .unclassifiedSurface("unlisted-new-surface"))
                #expect(error.description.contains("ScreenshotFamily.all"))
            }

            let overlapping = [
                ScreenshotFamily(name: "alpha", prefixes: ["shared"]),
                ScreenshotFamily(name: "beta", prefixes: ["shared"]),
            ]
            #expect(throws: ScreenshotFamilyError.ambiguousSurface("shared-card", families: ["alpha", "beta"])) {
                try ScreenshotFamily.family(ofSurface: "shared-card", in: overlapping)
            }

            let alpha = ScreenshotFamily(name: "alpha", prefixes: ["alpha"])
            let beta = ScreenshotFamily(name: "beta", prefixes: ["beta"])
            #expect(
                throws: ScreenshotFamilyError.misplacedDigestKey(
                    key: "beta-card-large", expectedFamily: "beta", actualFile: "ScreenshotDigests-alpha.json")
            ) {
                try ScreenshotFamily.mergeDecodedFiles(
                    [(family: alpha, digests: ["beta-card-large": "deadbeef"])],
                    in: [alpha, beta])
            }
            #expect(
                throws: ScreenshotFamilyError.duplicateDigestKey(
                    key: "alpha-card-large",
                    files: ["ScreenshotDigests-alpha.json", "ScreenshotDigests-alpha.json"])
            ) {
                try ScreenshotFamily.mergeDecodedFiles(
                    [
                        (family: alpha, digests: ["alpha-card-large": "aaa"]),
                        (family: alpha, digests: ["alpha-card-large": "bbb"]),
                    ],
                    in: [alpha, beta])
            }
            #expect(throws: ScreenshotFamilyError.unknownDigestFile("ScreenshotDigests-stray.json")) {
                try ScreenshotFamily.validateResourceFileNames(
                    ["ScreenshotDigests-alpha.json", "ScreenshotDigests-stray.json", "ScreenshotDigestOverrides.json"],
                    in: [alpha, beta])
            }

            let readersControls = try #require(ScreenshotFamily.byName["readers-controls"])
            #expect(throws: ScreenshotFamilyError.unclassifiedSurface("unlisted-override-large")) {
                try loadManifest(
                    families: [readersControls],
                    overrides: [operatingSystemKey: ["unlisted-override-large": "deadbeef"]],
                    hosted: true)
            }
            let scoped = try loadManifest(
                families: [readersControls],
                overrides: [
                    operatingSystemKey: [
                        "choice-list-large": "override-readers",
                        "unified-list-large": "override-inbox",
                    ]
                ],
                hosted: true)
            #expect(scoped["choice-list-large"] == "override-readers")
            #expect(scoped["unified-list-large"] == nil)
        }

        @Test func familySelectionParsesValidListsAndRejectsEmptyOrUnknown() throws {
            #expect(try ScreenshotFamily.parseSelection(nil) == nil)
            let first = try #require(ScreenshotFamily.byName["inbox-list"])
            let second = try #require(ScreenshotFamily.byName["composers"])
            #expect(try ScreenshotFamily.parseSelection("inbox-list") == [first])
            #expect(try ScreenshotFamily.parseSelection("composers,inbox-list,composers") == [second, first])
            for invalid in ["", " ", "no-such-family", "inbox-list,", ",inbox-list", "inbox-list,,composers"] {
                #expect(throws: ScreenshotFamilyError.self) {
                    try ScreenshotFamily.parseSelection(invalid)
                }
            }
        }

        @Test func staleOverrideCheckFlagsChangedAndUnreadableOverriddenKeys() throws {
            let alpha = ScreenshotFamily(name: "alpha", prefixes: ["alpha"])
            let beta = ScreenshotFamily(name: "beta", prefixes: ["beta"])
            let overrides = [
                "macOS-27.2": [
                    "alpha-unchanged-large": "runner-1",
                    "alpha-changed-large": "runner-2",
                    "alpha-removed-large": "runner-3",
                    "beta-conflicted-large": "runner-4",
                ],
                "macOS-26.7": [
                    "alpha-changed-large": "runner-old"
                ],
            ]
            let stale = ScreenshotFamily.staleOverrides(
                recordedByFamily: [
                    alpha: ["alpha-unchanged-large": "same", "alpha-changed-large": "new"],
                    beta: ["beta-conflicted-large": "fresh"],
                ],
                priorByFamily: [
                    alpha: [
                        "alpha-unchanged-large": "same",
                        "alpha-changed-large": "old",
                        "alpha-removed-large": "gone",
                    ],
                    beta: nil,
                ],
                overrides: overrides)
            #expect(
                stale == [
                    .init(key: "alpha-changed-large", operatingSystems: ["macOS-26.7", "macOS-27.2"]),
                    .init(key: "alpha-removed-large", operatingSystems: ["macOS-27.2"]),
                    .init(key: "beta-conflicted-large", operatingSystems: ["macOS-27.2"]),
                ])
            let message = ScreenshotError.staleOverrides(stale).description
            #expect(message.contains("alpha-changed-large"))
            #expect(message.contains("screenshot-mismatches"))
            #expect(message.contains("app/README.md"))
            #expect(
                ScreenshotFamily.staleOverrides(
                    recordedByFamily: [alpha: ["alpha-changed-large": "new"]],
                    priorByFamily: [alpha: ["alpha-changed-large": "old"]],
                    overrides: [:]
                ).isEmpty)
        }

        @Test func shardsPartitionTheManifest() throws {
            let keys = Set(try loadManifest(overrides: [:]).keys)
            for count in [2, 3] {
                let slices = (0..<count).map { Self.shardKeys(keys, index: $0, count: count) }
                #expect(slices.reduce(into: Set<String>()) { $0.formUnion($1) } == keys)
                for first in slices.indices {
                    for second in slices.indices where second > first {
                        #expect(slices[first].isDisjoint(with: slices[second]))
                    }
                }
                let sizes = slices.map(\.count)
                #expect(try #require(sizes.max()) - (try #require(sizes.min())) <= 1)
            }
            for malformed in ["3/3", "a/b", "0/0", "1", "-1/3", "0/1/2", "/3", ""] {
                #expect(throws: ScreenshotError.self) { try ScreenshotShard.parse(malformed) }
            }
            #expect(try ScreenshotShard.parse(nil) == nil)
            #expect(try ScreenshotShard.parse("0/1") == ScreenshotShard(index: 0, count: 1))
            #expect(try ScreenshotShard.parse("2/3") == ScreenshotShard(index: 2, count: 3))
        }

        @Test func shardsPartitionTheInsertionPass() async throws {
            let surfaces = try await insertionSurfaces()
            let names = Set(surfaces.map(\.name))
            #expect(!names.isEmpty)
            #expect(names.count == surfaces.count, "two light surfaces share a name")
            for count in [2, 3] {
                let slices = (0..<count).map { Self.shardKeys(names, index: $0, count: count) }
                #expect(slices.reduce(into: Set<String>()) { $0.formUnion($1) } == names)
                for first in slices.indices {
                    for second in slices.indices where second > first {
                        #expect(slices[first].isDisjoint(with: slices[second]))
                    }
                }
                let sizes = slices.map(\.count)
                #expect(try #require(sizes.max()) - (try #require(sizes.min())) <= 1)
            }
        }

        @Test func dumpDirectoryIsolatesDefaultRunsAndHonorsOverride() {
            let temporaryDirectory = URL(
                fileURLWithPath: "/tmp/freeside-test-tmp", isDirectory: true)
            let override = "/tmp/freeside-explicit-output"
            #expect(
                Self.dumpDirectory(
                    environment: ["FREESIDE_SCREENSHOT_OUTPUT": override],
                    temporaryDirectory: temporaryDirectory,
                    runID: "1700000000-101"
                ) == URL(fileURLWithPath: override, isDirectory: true))

            let first = Self.dumpDirectory(
                environment: [:],
                temporaryDirectory: temporaryDirectory,
                runID: "1700000000-101")
            let second = Self.dumpDirectory(
                environment: [:],
                temporaryDirectory: temporaryDirectory,
                runID: "1700000000-202")
            #expect(
                first
                    == temporaryDirectory
                    .appendingPathComponent("freeside-screenshot-regressions", isDirectory: true)
                    .appendingPathComponent("1700000000-101", isDirectory: true))
            #expect(first != second)
            #expect(!Self.dumpRunID.isEmpty)
        }

        private func preloadReferences(
            _ item: Components.Schemas.AttentionItem,
            into store: InboxStore,
            withoutBytesFor absent: Set<String> = []
        ) async {
            let attachments = AttentionFixtures.defaultAttachments().filter { !absent.contains($0.key) }
            func reference(
                _ metadata: Components.Schemas.EvidenceMetadata,
                digest: String
            ) -> AttachmentReference {
                var metadata = metadata
                metadata.availability = attachments[digest] != nil ? .available : .bytes_absent
                return AttachmentReference(metadata)
            }
            for artifact in item.evidence_snapshot {
                await store.attachments.load(
                    artifact.digest,
                    reference: reference(artifact.metadata, digest: artifact.digest))
            }
            for claim in item.agent_claims where claim.text == nil {
                await store.attachments.load(
                    claim.digest, reference: reference(claim.metadata, digest: claim.digest))
            }
        }

        private func validatedDecision(
            _ snapshot: Components.Schemas.AttentionItemSnapshot,
            drawing drawn: [Components.Schemas.AttentionItem] = []
        ) async -> (store: InboxStore, model: DecisionModel) {
            let store = InboxStore(client: APIClientFactory.mock(server: MockServer(items: [snapshot])))
            store.replaceAll(with: [snapshot])
            store.replaceAllConversations(with: AttentionFixtures.defaultConversations())
            for item in [snapshot.item] + drawn {
                await preloadReferences(item, into: store)
            }
            let model = DecisionModel(store: store, itemID: snapshot.item.id)
            await model.validate()
            await model.refreshActionSurface()
            #expect(model.actionsEnabled, "\(snapshot.item.id) draws its actions disabled")
            return (store, model)
        }

        private func screenshotNavigation(selecting itemID: String?) -> NavigationModel {
            let navigation = NavigationModel(
                launchInputs: LaunchInputs(colorSchemeRaw: nil, selectionRaw: nil))
            if let itemID { navigation.route(to: .attentionItem(itemID)) }
            return navigation
        }

        private func screenshotDraft(
            source: String, choices: [NewTaskSheet.Role: AgentChoiceDisplay.Selection] = [:],
            agentsOpen: Bool = false, attachments: TaskAttachmentDraft = TaskAttachmentDraft()
        ) -> NewTaskDraftStore {
            let store = NewTaskDraftStore(deploymentID: "mock", deviceID: "screenshot")
            store.draft.source = source
            store.draft.choices = choices
            store.draft.agentsOpen = agentsOpen
            store.draft.attachments = attachments
            return store
        }

        private func restoredScreenshotDraft(
            source: String, choices: [NewTaskSheet.Role: AgentChoiceDisplay.Selection]
        ) throws -> NewTaskDraftStore {
            let directory = FileManager.default.temporaryDirectory
                .appendingPathComponent("FreesideScreenshotDraft-\(UUID().uuidString)")
            let writer = NewTaskDraftStore(deploymentID: "mock", deviceID: "screenshot", directory: directory)
            writer.draft.source = source
            writer.draft.choices = choices
            _ = writer.draft.attachments.add(
                name: "Layout bug.png", claimedMediaType: "image/png", bytes: AttentionFixtures.fixtureImagePNG)
            let restored = NewTaskDraftStore(deploymentID: "mock", deviceID: "screenshot", directory: directory)
            try #require(restored.attachmentsDroppedAtRelaunch)
            return restored
        }

        private func screenshotListPreferences(expanded: Bool = false) throws -> ListSectionPreferences {
            let defaults = try #require(UserDefaults(suiteName: "FreesideScreenshotList-\(UUID().uuidString)"))
            let preferences = ListSectionPreferences(defaults: defaults)
            preferences.workingExpanded = expanded
            preferences.finishedExpanded = expanded
            return preferences
        }

        private static let listTaskItemIDs: Set<String> = [
            "item-spec_approval", "item-review_contradiction", "item-review_configuration",
        ]

        private func unifiedListSurfaces(
            inbox: [Components.Schemas.AttentionItemSnapshot],
            tasks: [Components.Schemas.TaskSnapshot],
            runs: [Components.Schemas.RunSnapshot]
        ) throws -> [Surface] {
            let store = InboxStore(client: APIClientFactory.mock(server: MockServer()))
            store.replaceAll(
                with: inbox.map { snapshot in
                    var snapshot = snapshot
                    if Self.listTaskItemIDs.contains(snapshot.item.id) {
                        snapshot.item.subject = .task(
                            .init(
                                subject_type: .task, subject_id: TaskFixtures.retryTaskID,
                                task_id: TaskFixtures.retryTaskID))
                    }
                    return snapshot
                })
            var published = Dictionary(
                uniqueKeysWithValues: TaskFixtures.defaultTimelines().map { ($0.task_id, $0) }
            ).filter { [TaskFixtures.retryTaskID, "task-campaign-freeside-ready"].contains($0.key) }
            for (id, number) in [(TaskFixtures.retryTaskID, 731), ("task-campaign-freeside-ready", 662)] {
                published[id]?.events.insert(
                    .init(kind: .pr_opened, recorded_at: screenshotNow, pr_number: number), at: 0)
            }
            func list(
                _ store: InboxStore, expanded: Bool = false, draftStore: NewTaskDraftStore? = nil
            ) throws -> AnyView {
                try AnyView(
                    UnifiedListView(
                        store: store, tasks: tasks, runs: runs, taskTimelines: published,
                        navigation: screenshotNavigation(selecting: "item-spec_approval"),
                        preferences: screenshotListPreferences(expanded: expanded),
                        draftStore: draftStore
                    ).screenshotContent(now: screenshotNow))
            }
            let selected = screenshotNavigation(selecting: "item-spec_approval")
            let workStatus = screenshotNavigation(selecting: nil)
            workStatus.route(to: .workStatus)
            func foot(
                _ name: String, _ colorScheme: ColorScheme, navigation: NavigationModel, showsWorkStatus: Bool
            ) throws -> Surface {
                let preferences = try screenshotListPreferences()
                return Surface(
                    name: name, width: 320, colorScheme: colorScheme,
                    view: AnyView(
                        VStack(spacing: 0) {
                            UnifiedListView(
                                store: store, tasks: tasks, runs: runs, taskTimelines: published,
                                navigation: navigation, preferences: preferences
                            ).screenshotContent(now: screenshotNow)
                            SidebarFooter(
                                freshness: .fresh, lastUpdatedAt: .now, showsWorkStatus: showsWorkStatus,
                                listLoaded: true, onOpenSettings: {}, onOpenWorkStatus: {}, onOpenUsage: {},
                                onLeaveWorkStatus: {})
                        }))
            }
            func filteredEmptyList() throws -> AnyView {
                let store = InboxStore(client: APIClientFactory.mock(server: MockServer()))
                store.replaceAll(with: [])
                store.publish(.fresh)
                store.selectProjectFilter("freeside")
                store.selectNarrowing(.position(.notStarted))
                return try AnyView(
                    UnifiedListView(
                        store: store, tasks: tasks, navigation: screenshotNavigation(selecting: nil),
                        preferences: screenshotListPreferences(), drawsFilteredEmpty: true,
                        lastUpdatedAt: screenshotNow
                    ).screenshotContent(now: screenshotNow, sidebarHeight: 480))
            }
            let draft = screenshotDraft(
                source: "Add a /health endpoint returning the daemon version and uptime, with a test.\nKeep it cheap.")
            draft.draft.projectID = "freeside"
            var surfaces: [Surface] = []
            for colorScheme in [ColorScheme.light, .dark] {
                let suffix = colorScheme == .dark ? "-dark" : ""
                surfaces += try [
                    Surface(
                        name: "unified-list" + suffix, width: 320, colorScheme: colorScheme, view: list(store)),
                    Surface(
                        name: "unified-list-working-expanded" + suffix, width: 320, colorScheme: colorScheme,
                        view: list(store, expanded: true)),
                    Surface(
                        name: "unified-list-phone" + suffix, width: 390, colorScheme: colorScheme,
                        view: list(store, expanded: true)),
                    Surface(
                        name: "unified-list-draft" + suffix, width: 320, colorScheme: colorScheme,
                        view: list(store, draftStore: draft)),
                    Surface(
                        name: "unified-list-phone-draft" + suffix, width: 390, colorScheme: colorScheme,
                        view: list(store, draftStore: draft)),
                    Surface(
                        name: "unified-list-keyboard-focus" + suffix, width: 320, colorScheme: colorScheme,
                        view: AnyView(list(store).environment(\.listShowsKeyboardFocus, true))),
                    Surface(
                        name: "unified-list-phone-filtered-empty" + suffix, width: 390, colorScheme: colorScheme,
                        view: filteredEmptyList()),
                    foot("unified-list-foot" + suffix, colorScheme, navigation: selected, showsWorkStatus: false),
                    foot("unified-list-foot-back" + suffix, colorScheme, navigation: workStatus, showsWorkStatus: true),
                    Surface(
                        name: "project-filter-popover" + suffix, width: 288, colorScheme: colorScheme,
                        view: AnyView(
                            ProjectFilterPopover(
                                projects: ["freeside", "freeside-ai/oriole"], offersNoProject: true,
                                selection: "freeside", onCancel: {}, onSelect: { _ in },
                                rendersInteractiveControls: false
                            ).padding(10))),
                ]
            }
            let filtered = InboxStore(client: APIClientFactory.mock(server: MockServer()))
            filtered.replaceAll(with: store.orderedSnapshots)
            filtered.selectProjectFilter("freeside")
            try surfaces.append(
                Surface(name: "unified-list-project-filter", width: 320, view: list(filtered, expanded: true)))
            let clear = InboxStore(client: APIClientFactory.mock(server: MockServer()))
            clear.replaceAll(with: [])
            let finishedOnly = try screenshotListPreferences()
            finishedOnly.finishedExpanded = true
            surfaces.append(
                Surface(
                    name: "unified-list-finished-page", width: 320,
                    view: AnyView(
                        UnifiedListView(
                            store: clear, tasks: tasks, runs: runs,
                            navigation: screenshotNavigation(selecting: nil), preferences: finishedOnly
                        ).screenshotContent(now: screenshotNow, sidebarHeight: 640, finishedLimit: 2))))
            let retries = TaskFixtures.issueRetries().map { snapshot in
                var snapshot = snapshot
                if snapshot.task.lifecycle != .finished { snapshot.task.run_ids = [] }
                return snapshot
            }
            let latestActivity = retries.map(\.task.last_activity_at).max() ?? screenshotNow
            let supersededProposals =
                ["a", "b", "c"].enumerated().map { index, suffix in
                    AttentionFixtures.withdrawnImagePolicyAdoption(
                        id: "item-effect_proposal-adoption-\(suffix)",
                        subjectID: "batch-image-policy-adoption-\(suffix)", after: 600 * Double(index + 1))
                } + [AttentionFixtures.supersededEffectProposal()]
            let superseded = InboxStore(client: APIClientFactory.mock(server: MockServer()))
            superseded.replaceAll(
                with: supersededProposals.enumerated().map { index, proposal in
                    var newer = proposal
                    newer.item.created_at = latestActivity.addingTimeInterval(600 * Double(index + 1))
                    return newer
                } + [AttentionFixtures.expiredPublishBlocked()])
            surfaces.append(
                Surface(
                    name: "unified-list-finished-superseded", width: 320,
                    view: AnyView(
                        UnifiedListView(
                            store: superseded, tasks: retries, runs: runs,
                            navigation: screenshotNavigation(selecting: nil), preferences: finishedOnly
                        ).screenshotContent(now: screenshotNow, sidebarHeight: 400))))
            for colorScheme in [ColorScheme.light, .dark] {
                surfaces.append(
                    Surface(
                        name: "unified-list-finished-issue-retries" + (colorScheme == .dark ? "-dark" : ""),
                        width: 320, colorScheme: colorScheme,
                        view: AnyView(
                            UnifiedListView(
                                store: clear, tasks: retries, runs: runs,
                                navigation: screenshotNavigation(selecting: nil), preferences: finishedOnly
                            ).screenshotContent(now: screenshotNow, sidebarHeight: 320))))
            }
            try surfaces += workStatusSurfaces()
            return surfaces
        }

        private func workStatusSurfaces() throws -> [Surface] {
            let tasks = WorkStatusFixtures.tasks()
            let store = InboxStore(client: APIClientFactory.mock(server: MockServer()))
            store.replaceAll(with: WorkStatusFixtures.openItems())
            let list = UnifiedList(open: store.openSnapshots, closed: [], tasks: tasks, projectFilter: nil)
            let scope = WorkStatusView.ProjectScope(
                projects: list.knownProjects, offersNoProject: list.offersNoProject, onSelect: { _ in })
            func view(projectID: String?, selected: WorkStatus.Position?) -> AnyView {
                AnyView(
                    WorkStatusView(
                        status: WorkStatus(open: store.openSnapshots, tasks: tasks, projectFilter: projectID),
                        projectID: projectID, selected: selected, onSelect: { _ in }, scope: scope,
                        onShowAllTasks: {}
                    ).screenshotContent())
            }
            var surfaces: [Surface] = []
            for colorScheme in [ColorScheme.light, .dark] {
                let suffix = colorScheme == .dark ? "-dark" : ""
                surfaces += [
                    Surface(
                        name: "work-status" + suffix, width: 640, colorScheme: colorScheme,
                        view: view(projectID: nil, selected: .stage("implementation"))),
                    Surface(
                        name: "work-status-phone" + suffix, width: 390, colorScheme: colorScheme,
                        view: view(projectID: nil, selected: nil)),
                ]
            }
            surfaces += [
                Surface(
                    name: "work-status-project-filter", width: 640,
                    view: view(projectID: WorkStatusFixtures.otherProject, selected: nil)),
                Surface(name: "work-status-phone-320", width: 320, view: view(projectID: nil, selected: nil)),
            ]
            let implementation = UnifiedList(
                open: store.openSnapshots, closed: [], tasks: tasks, projectFilter: nil,
                narrowing: .position(.stage("implementation")))
            surfaces.append(
                Surface(
                    name: "work-status-scoped-tasks-phone", width: 390, colorScheme: .dark,
                    view: AnyView(
                        ScopedTasksView(
                            title: WorkStatus.Position.stage("implementation").label,
                            rows: ScopedTasksView.rows(implementation, runs: []), onOpenTask: { _ in }, onClear: {}
                        ).content.background(Color.ground))))
            surfaces.append(
                Surface(
                    name: "work-status-scoped-tasks-phone-320", width: 320,
                    view: AnyView(
                        ScopedTasksView(
                            title: "All Tasks",
                            rows: ScopedTasksView.rows(implementation, runs: []) + [
                                .init(
                                    id: "task-published",
                                    name: .init(text: "Summarize review rounds on the card", source: .agent),
                                    status: "Published · See Review Status")
                            ], onOpenTask: { _ in }, onClear: {}
                        ).content.background(Color.ground))))
            surfaces += try workHoursSurfaces(tasks: tasks, store: store)
            store.selectNarrowing(.position(.held(.usage_pool_exhausted)))
            try surfaces.append(
                Surface(
                    name: "unified-list-position-filter", width: 320,
                    view: AnyView(
                        UnifiedListView(
                            store: store, tasks: tasks, navigation: screenshotNavigation(selecting: nil),
                            preferences: screenshotListPreferences(expanded: true)
                        ).screenshotContent(now: screenshotNow))))
            try surfaces.append(slotFilterSurface(tasks: tasks))
            return surfaces
        }

        private func slotFilterSurface(tasks: [Components.Schemas.TaskSnapshot]) throws -> Surface {
            let store = InboxStore(client: APIClientFactory.mock(server: MockServer()))
            store.replaceAll(with: WorkStatusFixtures.openItems())
            store.selectNarrowing(.waitingForSlot(pool: UsageFixtures.readingPoolID))
            let runs = [
                ("slot-capacity-1", "task-capacity"), ("slot-capacity-2", "task-capacity"),
                ("slot-parallel", "task-parallel"),
            ].map { id, taskID in
                var run = ParkedRunFixtures.run(id, on: UsageFixtures.readingPoolID)
                run.run.task_id = taskID
                return run
            }
            return try Surface(
                name: "unified-list-slot-filter", width: 320,
                view: AnyView(
                    UnifiedListView(
                        store: store, tasks: tasks, runs: runs, navigation: screenshotNavigation(selecting: nil),
                        preferences: screenshotListPreferences(expanded: true)
                    ).screenshotContent(now: screenshotNow)))
        }

        private func workHoursSurfaces(
            tasks: [Components.Schemas.TaskSnapshot], store: InboxStore
        ) throws
            -> [Surface]
        {
            let today = try #require(CalendarDate("2026-08-12"))
            let week = WorkHoursPeriod(endingOn: today)
            func view(
                _ display: WorkHoursModel.Display, period: WorkHoursPeriod = week, selected: String? = nil
            ) -> AnyView {
                AnyView(
                    WorkStatusView(
                        status: WorkStatus(open: store.openSnapshots, tasks: tasks, projectFilter: nil),
                        projectID: nil, selected: nil, onSelect: { _ in }
                    ).screenshotContent(
                        overTime: WorkHoursView(
                            display: display, period: period, canGoLater: period != week,
                            selectedDate: selected.flatMap(CalendarDate.init))))
            }
            func chart(_ hours: Components.Schemas.WorkHours) throws -> WorkHoursModel.Display {
                .loaded(try #require(WorkHoursChart(hours, tasks: tasks)))
            }
            let loaded = try chart(WorkStatusFixtures.workHoursWeek())
            var surfaces: [Surface] = []
            for colorScheme in [ColorScheme.light, .dark] {
                let suffix = colorScheme == .dark ? "-dark" : ""
                surfaces += [
                    Surface(
                        name: "work-status-over-time" + suffix, width: 640, colorScheme: colorScheme,
                        view: view(loaded, selected: "2026-08-10")),
                    Surface(
                        name: "work-status-over-time-phone" + suffix, width: 390, colorScheme: colorScheme,
                        view: view(loaded, selected: "2026-08-09")),
                ]
            }
            let holdHistorySince = try #require(ISO8601DateFormatter().date(from: "2026-08-09T14:00:00Z"))
            surfaces += [
                Surface(
                    name: "work-status-over-time-loading", width: 640,
                    view: view(.loading, period: WorkHoursPeriod(endingOn: today, periodsBack: 1))),
                Surface(
                    name: "work-status-over-time-empty", width: 640,
                    view: view(try chart(WorkStatusFixtures.workHoursWeek(empty: true)))),
                Surface(
                    name: "work-status-over-time-failed", width: 390,
                    view: view(.failed(WorkHoursModel.loadFailureMessage))),
                Surface(
                    name: "work-status-over-time-hold-history", width: 390,
                    view: view(
                        try chart(WorkStatusFixtures.workHoursWeek(holdHistorySince: holdHistorySince)),
                        selected: "2026-08-07")),
                Surface(
                    name: "work-status-over-time-phone-320", width: 320, view: view(loaded, selected: "2026-08-09")),
                Surface(
                    name: "work-status-over-time-proportions", width: 640,
                    view: view(try chart(Self.proportionsWeek()), selected: "2026-08-09")),
                Surface(
                    name: "work-status-over-time-proportions-phone", width: 390,
                    view: view(try chart(Self.proportionsWeek()), selected: "2026-08-09")),
                Surface(
                    name: "work-status-over-time-incomplete", width: 640,
                    view: view(try chart(WorkStatusFixtures.workHoursWeek(skippedRunCount: 2)))),
            ]
            return surfaces
        }

        private static func proportionsWeek() -> Components.Schemas.WorkHours {
            var hours = WorkStatusFixtures.workHoursWeek()
            let figures: [(working: Int64, waiting: Int64, held: Int64, other: Int64)] = [
                (45_000, 0, 60, 0), (3_600, 60, 60, 60), (3_780, 0, 0, 0), (15, 15, 15, 15), (900, 0, 0, 0),
                (0, 0, 0, 0), (903, 2, 2, 44_153),
            ]
            for (index, figure) in figures.enumerated() {
                let elapsed = figure.working + figure.waiting + figure.held + figure.other
                hours.days[index].elapsed_seconds = elapsed
                hours.days[index].agent_working_seconds = figure.working
                hours.days[index].waiting_on_you_seconds = figure.waiting
                hours.days[index].held_seconds = figure.held
                hours.days[index].held_by_reason =
                    figure.held > 0 ? [.init(reason: .usage_pool_exhausted, seconds: figure.held)] : []
                hours.days[index].other_seconds = figure.other
                hours.days[index].tasks =
                    elapsed > 0 ? [.init(task_id: "task-implement", elapsed_seconds: elapsed)] : []
            }
            func sum(_ figure: (Components.Schemas.WorkHoursDay) -> Int64) -> Int64 {
                hours.days.map(figure).reduce(0, +)
            }
            hours.totals.elapsed_seconds = sum(\.elapsed_seconds)
            hours.totals.agent_working_seconds = sum(\.agent_working_seconds)
            hours.totals.waiting_on_you_seconds = sum(\.waiting_on_you_seconds)
            hours.totals.held_seconds = sum(\.held_seconds)
            hours.totals.held_by_reason = [.init(reason: .usage_pool_exhausted, seconds: sum(\.held_seconds))]
            hours.totals.other_seconds = sum(\.other_seconds)
            hours.totals.task_count = 1
            return hours
        }

        private func makeSurfaces(at dynamicTypeSize: DynamicTypeSize) async throws -> [Surface] {
            let server = MockServer()
            let client = APIClientFactory.mock(server: server)
            let inbox = AttentionFixtures.defaultInbox()
            let store = InboxStore(client: client)
            store.replaceAll(with: inbox)
            store.replaceAllConversations(with: AttentionFixtures.defaultConversations())
            for snapshot in inbox {
                await preloadReferences(snapshot.item, into: store)
            }

            var surfaces: [Surface] = []
            let feedback = DecisionFeedbackModel(
                announce: { _ in },
                schedule: { _, _ in Task {} })
            feedback.present(
                .init(
                    itemID: "item-spec_approval",
                    actionLabel: "Approve",
                    resultingStatus: .resolved,
                    at: screenshotNow),
                advance: {})
            surfaces.append(
                Surface(
                    name: "decision-feedback",
                    width: 640,
                    view: AnyView(
                        DecisionFeedbackBanner(feedback: feedback, onView: { _ in }))))
            surfaces.append(
                Surface(
                    name: "decision-feedback-dark",
                    width: 640,
                    colorScheme: .dark,
                    view: AnyView(
                        DecisionFeedbackBanner(feedback: feedback, onView: { _ in }))))
            let attachmentStatesView = await attachmentStates()
            surfaces.append(Surface(name: "attachment-states", width: 480, view: attachmentStatesView))
            surfaces.append(
                Surface(
                    name: "message-composer",
                    width: 720,
                    view: AnyView(
                        MessageComposerSheet(
                            ask: "What should the specification change?",
                            submitLabel: "Request Changes",
                            byteLimit: 8192,
                            rendersInteractiveControls: false,
                            submit: { _, _ in true }))))
            let chosenAnswers: [Components.Schemas.QuestionAnswer] = [
                .init(decision_index: 0, option_label: "Copy to a new table, then switch readers"),
                .init(decision_index: 1, option_label: nil),
            ]
            for (suffix, width) in [("", CGFloat(720)), ("-phone", CGFloat(390))] {
                surfaces.append(
                    Surface(
                        name: "message-composer-question-answers\(suffix)",
                        width: width,
                        view: AnyView(
                            MessageComposerSheet(
                                ask: DecisionDetailView.answerAsk(chosenAnswers),
                                submitLabel: AgentQuestionPresentation.confirmLabel(
                                    .answer_and_retry, answers: chosenAnswers),
                                byteLimit: Components.Schemas.QuestionAnswer.maxNoteBytes,
                                rendersInteractiveControls: false,
                                routeOptions: [.retry_implementation, .revise_specification],
                                choiceLines: AgentQuestionPresentation.choiceLines(chosenAnswers),
                                requiresMessage: AgentQuestionPresentation.needsNote(chosenAnswers),
                                submit: { _, _ in true }))))
            }
            if let previous = AgentQuestionPresentation(AttentionFixtures.previouslyAnsweredQuestion().item),
                let previousAnswers = previous.answers(previous.previousChoices)
            {
                for (suffix, width) in [("", CGFloat(720)), ("-phone", CGFloat(390))] {
                    surfaces.append(
                        Surface(
                            name: "message-composer-previous-answer\(suffix)",
                            width: width,
                            view: AnyView(
                                MessageComposerSheet(
                                    ask: DecisionDetailView.answerAsk(previousAnswers),
                                    submitLabel: AgentQuestionPresentation.confirmLabel(
                                        .answer_and_retry, answers: previousAnswers),
                                    byteLimit: Components.Schemas.QuestionAnswer.maxNoteBytes,
                                    rendersInteractiveControls: false,
                                    choiceLines: AgentQuestionPresentation.choiceLines(previousAnswers),
                                    requiresMessage: AgentQuestionPresentation.needsNote(previousAnswers),
                                    initialMessage: previous.previousNote(previous.previousChoices) ?? "",
                                    submit: { _, _ in true }))))
                }
            }
            surfaces.append(
                Surface(
                    name: "message-composer-phone",
                    width: 390,
                    view: AnyView(
                        MessageComposerSheet(
                            ask: "What should the specification change?",
                            submitLabel: "Request Changes",
                            byteLimit: 8192,
                            rendersInteractiveControls: false,
                            submit: { _, _ in true }))))
            surfaces.append(
                Surface(
                    name: "message-composer-dark",
                    width: 720,
                    colorScheme: .dark,
                    view: AnyView(
                        MessageComposerSheet(
                            ask: "What should the specification change?",
                            submitLabel: "Request Changes",
                            byteLimit: 8192,
                            rendersInteractiveControls: false,
                            submit: { _, _ in true }))))
            surfaces.append(
                Surface(
                    name: "message-composer-phone-dark",
                    width: 390,
                    colorScheme: .dark,
                    view: AnyView(
                        MessageComposerSheet(
                            ask: "What should the specification change?",
                            submitLabel: "Request Changes",
                            byteLimit: 8192,
                            rendersInteractiveControls: false,
                            submit: { _, _ in true }))))

            let discussThread = AttentionFixtures.defaultConversations()[0]
            for (name, width, scheme, drawsThread) in [
                ("discuss-composer", CGFloat(720), ColorScheme.light, true),
                ("discuss-composer-phone", CGFloat(390), ColorScheme.light, true),
                ("discuss-composer-phone-320", CGFloat(320), ColorScheme.light, true),
                ("discuss-composer-dark", CGFloat(720), ColorScheme.dark, true),
                ("discuss-composer-phone-dark", CGFloat(390), ColorScheme.dark, true),
                ("discuss-composer-first", CGFloat(720), ColorScheme.light, false),
            ] {
                surfaces.append(
                    Surface(
                        name: name,
                        width: width,
                        colorScheme: scheme,
                        view: AnyView(
                            MessageComposerSheet(
                                ask: DecisionDetailView.discussAsk(drawsThread ? discussThread : nil),
                                consequence: "The item stays open while the agent replies.",
                                submitLabel: "Send",
                                rendersInteractiveControls: false,
                                thread: drawsThread
                                    ? .init(
                                        snapshot: discussThread, attachments: store.attachments,
                                        loadsAttachments: false, now: screenshotNow)
                                    : nil,
                                submit: { _, _ in true }))))
            }

            var discussAttachments = TaskAttachmentDraft(for: .message)
            _ = discussAttachments.add(
                name: "Layout bug.png", claimedMediaType: "image/png", bytes: AttentionFixtures.fixtureImagePNG)
            _ = discussAttachments.add(
                name: "crash.log", claimedMediaType: "text/plain", bytes: Data(repeating: 0x61, count: 48_213))
            for (name, width, scheme) in [
                ("discuss-composer-attachments", CGFloat(720), ColorScheme.light),
                ("discuss-composer-attachments-phone", CGFloat(390), ColorScheme.light),
                ("discuss-composer-attachments-dark", CGFloat(720), ColorScheme.dark),
                ("discuss-composer-attachments-phone-dark", CGFloat(390), ColorScheme.dark),
            ] {
                surfaces.append(
                    Surface(
                        name: name,
                        width: width,
                        colorScheme: scheme,
                        view: AnyView(
                            MessageComposerSheet(
                                ask: DecisionDetailView.discussAsk(discussThread),
                                consequence: "The item stays open while the agent replies.",
                                submitLabel: "Send",
                                rendersInteractiveControls: false,
                                thread: .init(
                                    snapshot: discussThread, attachments: store.attachments,
                                    loadsAttachments: false, now: screenshotNow),
                                attachments: .constant(discussAttachments),
                                submit: { _, _ in true }))))
            }

            let newTaskProjects = TaskDisplay.knownProjects(in: TaskFixtures.defaultTasks())
            let newTaskCoordinator = SyncCoordinator(
                client: APIClientFactory.mock(server: MockServer()), cache: InMemoryCacheStore())
            await newTaskCoordinator.refresh()
            newTaskCoordinator.store.freshness = .fresh
            let newTaskModel = TaskSubmissionModel(coordinator: newTaskCoordinator)
            let noTreeCoordinator = SyncCoordinator(
                client: APIClientFactory.mock(
                    server: MockServer(routingPolicy: nil, agentCatalog: UsageFixtures.treelessAgentCatalog())),
                cache: InMemoryCacheStore())
            await noTreeCoordinator.refresh()
            noTreeCoordinator.store.freshness = .fresh
            let noTreeModel = TaskSubmissionModel(coordinator: noTreeCoordinator)
            let filledSource =
                "Add a /health endpoint returning the daemon version and uptime, with a test."
            for (name, width, scheme, platform, draftSource) in [
                ("new-task-sheet", CGFloat(720), ColorScheme.light, NewTaskSheet.Platform.mac, ""),
                ("new-task-sheet-filled-dark", CGFloat(720), ColorScheme.dark, .mac, filledSource),
                ("new-task-sheet-phone", CGFloat(390), ColorScheme.light, .phone, ""),
                ("new-task-sheet-phone-filled-dark", CGFloat(390), ColorScheme.dark, .phone, filledSource),
                ("new-task-sheet-dark", CGFloat(720), ColorScheme.dark, .mac, ""),
                ("new-task-sheet-filled", CGFloat(720), ColorScheme.light, .mac, filledSource),
                ("new-task-sheet-phone-dark", CGFloat(390), ColorScheme.dark, .phone, ""),
                ("new-task-sheet-phone-filled", CGFloat(390), ColorScheme.light, .phone, filledSource),
                ("new-task-sheet-phone-filled-320", CGFloat(320), ColorScheme.light, .phone, filledSource),
                ("new-task-sheet-560", CGFloat(560), ColorScheme.light, .mac, ""),
                ("new-task-sheet-filled-560", CGFloat(560), ColorScheme.light, .mac, filledSource),
                ("new-task-sheet-filled-560-dark", CGFloat(560), ColorScheme.dark, .mac, filledSource),
            ] {
                surfaces.append(
                    Surface(
                        name: name,
                        width: width,
                        colorScheme: scheme,
                        view: AnyView(
                            NewTaskSheet(
                                projects: newTaskProjects,
                                model: newTaskModel,
                                draftStore: screenshotDraft(source: draftSource),
                                onSubmitted: { _ in },
                                rendersInteractiveControls: false,
                                platform: platform))))
            }
            let writerAndReviewer: [NewTaskSheet.Role: AgentChoiceDisplay.Selection] = [
                .specifier: UsageFixtures.agentSelection("claude-secondary"),
                .implementer: UsageFixtures.agentSelection("claude-secondary"),
                .remediator: UsageFixtures.agentSelection("claude-secondary"),
                .reviewer: UsageFixtures.agentSelection("claude-primary"),
            ]
            let staleImplementer: [NewTaskSheet.Role: AgentChoiceDisplay.Selection] = [
                .implementer: UsageFixtures.selection(UsageFixtures.readingCollectorID, "claude-retired", "high"),
                .reviewer: UsageFixtures.selection(UsageFixtures.readingCollectorID, "claude-sonnet", "max"),
            ]
            let mixed: [NewTaskSheet.Role: AgentChoiceDisplay.Selection] = [
                .remediator: UsageFixtures.selection(UsageFixtures.readingCollectorID, "claude-opus", "max"),
                .reviewer: UsageFixtures.selection(UsageFixtures.unsupportedCollectorID, "gpt-mini", "harness_default"),
            ]
            for (name, width, scheme, platform, model, choices, open) in [
                ("new-task-sheet-agents", CGFloat(720), ColorScheme.light, .mac, newTaskModel, writerAndReviewer, true),
                (
                    "new-task-sheet-agents-dark", CGFloat(720), ColorScheme.dark, .mac, newTaskModel, writerAndReviewer,
                    true
                ),
                (
                    "new-task-sheet-phone-agents", CGFloat(390), ColorScheme.light, .phone, newTaskModel,
                    writerAndReviewer, true
                ),
                (
                    "new-task-sheet-phone-agents-dark", CGFloat(390), ColorScheme.dark, .phone, newTaskModel,
                    writerAndReviewer,
                    true
                ),
                ("new-task-sheet-no-catalog", CGFloat(720), ColorScheme.light, .mac, noTreeModel, [:], false),
                ("new-task-sheet-no-catalog-dark", CGFloat(720), ColorScheme.dark, .mac, noTreeModel, [:], false),
                ("new-task-sheet-phone-no-catalog", CGFloat(390), ColorScheme.light, .phone, noTreeModel, [:], false),
                (
                    "new-task-sheet-phone-no-catalog-dark", CGFloat(390), ColorScheme.dark, .phone, noTreeModel, [:],
                    false
                ),
                (
                    "new-task-sheet-agent-missing", CGFloat(720), ColorScheme.light, .mac, newTaskModel,
                    staleImplementer, true
                ),
                ("new-task-sheet-agents-mixed", CGFloat(560), ColorScheme.light, .mac, newTaskModel, mixed, false),
                ("new-task-sheet-agents-mixed-dark", CGFloat(560), ColorScheme.dark, .mac, newTaskModel, mixed, false),
                (
                    "new-task-sheet-phone-agents-mixed", CGFloat(390), ColorScheme.light, .phone, newTaskModel, mixed,
                    false
                ),
            ]
                as [(
                    String, CGFloat, ColorScheme, NewTaskSheet.Platform, TaskSubmissionModel,
                    [NewTaskSheet.Role: AgentChoiceDisplay.Selection], Bool
                )]
            {
                surfaces.append(
                    Surface(
                        name: name, width: width, colorScheme: scheme,
                        view: AnyView(
                            NewTaskSheet(
                                projects: newTaskProjects, model: model,
                                draftStore: screenshotDraft(source: filledSource, choices: choices, agentsOpen: open),
                                onSubmitted: { _ in }, rendersInteractiveControls: false, platform: platform))))
            }
            surfaces += rolePickerSurfaces()
            let grownSource =
                "Make the acceptance rig recover a stale lease an older-schema build left, and cover it with the "
                + "convergence suite. Keep the lease's schema version in the record so a future build can tell its "
                + "own leases from the older ones, and make the recovery idempotent: a second pass over an "
                + "already-recovered lease is a no-op with a log line. Add the two convergence cases from #2451 and "
                + "the one from the 30 Oct exit run.\n\nThe rig should also say which build left the lease when it "
                + "recovers one, so the exit run's report can name it, and the recovery should never touch a lease "
                + "a live build still holds: check the holder's heartbeat first and leave a fresh one alone. When "
                + "the heartbeat is stale but the build is still running, log both and recover nothing. Note the "
                + "recovery in the task's timeline so the operator can see it happened."
            for (name, scheme) in [("new-task-sheet-grown", ColorScheme.light), ("new-task-sheet-grown-dark", .dark)] {
                surfaces.append(
                    Surface(
                        name: name, width: 720, colorScheme: scheme,
                        view: AnyView(
                            NewTaskSheet(
                                projects: newTaskProjects, model: newTaskModel,
                                draftStore: screenshotDraft(source: grownSource, choices: writerAndReviewer),
                                onSubmitted: { _ in }, rendersInteractiveControls: false))))
            }

            var composerAttachments = TaskAttachmentDraft()
            for (name, claim, bytes) in [
                ("Layout bug.png", "image/png", AttentionFixtures.fixtureImagePNG),
                ("Layout bug.png", "image/png", AttentionFixtures.fixtureImagePNG + Data([0])),
                ("crash.log", "text/plain", Data(repeating: 0x61, count: 48_213)),
            ] {
                _ = composerAttachments.add(name: name, claimedMediaType: claim, bytes: bytes)
            }
            _ = composerAttachments.addFolder(
                name: "design handoff",
                files: (0..<14).map { index in
                    FolderFile(
                        path: "screens/screen-\(index).png", claimedMediaType: "image/png",
                        bytes: AttentionFixtures.fixtureImagePNG + Data(repeating: UInt8(index), count: 180_000))
                })
            let imageRefusal = "Screen recording.png is 12.4 MiB; an image can be at most 10 MiB."
            let linksSentence = "design handoff: 2 symbolic links weren't attached, such as assets/logo.svg."
            for (name, width, scheme, platform, refusals) in [
                ("new-task-sheet-attachments", CGFloat(720), ColorScheme.light, .mac, [imageRefusal]),
                ("new-task-sheet-attachments-dark", CGFloat(720), ColorScheme.dark, .mac, [linksSentence]),
                ("new-task-sheet-phone-attachments", CGFloat(390), ColorScheme.light, .phone, []),
                ("new-task-sheet-phone-attachments-dark", CGFloat(390), ColorScheme.dark, .phone, [imageRefusal]),
            ] as [(String, CGFloat, ColorScheme, NewTaskSheet.Platform, [String])] {
                surfaces.append(
                    Surface(
                        name: name, width: width, colorScheme: scheme,
                        view: AnyView(
                            NewTaskSheet(
                                projects: newTaskProjects, model: newTaskModel,
                                draftStore: screenshotDraft(source: filledSource, attachments: composerAttachments),
                                onSubmitted: { _ in }, rendersInteractiveControls: false, platform: platform,
                                initialRefusals: refusals))))
            }

            for (name, width, scheme, platform) in [
                ("new-task-sheet-restored", CGFloat(720), ColorScheme.light, NewTaskSheet.Platform.mac),
                ("new-task-sheet-restored-dark", CGFloat(720), ColorScheme.dark, .mac),
                ("new-task-sheet-phone-restored", CGFloat(390), ColorScheme.light, .phone),
                ("new-task-sheet-phone-restored-dark", CGFloat(390), ColorScheme.dark, .phone),
            ] {
                surfaces.append(
                    Surface(
                        name: name, width: width, colorScheme: scheme,
                        view: AnyView(
                            NewTaskSheet(
                                projects: newTaskProjects, model: newTaskModel,
                                draftStore: try restoredScreenshotDraft(
                                    source: filledSource, choices: writerAndReviewer),
                                onSubmitted: { _ in }, rendersInteractiveControls: false, platform: platform))))
            }

            var discardedDraft = screenshotDraft(source: filledSource, attachments: composerAttachments).draft
            discardedDraft.projectID = newTaskProjects.first
            for (name, width, scheme) in [
                ("new-task-discard", CGFloat(480), ColorScheme.light),
                ("new-task-discard-phone-dark", CGFloat(390), ColorScheme.dark),
            ] {
                surfaces.append(
                    Surface(
                        name: name, width: width, colorScheme: scheme,
                        view: AnyView(
                            DiscardDraftSheet(
                                draft: discardedDraft, rendersScrollableContent: false, onDiscard: {}, onKeep: {}))))
            }

            let recoveryModel = try await TaskSubmissionRecoveryScreenshots.model(client: client)
            for (name, width, scheme) in [
                ("new-task-recovery", CGFloat(520), ColorScheme.light),
                ("new-task-recovery-dark", CGFloat(520), ColorScheme.dark),
                ("new-task-recovery-phone", CGFloat(390), ColorScheme.light),
                ("new-task-recovery-phone-dark", CGFloat(390), ColorScheme.dark),
            ] {
                surfaces.append(
                    Surface(
                        name: name, width: width, colorScheme: scheme,
                        view: AnyView(
                            TaskSubmissionRecoverySheet(
                                model: recoveryModel, onRecovered: { _ in },
                                rendersInteractiveControls: false))))
            }

            let devicesModel = await DevicesScreenshots.model()
            let phoneDevicesModel = await DevicesScreenshots.model(
                notificationSubscription: .mock, openedAt: screenshotNow.addingTimeInterval(-3600))
            let phoneNotificationsModel = await DevicesScreenshots.model(
                notificationSubscription: .mock, openedAt: screenshotNow.addingTimeInterval(-3600),
                notificationsOn: true)
            let routing = await RoutingPolicyScreenshots.model(.policy)
            let workflow = await WorkflowPolicyScreenshots.model(.layers)
            let settingsDefaults = try #require(
                UserDefaults(suiteName: "FreesideScreenshotSettings-\(UUID().uuidString)"))
            let flowPreferences = DecisionFlowPreferences(defaults: settingsDefaults)
            flowPreferences.advancesToNextItem = true
            let settingsDaemon = DaemonPane.MacDaemon(
                state: .running(
                    DaemonHealth(version: "1.0.0", startedAt: AttentionFixtures.createdInstant),
                    restartObserved: false),
                actionError: nil, start: {}, stop: {}, openApprovalSettings: {}, pairDevice: {})
            let blockingFinding = AttentionFixtures.blockingSystemHealth().item
            let healthStopped = Components.Schemas.UnattendedOperationSnapshot(
                admission: .stopped,
                stops: [
                    .init(
                        kind: .blocking_system_health, item_id: blockingFinding.id, command_id: nil,
                        since: blockingFinding.created_at)
                ])
            let noFindings = InboxStore(client: client)
            let heldFinding = AttentionFixtures.heldWorkSystemHealth()
            let healthStore = InboxStore(client: client)
            healthStore.replaceAll(with: inbox + [heldFinding])
            let startChecks = AttentionFixtures.startChecksRunning()
            let startChecksStore = InboxStore(client: client)
            startChecksStore.replaceAll(with: [startChecks])
            for snapshot in inbox + [heldFinding] {
                await preloadReferences(snapshot.item, into: healthStore)
            }
            let unservedHosts = await ExecutionHostsScreenshots.model(.unserved)
            let hostLists: [(suffix: String, model: ExecutionHostsModel)] = [
                ("", await ExecutionHostsScreenshots.model(.listed(ExecutionHostsScreenshots.everyCondition))),
                ("-one", await ExecutionHostsScreenshots.model(.listed([MockServer.daemonHost]))),
                ("-loading", await ExecutionHostsScreenshots.model(.loading)),
                ("-failed", await ExecutionHostsScreenshots.model(.failed)),
            ]
            func settingsSync(
                _ devices: DevicesModel, routing: RoutingPolicyModel = routing,
                workflow: WorkflowPolicyModel = workflow,
                store: InboxStore = store, hosts: ExecutionHostsModel = unservedHosts,
                unattendedOperation: Components.Schemas.UnattendedOperationSnapshot? = healthStopped,
                updateDrainProgress: UpdateDrainProgress? = nil,
                age: TimeInterval = 120
            ) -> SettingsSync {
                SettingsSync(
                    devices: devices, routing: routing, workflow: workflow, executionHosts: hosts,
                    freshness: .fresh,
                    lastUpdatedAt: screenshotNow.addingTimeInterval(-age), revision: 4812,
                    projects: ["freeside-ai/freeside", "freeside-ai/teloleo", "free-skills"],
                    deviceID: DeviceIdentity.mock.deviceID, unresolvedActionCount: 0, store: store,
                    unattendedOperation: unattendedOperation, updateDrainProgress: updateDrainProgress)
            }
            let historyDefaults = try #require(
                UserDefaults(suiteName: "FreesideScreenshotHistory-\(UUID().uuidString)"))
            ListSectionPreferences(defaults: historyDefaults).systemHealthHistoryExpanded = true
            func settingsWindow(
                _ page: NavigationModel.SettingsPage, sync: SettingsSync, listDefaults: UserDefaults = settingsDefaults,
                finding: String? = nil, tasks: [Components.Schemas.TaskSnapshot] = []
            ) -> AnyView {
                let navigation = NavigationModel(launchInputs: LaunchInputs(colorSchemeRaw: nil, selectionRaw: nil))
                navigation.selectSettingsPane(page)
                if let finding { navigation.openFinding(finding) }
                return AnyView(
                    SettingsWindowContent(
                        navigation: navigation, sync: sync, flowPreferences: flowPreferences,
                        host: "studio.local", daemon: settingsDaemon, tasks: tasks, listDefaults: listDefaults,
                        rendersInteractiveControls: false))
            }
            func phonePane(
                _ page: NavigationModel.SettingsPage, sync: SettingsSync, listDefaults: UserDefaults = settingsDefaults
            ) -> AnyView {
                AnyView(
                    SettingsPaneView(
                        page: page, sync: sync, flowPreferences: flowPreferences, host: "studio.local",
                        client: .iPhone, listDefaults: listDefaults, rendersInteractiveControls: false
                    )
                    .background(Color.ground))
            }
            let macSync = settingsSync(devicesModel)
            let phoneSync = settingsSync(phoneDevicesModel)
            for (suffix, scheme) in [("", ColorScheme.light), ("-dark", ColorScheme.dark)] {
                for (surface, page) in [
                    ("settings", NavigationModel.SettingsPage.general), ("devices", .devices),
                    ("notifications", .notifications), ("daemon", .daemon),
                ] {
                    surfaces.append(
                        Surface(
                            name: surface + suffix, width: 760, colorScheme: scheme,
                            view: settingsWindow(page, sync: macSync)))
                }
                for (narrow, width) in [("", CGFloat(390)), ("-320", 320)] {
                    surfaces.append(
                        Surface(
                            name: "settings-phone" + narrow + suffix, width: width, colorScheme: scheme,
                            view: AnyView(
                                SettingsList(
                                    navigation: NavigationModel(
                                        launchInputs: LaunchInputs(colorSchemeRaw: nil, selectionRaw: nil)),
                                    sync: phoneSync, flowPreferences: flowPreferences, host: "studio.local",
                                    client: .iPhone, rendersInteractiveControls: false))))
                }
                for (surface, page) in [
                    ("general-phone", NavigationModel.SettingsPage.general), ("devices-phone", .devices),
                    ("daemon-phone", .daemon),
                ] {
                    surfaces.append(
                        Surface(
                            name: surface + suffix, width: 390, colorScheme: scheme,
                            view: phonePane(page, sync: phoneSync)))
                }
                surfaces.append(
                    Surface(
                        name: "notifications-phone" + suffix, width: 390, colorScheme: scheme,
                        view: phonePane(.notifications, sync: settingsSync(phoneNotificationsModel))))
                for (state, hosts) in hostLists {
                    surfaces += [
                        Surface(
                            name: "daemon-hosts" + state + suffix, width: 760, colorScheme: scheme,
                            view: settingsWindow(.daemon, sync: settingsSync(devicesModel, hosts: hosts))),
                        Surface(
                            name: "daemon-hosts" + state + "-phone" + suffix, width: 390, colorScheme: scheme,
                            view: phonePane(.daemon, sync: settingsSync(phoneDevicesModel, hosts: hosts))),
                    ]
                }
                let healthSync = settingsSync(devicesModel, store: healthStore, age: 30)
                let phoneHealthSync = settingsSync(phoneDevicesModel, store: healthStore, age: 30)
                let emptySync = settingsSync(
                    devicesModel, store: noFindings, unattendedOperation: .init(admission: .open, stops: []),
                    age: 30)
                let startChecksSync = settingsSync(
                    devicesModel, store: startChecksStore,
                    unattendedOperation: .init(
                        admission: .stopped,
                        stops: [
                            .init(
                                kind: .blocking_system_health, item_id: startChecks.item.id, command_id: nil,
                                since: startChecks.item.created_at)
                        ]),
                    age: 30)
                let drainSync = settingsSync(
                    devicesModel, store: noFindings,
                    unattendedOperation: .init(admission: .stopped, stops: [Self.updateDrainStop]),
                    updateDrainProgress: .noWorkReported, age: 30)
                let findingDrainSync = settingsSync(
                    devicesModel, store: healthStore,
                    unattendedOperation: .init(
                        admission: .stopped, stops: healthStopped.stops + [Self.updateDrainStop]),
                    updateDrainProgress: .workRunning, age: 30)
                for (state, sync) in [("", drainSync), ("-finding", findingDrainSync)] {
                    surfaces += [
                        Surface(
                            name: "system-health-update-drain" + state + suffix, width: 760, colorScheme: scheme,
                            view: settingsWindow(.systemHealth, sync: sync)),
                        Surface(
                            name: "system-health-update-drain" + state + "-phone" + suffix, width: 390,
                            colorScheme: scheme, view: phonePane(.systemHealth, sync: sync)),
                    ]
                }
                surfaces += [
                    Surface(
                        name: "system-health-start-checks" + suffix, width: 760, colorScheme: scheme,
                        view: settingsWindow(.systemHealth, sync: startChecksSync)),
                    Surface(
                        name: "system-health" + suffix, width: 760, colorScheme: scheme,
                        view: settingsWindow(.systemHealth, sync: healthSync)),
                    Surface(
                        name: "system-health-empty" + suffix, width: 760, colorScheme: scheme,
                        view: settingsWindow(.systemHealth, sync: emptySync)),
                    Surface(
                        name: "system-health-history" + suffix, width: 760, colorScheme: scheme,
                        view: settingsWindow(.systemHealth, sync: healthSync, listDefaults: historyDefaults)),
                    Surface(
                        name: "system-health-seat" + suffix, width: 760, colorScheme: scheme,
                        view: settingsWindow(.systemHealth, sync: healthSync, finding: blockingFinding.id)),
                    Surface(
                        name: "system-health-held-seat" + suffix, width: 760, colorScheme: scheme,
                        view: settingsWindow(
                            .systemHealth, sync: healthSync, finding: heldFinding.item.id,
                            tasks: TaskFixtures.defaultTasks())),
                    Surface(
                        name: "system-health-phone" + suffix, width: 390, colorScheme: scheme,
                        view: phonePane(.systemHealth, sync: phoneHealthSync)),
                    Surface(
                        name: "system-health-empty-phone" + suffix, width: 390, colorScheme: scheme,
                        view: phonePane(.systemHealth, sync: emptySync)),
                    Surface(
                        name: "system-health-history-phone" + suffix, width: 390, colorScheme: scheme,
                        view: phonePane(.systemHealth, sync: phoneHealthSync, listDefaults: historyDefaults)),
                ]
            }

            for state in ["editing", "saving", "unconfirmed", "failed", "empty"] {
                var pools = Array(UsageFixtures.defaultUsagePools().prefix(1))
                let id = "identity:claude-shared-development-and-review-account"
                pools[0].pool.id = id
                if state == "editing" || state == "saving" {
                    pools[0].pool.max_parallel_executions = LaunchLimit.unlimited
                }
                let server = MockServer(usagePools: state == "empty" ? [] : pools)
                let sync = SyncCoordinator(client: APIClientFactory.mock(server: server), cache: InMemoryCacheStore())
                await sync.refresh()
                let model = AccountUsageModel(coordinator: sync)
                var draft = PoolLimitDraft()
                draft.unlimited = state == "unconfirmed" || state == "failed"
                draft.launches = draft.unlimited ? "" : "8"
                if state == "unconfirmed" || state == "saving" {
                    await server.setBeforeRespond { operation in
                        if operation == "submitCommand" { throw MockServer.ForcedStatus(503) }
                    }
                    await model.setLimits(try #require(draft.payload(for: id)))
                    sync.usageCommandSending = state == "saving"
                }
                if state == "failed" {
                    model.failure = "The daemon refused this change. Check the limits and try again."
                }
                for width in [CGFloat(560), 390, 320] {
                    for scheme in [ColorScheme.light, .dark] {
                        surfaces.append(
                            Surface(
                                name: "routing-pool-\(state)-\(Int(width))-\(scheme)", width: width,
                                colorScheme: scheme,
                                view: AnyView(
                                    PoolLimitsView(
                                        model: model, target: state == "empty" ? nil : id,
                                        rendersInteractiveControls: false, initialDraft: draft
                                    )
                                    .readerTreatment()
                                    .padding(20).foregroundStyle(Color.ink).background(Color.ground))))
                        surfaces.append(
                            Surface(
                                name: "routing-pool-editor-\(state)-\(Int(width))-\(scheme)", width: width,
                                colorScheme: scheme,
                                view: AnyView(
                                    PoolLimitEditor(
                                        model: model, poolID: id, rendersInteractiveControls: false,
                                        draft: draft
                                    )
                                    .background(Color.ground))))
                    }
                }
            }

            for state in RoutingPolicyScreenshots.State.allCases {
                let stateModel = await RoutingPolicyScreenshots.model(state)
                for (suffix, scheme) in [("", ColorScheme.light), ("-dark", ColorScheme.dark)] {
                    if state.isEditing {
                        for (platform, width) in [("", CGFloat(480)), ("-phone", 390), ("-phone-320", 320)] {
                            surfaces.append(
                                Surface(
                                    name: state.surface + platform + suffix, width: width, colorScheme: scheme,
                                    view: AnyView(RoutingPolicyEditor(model: stateModel).background(Color.ground))))
                        }
                        continue
                    }
                    surfaces.append(
                        Surface(
                            name: state.surface + suffix, width: 760, colorScheme: scheme,
                            view: settingsWindow(.agents, sync: settingsSync(devicesModel, routing: stateModel))))
                    surfaces.append(
                        Surface(
                            name: state.surface + "-phone" + suffix, width: 390, colorScheme: scheme,
                            view: phonePane(.agents, sync: settingsSync(devicesModel, routing: stateModel))))
                    if state == .policy {
                        surfaces.append(
                            Surface(
                                name: "routing-phone-320" + suffix, width: 320, colorScheme: scheme,
                                view: phonePane(.agents, sync: settingsSync(devicesModel, routing: stateModel))))
                    }
                }
            }

            for state in WorkflowPolicyScreenshots.State.allCases {
                let stateModel = await WorkflowPolicyScreenshots.model(state)
                for (suffix, scheme) in [("", ColorScheme.light), ("-dark", ColorScheme.dark)] {
                    surfaces.append(
                        Surface(
                            name: state.surface + suffix, width: 760, colorScheme: scheme,
                            view: settingsWindow(.workflow, sync: settingsSync(devicesModel, workflow: stateModel))))
                    surfaces.append(
                        Surface(
                            name: state.surface + "-phone" + suffix, width: 390, colorScheme: scheme,
                            view: phonePane(.workflow, sync: settingsSync(devicesModel, workflow: stateModel))))
                }
            }

            for state in AccountUsageScreenshots.State.allCases {
                let stateModel = await AccountUsageScreenshots.model(state)
                for (suffix, scheme) in [("", ColorScheme.light), ("-dark", ColorScheme.dark)] {
                    surfaces.append(
                        Surface(
                            name: state.surface + suffix, width: UsageWindowContent.width, colorScheme: scheme,
                            view: AnyView(
                                UsageWindowContent(model: stateModel, rendersInteractiveControls: false)
                                    .environment(\.pinnedNow, state.now))))
                    surfaces.append(
                        Surface(
                            name: state.surface + "-phone" + suffix, width: 390, colorScheme: scheme,
                            view: AnyView(
                                UsagePage(model: stateModel, client: .iPhone)
                                    .background(Color.ground)
                                    .environment(\.pinnedNow, state.now))))
                }
                if state == .usage || state == .unconfirmed {
                    surfaces.append(
                        Surface(
                            name: state.surface + "-phone-320", width: 320,
                            view: AnyView(
                                UsagePage(model: stateModel, client: .iPhone)
                                    .background(Color.ground)
                                    .environment(\.pinnedNow, state.now))))
                }
            }

            let hostedSubscription = try #require(
                DeviceNtfySubscription(serverURL: "https://ntfy.sh", topic: DeviceNtfySubscription.mock.topic))
            let hostedNotificationsModel = await DevicesScreenshots.model(
                notificationSubscription: hostedSubscription, notificationsOn: true)
            for (name, scheme) in [
                ("notifications-phone-hosted", ColorScheme.light),
                ("notifications-phone-hosted-dark", ColorScheme.dark),
            ] {
                surfaces.append(
                    Surface(
                        name: name, width: 390, colorScheme: scheme,
                        view: phonePane(.notifications, sync: settingsSync(hostedNotificationsModel))))
            }

            let failedTestNotificationModel = await DevicesScreenshots.model(
                notificationSubscription: hostedSubscription, notificationsOn: true,
                testNotificationAnswer: .outcome(
                    .init(outcome: .provider_rejected, provider_status: 403, transport_failure: nil)))
            for (name, scheme) in [
                ("notifications-phone-test-failed", ColorScheme.light),
                ("notifications-phone-test-failed-dark", ColorScheme.dark),
            ] {
                surfaces.append(
                    Surface(
                        name: name, width: 390, colorScheme: scheme,
                        view: phonePane(.notifications, sync: settingsSync(failedTestNotificationModel))))
            }

            let routedComposer: [Components.Schemas.AnswerRoute] = [
                .retry_implementation, .revise_specification,
            ]
            for (name, width, scheme) in [
                ("answer-retry-composer", CGFloat(480), ColorScheme.light),
                ("answer-retry-composer-phone", CGFloat(390), ColorScheme.light),
                ("answer-retry-composer-dark", CGFloat(480), ColorScheme.dark),
                ("answer-retry-composer-phone-dark", CGFloat(390), ColorScheme.dark),
            ] {
                surfaces.append(
                    Surface(
                        name: name,
                        width: width,
                        colorScheme: scheme,
                        view: AnyView(
                            MessageComposerSheet(
                                ask: "What is your answer?",
                                submitLabel: "Answer and Retry",
                                byteLimit: 8192,
                                rendersInteractiveControls: false,
                                routeOptions: routedComposer,
                                submit: { _, _ in true }))))
            }

            let newerTypeStore = InboxStore(client: client)
            let newerTypeItem = AttentionFixtures.newerTypeFixture()
            newerTypeStore.replaceAll(with: [newerTypeItem])
            let newerTypeDetail = DecisionDetailView(
                store: newerTypeStore,
                itemID: newerTypeItem.item.id,
                loadsAttachments: false,
                showsValidationProgress: false,
                now: screenshotNow)
            surfaces.append(
                Surface(
                    name: "decision-newer_type",
                    view: AnyView(newerTypeDetail.screenshotCard(newerTypeItem.item, at: dynamicTypeSize))))

            let awaitingStore = InboxStore(client: client)
            let awaitingItem = AttentionFixtures.fixture(type: .spec_approval)
            var awaitingConversation = AttentionFixtures.defaultConversations()[0]
            awaitingConversation.conversation.status = .awaiting_agent
            awaitingStore.replaceAll(with: [awaitingItem])
            awaitingStore.replaceAllConversations(with: [awaitingConversation])
            let awaitingDetail = DecisionDetailView(
                store: awaitingStore,
                itemID: awaitingItem.item.id,
                loadsAttachments: false,
                showsValidationProgress: false,
                now: screenshotNow)
            surfaces.append(
                Surface(
                    name: "decision-spec_approval-awaiting",
                    view: AnyView(
                        awaitingDetail.screenshotCard(
                            awaitingItem.item, at: dynamicTypeSize))))
            let awaitingPhoneDetail = DecisionDetailView(
                store: awaitingStore,
                itemID: awaitingItem.item.id,
                loadsAttachments: false,
                showsValidationProgress: false,
                now: screenshotNow)
            surfaces.append(
                Surface(
                    name: "decision-spec_approval-awaiting-phone",
                    width: 390,
                    view: AnyView(
                        awaitingPhoneDetail.screenshotCard(
                            awaitingItem.item, at: dynamicTypeSize, compactLayout: true))))
            let awaitingDarkDetail = DecisionDetailView(
                store: awaitingStore,
                itemID: awaitingItem.item.id,
                loadsAttachments: false,
                showsValidationProgress: false,
                now: screenshotNow)
            surfaces.append(
                Surface(
                    name: "decision-spec_approval-awaiting-dark",
                    colorScheme: .dark,
                    view: AnyView(
                        awaitingDarkDetail.screenshotCard(
                            awaitingItem.item, at: dynamicTypeSize))))
            let awaitingPhoneDarkDetail = DecisionDetailView(
                store: awaitingStore,
                itemID: awaitingItem.item.id,
                loadsAttachments: false,
                showsValidationProgress: false,
                now: screenshotNow)
            surfaces.append(
                Surface(
                    name: "decision-spec_approval-awaiting-phone-dark",
                    width: 390,
                    colorScheme: .dark,
                    view: AnyView(
                        awaitingPhoneDarkDetail.screenshotCard(
                            awaitingItem.item, at: dynamicTypeSize, compactLayout: true))))

            let replacementStore = InboxStore(client: client)
            var superseded = AttentionFixtures.fixture(type: .spec_approval)
            superseded.item.status = .superseded
            superseded.item.decided_at = screenshotNow
            var replacement = AttentionFixtures.fixture(type: .spec_approval)
            replacement.item.id = "item-spec_approval-revision-2"
            replacement.item.item_version = 2
            replacement.item.conversation_id = nil
            replacementStore.replaceAll(with: [superseded, replacement])
            let replacementDetail = DecisionDetailView(
                store: replacementStore,
                itemID: superseded.item.id,
                loadsAttachments: false,
                showsValidationProgress: false)
            surfaces.append(
                Surface(
                    name: "decision-spec_approval-superseded-link",
                    view: AnyView(
                        replacementDetail.screenshotCard(
                            superseded.item, at: dynamicTypeSize))))
            let replacementPhoneDetail = DecisionDetailView(
                store: replacementStore,
                itemID: superseded.item.id,
                loadsAttachments: false,
                showsValidationProgress: false)
            surfaces.append(
                Surface(
                    name: "decision-spec_approval-superseded-link-phone",
                    width: 390,
                    view: AnyView(
                        replacementPhoneDetail.screenshotCard(
                            superseded.item, at: dynamicTypeSize, compactLayout: true))))
            let replacementDarkDetail = DecisionDetailView(
                store: replacementStore,
                itemID: superseded.item.id,
                loadsAttachments: false,
                showsValidationProgress: false)
            surfaces.append(
                Surface(
                    name: "decision-spec_approval-superseded-link-dark",
                    colorScheme: .dark,
                    view: AnyView(
                        replacementDarkDetail.screenshotCard(
                            superseded.item, at: dynamicTypeSize))))
            let replacementPhoneDarkDetail = DecisionDetailView(
                store: replacementStore,
                itemID: superseded.item.id,
                loadsAttachments: false,
                showsValidationProgress: false)
            surfaces.append(
                Surface(
                    name: "decision-spec_approval-superseded-link-phone-dark",
                    width: 390,
                    colorScheme: .dark,
                    view: AnyView(
                        replacementPhoneDarkDetail.screenshotCard(
                            superseded.item, at: dynamicTypeSize, compactLayout: true))))

            let dispute = AttentionFixtures.routedReviewDispute()
            let specification = AttentionFixtures.fixture(type: .spec_approval)
            let health = AttentionFixtures.fixture(type: .system_health)
            let closedMatrix: [(name: String, snapshot: Components.Schemas.AttentionItemSnapshot)] = [
                ("review_dispute-resolved", AttentionFixtures.decidedReviewDispute()),
                (
                    "review_dispute-expired",
                    AttentionFixtures.closedByDaemon(
                        dispute, id: "production-review-run-review_dispute-3", cause: .expired, after: 5400,
                        reason: "Expired when the task's workflow was closed. The operator stopped the task.")
                ),
                (
                    "review_dispute-superseded",
                    AttentionFixtures.closedByDaemon(
                        dispute, id: "production-review-run-review_dispute-4", cause: .superseded, after: 2400,
                        reason: "Superseded when the pull request head changed during the dispute.",
                        successor: dispute.item.id)
                ),
                (
                    "spec_approval-resolved",
                    AttentionFixtures.closedByDecision(
                        specification, id: "item-spec_approval-resolved", status: .resolved, after: 1800,
                        commandID: "cmd-approve-decided", action: .approve,
                        deviceID: DeviceFixtures.currentDeviceID, deviceName: "Studio Mac")
                ),
                (
                    "spec_approval-expired",
                    AttentionFixtures.closedByDaemon(
                        specification, id: "item-spec_approval-expired", cause: .expired, after: 5400,
                        reason: "Expired when the task's workflow was closed. The operator stopped the task.")
                ),
                (
                    "spec_approval-superseded",
                    AttentionFixtures.closedByDaemon(
                        specification, id: "item-spec_approval-superseded", cause: .superseded, after: 2400,
                        reason: "Superseded by version 2 of the specification.", successor: specification.item.id)
                ),
                ("system_health-resolved", AttentionFixtures.resolvedSystemHealth()),
                (
                    "system_health-expired",
                    AttentionFixtures.closedByDaemon(
                        health, id: "item-system_health-expired", cause: .expired, after: 5400,
                        reason: "Expired when the daemon restored from a backup.")
                ),
                (
                    "system_health-superseded",
                    AttentionFixtures.closedByDaemon(
                        health, id: "item-system_health-superseded", cause: .superseded, after: 2400,
                        reason: "Superseded by a notice for the same diagnostic.", successor: health.item.id)
                ),
                ("publish_blocked-expired", AttentionFixtures.expiredPublishBlocked()),
                ("effect_proposal-superseded", AttentionFixtures.supersededEffectProposal()),
            ]
            let closedStore = InboxStore(client: client)
            closedStore.replaceAll(with: closedMatrix.map(\.snapshot) + [dispute, specification, health])
            let closedTasks = closedMatrix.compactMap { entry -> Components.Schemas.TaskSnapshot? in
                guard case .run(let run) = entry.snapshot.item.subject, let taskID = run.task_id,
                    var task = TaskFixtures.defaultTasks().first
                else { return nil }
                task.task.id = taskID
                return task
            }
            for (name, width) in [
                ("spec_approval-resolved", CGFloat?.none), ("review_dispute-resolved", CGFloat?.none),
                ("review_dispute-resolved", CGFloat(390)),
            ] {
                guard let snapshot = closedMatrix.first(where: { $0.name == name })?.snapshot else { continue }
                surfaces.append(
                    Surface(
                        name: "decision-\(name)-request-open" + (width == nil ? "" : "-phone"),
                        width: width,
                        view: AnyView(
                            DecisionDetailView(
                                store: closedStore, itemID: snapshot.item.id,
                                expandedDisclosures: [.originalRequest],
                                loadsAttachments: false, showsValidationProgress: false,
                                now: screenshotNow, tasks: closedTasks
                            )
                            .screenshotCard(
                                snapshot.item, at: dynamicTypeSize, compactLayout: width != nil))))
            }
            for entry in closedMatrix {
                let variants: [(suffix: String, width: CGFloat?, colorScheme: ColorScheme)] =
                    entry.name == "review_dispute-resolved"
                    ? [("", nil, .light), ("-phone", 390, .light), ("-dark", nil, .dark)]
                    : [("", nil, .light)]
                for variant in variants {
                    let detail = DecisionDetailView(
                        store: closedStore,
                        itemID: entry.snapshot.item.id,
                        loadsAttachments: false,
                        showsValidationProgress: false,
                        now: screenshotNow,
                        tasks: closedTasks)
                    surfaces.append(
                        Surface(
                            name: "decision-\(entry.name)\(variant.suffix)",
                            width: variant.width,
                            colorScheme: variant.colorScheme,
                            view: AnyView(
                                detail.screenshotCard(
                                    entry.snapshot.item, at: dynamicTypeSize, compactLayout: variant.width != nil))))
                }
            }

            let unreachable = ExecutionHostFixtures.unreachableNotice()
            let declaredLost = ExecutionHostFixtures.declaredLostNotice()
            let offered = await validatedDecision(unreachable)
            let lostStore = InboxStore(client: client)
            lostStore.replaceAll(with: [declaredLost])
            await preloadReferences(declaredLost.item, into: lostStore)
            for (suffix, width) in [("", canvasWidth), ("-phone", CGFloat(390))] {
                for scheme in [ColorScheme.light, .dark] {
                    for (name, snapshot, store, model) in [
                        ("host_loss", unreachable, offered.store, offered.model as DecisionModel?),
                        ("host_lost", declaredLost, lostStore, nil),
                    ] {
                        surfaces.append(
                            Surface(
                                name: "decision-system_health-\(name)" + suffix + (scheme == .dark ? "-dark" : ""),
                                width: width, colorScheme: scheme, nativeAppearance: true,
                                view: AnyView(
                                    DecisionDetailView(
                                        store: store, itemID: snapshot.item.id,
                                        loadsAttachments: false, showsValidationProgress: false,
                                        now: screenshotNow, model: model
                                    )
                                    .screenshotCard(
                                        snapshot.item, at: dynamicTypeSize, compactLayout: width < canvasWidth
                                    )
                                    .environment(\.executionHostNames, ExecutionHostsScreenshots.names))))
                    }
                }
            }

            if let selected = inbox.first?.item {
                surfaces.append(
                    Surface(
                        name: "inbox-selected-differentiate-without-color",
                        width: 560,
                        view: AnyView(
                            VStack(spacing: 8) {
                                InboxRowView(
                                    item: selected,
                                    time: .listed(selected),
                                    now: screenshotNow
                                )
                                InboxRowView(
                                    item: selected,
                                    time: .listed(selected),
                                    isSelected: true,
                                    now: screenshotNow
                                )
                            }
                            .padding()
                            .background(Color.sidebarGround)
                        )))
                surfaces.append(
                    Surface(
                        name: "inbox-selected-differentiate-without-color-dark",
                        width: 560,
                        colorScheme: .dark,
                        view: AnyView(
                            VStack(spacing: 8) {
                                InboxRowView(
                                    item: selected,
                                    time: .listed(selected),
                                    now: screenshotNow
                                )
                                InboxRowView(
                                    item: selected,
                                    time: .listed(selected),
                                    isSelected: true,
                                    now: screenshotNow
                                )
                            }
                            .padding()
                            .background(Color.sidebarGround)
                        )))
            }

            if let unviewed = inbox.first(where: {
                $0.item.status == .open && $0.item.surface_first_opened_at == nil
            })?.item,
                let viewed = inbox.first(where: {
                    $0.item.status == .open && $0.item.surface_first_opened_at != nil
                })?.item,
                let closed = inbox.first(where: { $0.item.status != .open })?.item
            {
                for variant: (suffix: String, width: CGFloat, colorScheme: ColorScheme) in [
                    ("", 560, .light), ("-dark", 560, .dark), ("-phone", 390, .light), ("-phone-dark", 390, .dark),
                ] {
                    surfaces.append(
                        Surface(
                            name: "inbox-viewed-mix\(variant.suffix)",
                            width: variant.width,
                            colorScheme: variant.colorScheme,
                            view: AnyView(
                                VStack(spacing: 8) {
                                    InboxRowView(item: unviewed, time: .listed(unviewed), now: screenshotNow)
                                    InboxRowView(item: viewed, time: .listed(viewed), now: screenshotNow)
                                    InboxRowView(item: closed, time: .listed(closed), now: screenshotNow)
                                }
                                .padding()
                                .background(Color.sidebarGround)
                            )))
                }
            }

            var concludedDegraded = AttentionFixtures.degradedReady().item
            concludedDegraded.status = .resolved
            surfaces.append(
                Surface(
                    name: "inbox-concluded-degraded",
                    width: 320,
                    view: AnyView(
                        InboxRowView(item: concludedDegraded, time: .listed(concludedDegraded), now: screenshotNow)
                            .padding()
                            .background(Color.sidebarGround)
                    )))

            for snapshot in [AttentionFixtures.scopeConflictQuestion(), AttentionFixtures.scopeKeptReady()] {
                let detail = DecisionDetailView(
                    store: store, itemID: snapshot.item.id,
                    loadsAttachments: false, showsValidationProgress: false, now: screenshotNow)
                for (device, width) in [("mac", CGFloat(960)), ("iphone", CGFloat(390))] {
                    for (theme, scheme) in [("light", ColorScheme.light), ("dark", ColorScheme.dark)] {
                        surfaces.append(
                            Surface(
                                name: "\(snapshot.item.id)-\(device)-\(theme)", width: width, colorScheme: scheme,
                                view: AnyView(detail.screenshotCard(snapshot.item, at: dynamicTypeSize))))
                    }
                }
            }

            try await appendDecisionCardSurfaces(
                to: &surfaces,
                at: dynamicTypeSize,
                client: client,
                inbox: inbox,
                specification: specification,
                store: store)
            let adjudicationSnapshot = AttentionFixtures.fixture(type: .finding_adjudication)
            let adjudication = adjudicationSnapshot.item
            let routes: [Components.Schemas.AdjudicationRoute] = [.remediate, .park_revision, .park_separate_work]
            let adjudicationValidated = await validatedDecision(
                adjudicationSnapshot,
                drawing: routes.map { AttentionFixtures.findingAdjudicationFixture(route: $0).item })
            let recommendedDetail = DecisionDetailView(
                store: adjudicationValidated.store,
                itemID: adjudication.id,
                loadsAttachments: false,
                showsValidationProgress: false,
                model: adjudicationValidated.model
            )
            let tasks = TaskFixtures.defaultTasks()
            try await appendRunAndTaskSurfaces(
                to: &surfaces,
                at: dynamicTypeSize,
                adjudication: adjudication,
                client: client,
                dispute: dispute,
                inbox: inbox,
                recommendedDetail: recommendedDetail,
                routes: routes,
                specification: specification,
                store: store,
                tasks: tasks)
            try await appendPanelSurfaces(
                to: &surfaces,
                at: dynamicTypeSize,
                adjudication: adjudication,
                client: client,
                health: health,
                inbox: inbox,
                recommendedDetail: recommendedDetail,
                server: server,
                specification: specification,
                store: store,
                tasks: tasks,
                unreachable: unreachable)
            return surfaces
        }

        private func appendClosedQuestionSurfaces(
            to surfaces: inout [Surface], at dynamicTypeSize: DynamicTypeSize
        ) async throws {
            let question = AttentionFixtures.longQuestion()
            let submitted = await validatedDecision(question)
            _ = await submitted.model.submitAnswer(
                .answer_and_retry, message: "Keep the old table for one release so we can roll back.",
                answerRoute: .retry_implementation,
                questionAnswers: [
                    .init(decision_index: 0, option_label: "Copy to a new table, then switch readers"),
                    .init(decision_index: 1, option_label: nil),
                ])
            let answered = try #require(submitted.model.snapshot)
            #expect(submitted.model.appliedRecord != nil)
            let replaced = AttentionFixtures.closedByDaemon(
                question, id: "item-long-question-replaced", cause: .superseded, after: 3600,
                reason: "Replaced by a question about the current candidate.",
                successor: "item-long-question")
            for (name, snapshot, model) in [
                ("answered", answered, submitted.model as DecisionModel?),
                ("route-only", answered, nil),
                ("replaced", replaced, nil),
            ] {
                let detail = DecisionDetailView(
                    store: submitted.store, itemID: snapshot.item.id, loadsAttachments: false,
                    showsValidationProgress: false, now: screenshotNow, servesQuestionOptionAnswers: true,
                    model: model)
                for (suffix, width, scheme) in [
                    ("", canvasWidth, ColorScheme.light), ("-phone-dark", CGFloat(390), ColorScheme.dark),
                ] {
                    surfaces.append(
                        Surface(
                            name: "decision-agent_question-\(name)\(suffix)", width: width, colorScheme: scheme,
                            view: AnyView(
                                detail.screenshotCard(
                                    snapshot.item, at: dynamicTypeSize, compactLayout: width < canvasWidth))))
                }
            }
        }

        private func appendDecisionCardSurfaces(
            to surfaces: inout [Surface],
            at dynamicTypeSize: DynamicTypeSize,
            client: Client,
            inbox: [Components.Schemas.AttentionItemSnapshot],
            specification: Components.Schemas.AttentionItemSnapshot,
            store: InboxStore
        ) async throws {
            var drawnTypes = Set<Components.Schemas.AttentionType>()
            for snapshot in inbox where snapshot.item.status == .open && drawnTypes.insert(snapshot.item._type).inserted
            {
                let graphics = graphicPresentations(for: snapshot.item)
                let detail = DecisionDetailView(
                    store: store,
                    itemID: snapshot.item.id,
                    graphics: graphics,
                    loadsAttachments: false,
                    showsValidationProgress: false,
                    now: screenshotNow
                )
                let drawn: [Components.Schemas.AttentionItem] =
                    switch snapshot.item._type {
                    case .agent_question: [AttentionFixtures.longQuestion().item]
                    case .execution_failure:
                        [
                            AttentionFixtures.quotaFailure().item, AttentionFixtures.invalidEvidenceFailure().item,
                            AttentionFixtures.handoffCheckLossFailure().item,
                            AttentionFixtures.exportRejectedFailure().item,
                        ]
                    default: []
                    }
                let validated = await validatedDecision(snapshot, drawing: drawn)
                let answerableDetail = DecisionDetailView(
                    store: validated.store,
                    itemID: snapshot.item.id,
                    graphics: graphics,
                    loadsAttachments: false,
                    showsValidationProgress: false,
                    now: screenshotNow,
                    model: validated.model
                )
                let proposalFacts =
                    snapshot.item._type == .task_proposal
                    ? Components.Schemas.TaskProposalFactsSnapshot(
                        as_of_revision: snapshot.as_of_revision,
                        entity_version: snapshot.entity_version,
                        item_version: snapshot.item.item_version,
                        proposal_digest: snapshot.item.evidence_snapshot.first?.digest ?? "",
                        supersedes: nil,
                        intent: .implement_subject,
                        expected_cost_units: 12,
                        scope: .init(
                            component_count: 1,
                            declared_path_count: 3,
                            touches_control_plane: false))
                    : nil
                let effectProposalFacts = AttentionFixtures.effectProposalFacts(for: snapshot)
                surfaces.append(
                    Surface(
                        name: "decision-\(snapshot.item._type.rawValue)",
                        view: AnyView(
                            answerableDetail.screenshotCard(
                                snapshot.item,
                                at: dynamicTypeSize,
                                proposalFacts: proposalFacts,
                                effectProposalFacts: effectProposalFacts))))

                if [.review_contradiction, .review_configuration].contains(snapshot.item._type) {
                    surfaces.append(
                        Surface(
                            name: "decision-\(snapshot.item._type.rawValue)-phone",
                            width: 390,
                            view: AnyView(
                                answerableDetail.screenshotCard(
                                    snapshot.item, at: dynamicTypeSize, compactLayout: true))))
                }

                if [.agent_question, .review_dispute, .ready_for_final_review].contains(
                    snapshot.item._type)
                {
                    let openDetail = DecisionDetailView(
                        store: store,
                        itemID: snapshot.item.id,
                        expandsSummaryReports: true,
                        expandedDisclosures: Set(
                            [.runDetails, .recordedContext]
                                + snapshot.item.agent_claims.map { .claimSource($0) }),
                        graphics: graphics,
                        loadsAttachments: false,
                        showsValidationProgress: false,
                        now: screenshotNow)
                    surfaces.append(
                        Surface(
                            name: "decision-\(snapshot.item._type.rawValue)-disclosures-open",
                            view: AnyView(
                                openDetail.screenshotCard(snapshot.item, at: dynamicTypeSize))))
                }

                if snapshot.item._type == .agent_question {
                    let name = "decision-\(snapshot.item._type.rawValue)"
                    for (suffix, width, scheme) in [
                        ("phone", CGFloat(390), ColorScheme.light),
                        ("dark", canvasWidth, ColorScheme.dark),
                        ("phone-dark", CGFloat(390), ColorScheme.dark),
                    ] {
                        surfaces.append(
                            Surface(
                                name: "\(name)-\(suffix)",
                                width: width,
                                colorScheme: scheme,
                                view: AnyView(
                                    answerableDetail.screenshotCard(
                                        snapshot.item,
                                        at: dynamicTypeSize,
                                        compactLayout: width < canvasWidth))))
                    }
                    let long = AttentionFixtures.longQuestion().item
                    for (suffix, width) in [("long", canvasWidth), ("long-phone", CGFloat(390))] {
                        surfaces.append(
                            Surface(
                                name: "\(name)-\(suffix)",
                                width: width,
                                view: AnyView(
                                    answerableDetail.screenshotCard(
                                        long,
                                        at: dynamicTypeSize,
                                        compactLayout: width < canvasWidth))))
                    }
                }

                if snapshot.item._type == .agent_question {
                    let open = AttentionFixtures.longQuestion().item
                    let questions = try #require(AgentQuestionPresentation(open))
                    var firstPicked = AgentQuestionDraft()
                    firstPicked.pick(.option("Copy to a new table, then switch readers"), at: 0, in: questions)
                    _ = firstPicked.moveOn(from: 0, in: questions)
                    let choosing = DecisionDetailView(
                        store: validated.store,
                        itemID: snapshot.item.id,
                        questionDraft: firstPicked,
                        graphics: graphics,
                        loadsAttachments: false,
                        showsValidationProgress: false,
                        now: screenshotNow,
                        servesQuestionOptionAnswers: true,
                        model: validated.model
                    )
                    for (suffix, width) in [("choose", canvasWidth), ("choose-phone", CGFloat(390))] {
                        surfaces.append(
                            Surface(
                                name: "decision-agent_question-\(suffix)",
                                width: width,
                                view: AnyView(
                                    choosing.screenshotCard(
                                        open,
                                        at: dynamicTypeSize,
                                        compactLayout: width < canvasWidth))))
                    }
                    var reopened = firstPicked
                    reopened.pick(.option("Translate for one release"), at: 1, in: questions)
                    reopened.note = "Keep the old table for one release so we can roll back."
                    reopened.activate(0)
                    surfaces.append(
                        Surface(
                            name: "decision-agent_question-reopened-phone-dark",
                            width: 390,
                            colorScheme: .dark,
                            view: AnyView(
                                DecisionDetailView(
                                    store: validated.store,
                                    itemID: snapshot.item.id,
                                    questionDraft: reopened,
                                    graphics: graphics,
                                    loadsAttachments: false,
                                    showsValidationProgress: false,
                                    now: screenshotNow,
                                    servesQuestionOptionAnswers: true,
                                    model: validated.model
                                )
                                .screenshotCard(open, at: dynamicTypeSize, compactLayout: true))))
                    let answeredBefore = DecisionDetailView(
                        store: validated.store,
                        itemID: snapshot.item.id,
                        graphics: graphics,
                        loadsAttachments: false,
                        showsValidationProgress: false,
                        now: screenshotNow,
                        servesQuestionOptionAnswers: true,
                        model: validated.model
                    )
                    for (suffix, width) in [("previous", canvasWidth), ("previous-phone", CGFloat(390))] {
                        surfaces.append(
                            Surface(
                                name: "decision-agent_question-\(suffix)",
                                width: width,
                                view: AnyView(
                                    answeredBefore.screenshotCard(
                                        AttentionFixtures.previouslyAnsweredQuestion().item,
                                        at: dynamicTypeSize,
                                        compactLayout: width < canvasWidth))))
                    }
                    try await appendClosedQuestionSurfaces(to: &surfaces, at: dynamicTypeSize)
                }

                if snapshot.item._type == .execution_failure {
                    surfaces.append(
                        Surface(
                            name: "decision-execution_failure-phone",
                            width: 390,
                            view: AnyView(
                                answerableDetail.screenshotCard(
                                    snapshot.item,
                                    at: dynamicTypeSize,
                                    proposalFacts: proposalFacts, compactLayout: true))))
                    var quota = AttentionFixtures.quotaFailure().item
                    quota.alternate_agents = UsageFixtures.alternateAgentOffers()
                    let quotaDetail = DecisionDetailView(
                        store: validated.store,
                        itemID: snapshot.item.id,
                        graphics: graphics,
                        loadsAttachments: false,
                        showsValidationProgress: false,
                        now: screenshotNow,
                        usagePools: UsageFixtures.alternatesUsagePools(now: screenshotNow),
                        model: validated.model
                    )
                    for (suffix, width) in [("", canvasWidth), ("-phone", CGFloat(390))] {
                        surfaces.append(
                            Surface(
                                name: "decision-execution_failure-quota\(suffix)",
                                width: width,
                                view: AnyView(
                                    quotaDetail.screenshotCard(
                                        quota, at: dynamicTypeSize, compactLayout: width < canvasWidth))))
                    }
                    surfaces.append(
                        Surface(
                            name: "decision-execution_failure-quota-open",
                            width: canvasWidth,
                            view: AnyView(
                                DecisionDetailView(
                                    store: store,
                                    itemID: snapshot.item.id,
                                    expandedDisclosures: [.runDetails, .otherAgents],
                                    graphics: graphics,
                                    loadsAttachments: false,
                                    showsValidationProgress: false,
                                    now: screenshotNow,
                                    usagePools: UsageFixtures.alternatesUsagePools(now: screenshotNow)
                                )
                                .screenshotCard(quota, at: dynamicTypeSize))))
                    var placed = AttentionFixtures.quotaFailure().item
                    placed.execution_failure?.value1.admitted?.value1.isolation_class = "cordoned_host_process"
                    placed.execution_failure?.value1.admitted?.value1.execution_host_id =
                        ExecutionHostFixtures.studioID
                    for (suffix, width) in [("", canvasWidth), ("-phone", CGFloat(390))] {
                        for scheme in [ColorScheme.light, .dark] {
                            surfaces.append(
                                Surface(
                                    name: "decision-execution_failure-host" + suffix
                                        + (scheme == .dark ? "-dark" : ""),
                                    width: width, colorScheme: scheme, nativeAppearance: true,
                                    view: AnyView(
                                        DecisionDetailView(
                                            store: store,
                                            itemID: snapshot.item.id,
                                            expandedDisclosures: [.runDetails],
                                            graphics: graphics,
                                            loadsAttachments: false,
                                            showsValidationProgress: false,
                                            now: screenshotNow
                                        )
                                        .screenshotCard(
                                            placed, at: dynamicTypeSize, compactLayout: width < canvasWidth
                                        )
                                        .environment(\.executionHostNames, ExecutionHostsScreenshots.names))))
                        }
                    }
                    surfaces.append(
                        Surface(
                            name: "decision-execution_failure-invalid_evidence",
                            width: canvasWidth,
                            view: AnyView(
                                answerableDetail.screenshotCard(
                                    AttentionFixtures.invalidEvidenceFailure().item, at: dynamicTypeSize))))
                    for (suffix, failure) in [
                        ("handoff_check", AttentionFixtures.handoffCheckLossFailure()),
                        ("export_rejected", AttentionFixtures.exportRejectedFailure()),
                    ] {
                        surfaces.append(
                            Surface(
                                name: "decision-execution_failure-\(suffix)",
                                width: canvasWidth,
                                view: AnyView(
                                    answerableDetail.screenshotCard(failure.item, at: dynamicTypeSize))))
                    }
                }

                if snapshot.item._type == .effect_proposal {
                    for (suffix, width, scheme) in [
                        ("phone", CGFloat(390), ColorScheme.light),
                        ("dark", canvasWidth, ColorScheme.dark),
                        ("phone-dark", CGFloat(390), ColorScheme.dark),
                    ] {
                        surfaces.append(
                            Surface(
                                name: "decision-effect_proposal-\(suffix)",
                                width: width,
                                colorScheme: scheme,
                                view: AnyView(
                                    answerableDetail.screenshotCard(
                                        snapshot.item,
                                        at: dynamicTypeSize,
                                        effectProposalFacts: effectProposalFacts,
                                        compactLayout: width != canvasWidth))))
                    }
                }

                if snapshot.item._type == .spec_approval {
                    let phoneDetail = DecisionDetailView(
                        store: validated.store,
                        itemID: snapshot.item.id,
                        graphics: graphics,
                        loadsAttachments: false,
                        showsValidationProgress: false,
                        now: screenshotNow,
                        model: validated.model)
                    surfaces.append(
                        Surface(
                            name: "decision-spec_approval-phone",
                            width: 390,
                            view: AnyView(
                                phoneDetail.screenshotCard(
                                    snapshot.item,
                                    at: dynamicTypeSize,
                                    proposalFacts: proposalFacts, compactLayout: true))))
                    let darkDetail = DecisionDetailView(
                        store: validated.store,
                        itemID: snapshot.item.id,
                        graphics: graphics,
                        loadsAttachments: false,
                        showsValidationProgress: false,
                        now: screenshotNow,
                        model: validated.model)
                    surfaces.append(
                        Surface(
                            name: "decision-spec_approval-dark",
                            colorScheme: .dark,
                            view: AnyView(
                                darkDetail.screenshotCard(
                                    snapshot.item,
                                    at: dynamicTypeSize,
                                    proposalFacts: proposalFacts))))
                    let phoneDarkDetail = DecisionDetailView(
                        store: validated.store,
                        itemID: snapshot.item.id,
                        graphics: graphics,
                        loadsAttachments: false,
                        showsValidationProgress: false,
                        now: screenshotNow,
                        model: validated.model)
                    surfaces.append(
                        Surface(
                            name: "decision-spec_approval-phone-dark",
                            width: 390,
                            colorScheme: .dark,
                            view: AnyView(
                                phoneDarkDetail.screenshotCard(
                                    snapshot.item,
                                    at: dynamicTypeSize,
                                    proposalFacts: proposalFacts, compactLayout: true))))

                    for (name, content) in [
                        ("legacy", DecisionSummaryFixtures.specificationLegacy),
                        ("structured", DecisionSummaryFixtures.specificationStructured),
                        ("aligned-specifier", DecisionSummaryFixtures.alignedSpecifier),
                    ] {
                        let summarySnapshot = DecisionSummaryFixtures.snapshot(
                            content: content, type: .spec_approval)
                        for expanded in [false, true] {
                            let summaryDetail = DecisionDetailView(
                                store: store, itemID: summarySnapshot.item.id,
                                expandsSummaryReports: expanded, loadsAttachments: false,
                                showsValidationProgress: false, now: screenshotNow)
                            for width: CGFloat in [720, 390] {
                                for theme in [ColorScheme.light, .dark] {
                                    surfaces.append(
                                        Surface(
                                            name:
                                                "decision-spec_approval-summary-\(name)-\(expanded ? "expanded-tail" : "collapsed")-\(Int(width))-\(theme)",
                                            width: width, colorScheme: theme,
                                            view: AnyView(
                                                summaryDetail.screenshotCard(
                                                    summarySnapshot.item, at: dynamicTypeSize,
                                                    proposalFacts: proposalFacts,
                                                    compactLayout: width == 390
                                                )
                                                .fixedSize(horizontal: false, vertical: true)
                                                .frame(height: expanded ? 1_600 : nil, alignment: .bottom)
                                                .clipped())))
                                }
                            }
                        }
                        if name == "structured" {
                            let reasonDetail = DecisionDetailView(
                                store: store, itemID: summarySnapshot.item.id,
                                expandedDisclosures: [.recordedContext],
                                loadsAttachments: false, showsValidationProgress: false)
                            surfaces.append(
                                Surface(
                                    name: "decision-spec_approval-summary-structured-details",
                                    view: AnyView(
                                        reasonDetail.screenshotCard(
                                            summarySnapshot.item, at: dynamicTypeSize))))
                        }
                    }

                    let revised = AttentionFixtures.revisedSpecification()
                    let revisedStore = InboxStore(client: client)
                    revisedStore.replaceAll(with: [revised])
                    revisedStore.replaceAllConversations(
                        with: AttentionFixtures.defaultConversations())
                    let revisedDetail = DecisionDetailView(
                        store: revisedStore,
                        itemID: revised.item.id,
                        graphics: .init(),
                        loadsAttachments: false,
                        showsValidationProgress: false,
                        now: screenshotNow)
                    surfaces.append(
                        Surface(
                            name: "decision-spec_approval-revised",
                            view: AnyView(
                                revisedDetail.screenshotCard(
                                    revised.item, at: dynamicTypeSize))))
                    surfaces.append(
                        Surface(
                            name: "decision-spec_approval-revised-phone",
                            width: 390,
                            view: AnyView(
                                revisedDetail.screenshotCard(
                                    revised.item, at: dynamicTypeSize, compactLayout: true))))
                    surfaces.append(
                        Surface(
                            name: "decision-spec_approval-revised-dark",
                            colorScheme: .dark,
                            view: AnyView(
                                revisedDetail.screenshotCard(
                                    revised.item, at: dynamicTypeSize))))
                    surfaces.append(
                        Surface(
                            name: "decision-spec_approval-revised-phone-dark",
                            width: 390,
                            colorScheme: .dark,
                            view: AnyView(
                                revisedDetail.screenshotCard(
                                    revised.item, at: dynamicTypeSize, compactLayout: true))))
                    surfaces.append(
                        Surface(
                            name: "decision-spec_approval-specification-reader",
                            width: 720,
                            view: AnyView(
                                revisedDetail.screenshotSpecApprovalReader(
                                    .specification, item: revised.item))))
                    surfaces.append(
                        Surface(
                            name: "decision-spec_approval-specification-reader-phone",
                            width: 390,
                            view: AnyView(
                                revisedDetail.screenshotSpecApprovalReader(
                                    .specification, item: revised.item))))
                    surfaces.append(
                        Surface(
                            name: "decision-spec_approval-specification-reader-dark",
                            width: 720,
                            colorScheme: .dark,
                            view: AnyView(
                                revisedDetail.screenshotSpecApprovalReader(
                                    .specification, item: revised.item))))
                    surfaces.append(
                        Surface(
                            name: "decision-spec_approval-specification-reader-phone-dark",
                            width: 390,
                            colorScheme: .dark,
                            view: AnyView(
                                revisedDetail.screenshotSpecApprovalReader(
                                    .specification, item: revised.item))))
                    surfaces.append(
                        Surface(
                            name: "decision-spec_approval-specification-reader-details",
                            width: 720,
                            view: AnyView(
                                revisedDetail.screenshotSpecApprovalReader(
                                    .specification, item: revised.item,
                                    expandsTechnicalDetails: true))))
                    surfaces.append(
                        Surface(
                            name: "decision-spec_approval-diff-reader",
                            width: 720,
                            view: AnyView(
                                revisedDetail.screenshotSpecApprovalReader(
                                    .diff, item: revised.item))))
                    surfaces.append(
                        Surface(
                            name: "decision-spec_approval-diff-reader-phone",
                            width: 390,
                            view: AnyView(
                                revisedDetail.screenshotSpecApprovalReader(
                                    .diff, item: revised.item))))
                    surfaces.append(
                        Surface(
                            name: "decision-spec_approval-diff-reader-dark",
                            width: 720,
                            colorScheme: .dark,
                            view: AnyView(
                                revisedDetail.screenshotSpecApprovalReader(
                                    .diff, item: revised.item))))
                    surfaces.append(
                        Surface(
                            name: "decision-spec_approval-diff-reader-phone-dark",
                            width: 390,
                            colorScheme: .dark,
                            view: AnyView(
                                revisedDetail.screenshotSpecApprovalReader(
                                    .diff, item: revised.item))))
                }

                if snapshot.item._type == .finding_adjudication {
                    let expandedDetail = DecisionDetailView(
                        store: store,
                        itemID: snapshot.item.id,
                        expandedFindings: ["review-finding-17"],
                        graphics: graphics,
                        loadsAttachments: false,
                        showsValidationProgress: false,
                        now: screenshotNow)
                    surfaces.append(
                        Surface(
                            name: "decision-finding_adjudication-expanded",
                            view: AnyView(
                                expandedDetail.screenshotCard(
                                    snapshot.item,
                                    at: dynamicTypeSize))))
                }

                if snapshot.item._type == .ready_for_final_review {
                    for (name, content) in [
                        ("structured", Optional(DecisionSummaryFixtures.structured)),
                        ("legacy", Optional(DecisionSummaryFixtures.legacy)),
                        ("short", Optional(DecisionSummaryFixtures.change)),
                        ("wrapped", Optional(DecisionSummaryFixtures.wrapped)),
                        ("aligned-implementer", Optional(DecisionSummaryFixtures.alignedImplementer)),
                        ("artifact-only", nil),
                    ] {
                        let summarySnapshot = DecisionSummaryFixtures.snapshot(content: content)
                        for expanded in [false, true]
                        where !expanded || (content != nil && name != "wrapped" && name != "aligned-implementer") {
                            let summaryDetail = DecisionDetailView(
                                store: store, itemID: summarySnapshot.item.id,
                                expandsSummaryReports: expanded, loadsAttachments: false,
                                showsValidationProgress: false, now: screenshotNow)
                            for width: CGFloat in [720, 390] {
                                for theme in [ColorScheme.light, .dark] {
                                    surfaces.append(
                                        Surface(
                                            name:
                                                "decision-ready-summary-\(name)-\(expanded ? "expanded-tail" : "collapsed")-\(Int(width))-\(theme)",
                                            width: width, colorScheme: theme,
                                            view: AnyView(
                                                summaryDetail.screenshotCard(
                                                    summarySnapshot.item, at: dynamicTypeSize,
                                                    compactLayout: width == 390
                                                )
                                                .fixedSize(horizontal: false, vertical: true)
                                                .frame(height: expanded ? 1_600 : nil, alignment: .bottom)
                                                .clipped())))
                                }
                            }
                        }
                    }
                    let readyPreferencesSuite = "FreesideScreenshotReadyPreferences-\(UUID().uuidString)"
                    guard let readyDefaults = UserDefaults(suiteName: readyPreferencesSuite)
                    else {
                        throw ScreenshotError.preferencesUnavailable
                    }
                    defer { readyDefaults.removePersistentDomain(forName: readyPreferencesSuite) }
                    let readyPreferences = DecisionSectionPreferences(defaults: readyDefaults)
                    readyPreferences.evidenceExpanded = true
                    readyPreferences.detailsExpanded = true
                    let readyFoot = DecisionDetailView(
                        store: store,
                        itemID: snapshot.item.id,
                        expandedDisclosures: [.recordedContext],
                        graphics: graphics,
                        loadsAttachments: false,
                        showsValidationProgress: false,
                        now: screenshotNow,
                        sectionPreferences: readyPreferences)
                    surfaces.append(
                        Surface(
                            name: "decision-ready_for_final_review-foot",
                            view: AnyView(
                                readyFoot.screenshotCard(
                                    snapshot.item,
                                    at: dynamicTypeSize))))
                    let joined = AttentionFixtures.publishedTaskReady().item
                    guard
                        let readyTimeline = RunFixtures.defaultTimelines().first(where: {
                            $0.run_id == RunFixtures.readyRunID
                        })
                    else { throw ScreenshotError.missingReadyTimeline }
                    var incompleteTimeline = readyTimeline
                    incompleteTimeline.outcomes?.complete = false
                    func outcomesCard(_ timeline: Components.Schemas.RunTimeline) -> DecisionDetailView {
                        DecisionDetailView(
                            store: store,
                            itemID: snapshot.item.id,
                            expandedDisclosures: [.reviewHistory],
                            graphics: graphics,
                            loadsAttachments: false,
                            showsValidationProgress: false,
                            now: screenshotNow,
                            runTimelines: .init(timelines: [RunFixtures.readyRunID: timeline]))
                    }
                    for (suffix, width) in [("", CGFloat?.none), ("-phone", CGFloat(390))] {
                        surfaces.append(
                            Surface(
                                name: "decision-ready_for_final_review-outcomes\(suffix)",
                                width: width,
                                view: AnyView(
                                    outcomesCard(readyTimeline).screenshotCard(
                                        joined, at: dynamicTypeSize, compactLayout: width != nil))))
                    }
                    surfaces.append(
                        Surface(
                            name: "decision-ready_for_final_review-outcomes_incomplete",
                            view: AnyView(
                                outcomesCard(incompleteTimeline).screenshotCard(joined, at: dynamicTypeSize))))
                    surfaces.append(
                        Surface(
                            name: "decision-ready_for_final_review-stale",
                            view: AnyView(
                                detail.screenshotCard(
                                    AttentionFixtures.staleReady().item, at: dynamicTypeSize))))
                    let deadline = AttentionFixtures.readyWithElapsedChecksDeadline().item
                    for (suffix, width) in [("", CGFloat?.none), ("-phone", CGFloat(390))] {
                        surfaces.append(
                            Surface(
                                name: "decision-ready_for_final_review-deadline\(suffix)",
                                width: width,
                                view: AnyView(
                                    detail.screenshotCard(
                                        deadline, at: dynamicTypeSize, compactLayout: width != nil))))
                    }
                    let requiredCheck = AttentionFixtures.readyWithFailedRequiredCheck().item
                    for (suffix, width) in [("", CGFloat?.none), ("-phone", CGFloat(390))] {
                        surfaces.append(
                            Surface(
                                name: "decision-ready_for_final_review-required-check\(suffix)",
                                width: width,
                                view: AnyView(
                                    detail.screenshotCard(
                                        requiredCheck, at: dynamicTypeSize, compactLayout: width != nil))))
                    }
                    let guided = AttentionFixtures.readyWithReviewGuide().item
                    for (suffix, width) in [("", CGFloat?.none), ("-phone", CGFloat(390))] {
                        surfaces.append(
                            Surface(
                                name: "decision-ready_for_final_review-guide\(suffix)",
                                width: width,
                                view: AnyView(
                                    detail.screenshotCard(
                                        guided, at: dynamicTypeSize, compactLayout: width != nil))))
                    }
                    let trimmed = AttentionFixtures.readyWithTrimmedReviewGuide().item
                    for (suffix, width) in [("", CGFloat?.none), ("-phone", CGFloat(390))] {
                        surfaces.append(
                            Surface(
                                name: "decision-ready_for_final_review-guide_trimmed\(suffix)",
                                width: width,
                                view: AnyView(
                                    detail.screenshotCard(
                                        trimmed, at: dynamicTypeSize, compactLayout: width != nil))))
                    }
                    surfaces.append(
                        Surface(
                            name: "decision-ready_for_final_review-guide_omitted",
                            width: nil,
                            view: AnyView(
                                detail.screenshotCard(
                                    AttentionFixtures.readyWithOmittedReviewGuide().item,
                                    at: dynamicTypeSize))))
                }

                if snapshot.item._type == .publish_blocked {
                    let published = AttentionFixtures.publishBlockedAfterPublication().item
                    surfaces.append(
                        Surface(
                            name: "decision-publish_blocked-after-publication",
                            view: AnyView(
                                detail.screenshotCard(published, at: dynamicTypeSize))))
                    surfaces.append(
                        Surface(
                            name: "decision-publish_blocked-after-publication-phone",
                            width: 390,
                            view: AnyView(
                                detail.screenshotCard(
                                    published,
                                    at: dynamicTypeSize,
                                    compactLayout: true))))
                    let verificationFailed = AttentionFixtures.publishBlockedVerificationFailed().item
                    let verificationFailedVariants: [(String, CGFloat?, ColorScheme)] = [
                        ("", nil, .light), ("-phone", 390, .light), ("-dark", nil, .dark), ("-phone-dark", 390, .dark),
                    ]
                    for (suffix, width, scheme) in verificationFailedVariants {
                        surfaces.append(
                            Surface(
                                name: "decision-publish_blocked-verification-failed" + suffix,
                                width: width,
                                colorScheme: scheme,
                                view: AnyView(
                                    detail.screenshotCard(
                                        verificationFailed,
                                        at: dynamicTypeSize,
                                        compactLayout: width != nil))))
                    }
                }

                if snapshot.item._type == .review_diminishing_returns {
                    surfaces.append(
                        Surface(
                            name: "decision-review_diminishing_returns-phone",
                            width: 390,
                            view: AnyView(
                                detail.screenshotCard(
                                    snapshot.item,
                                    at: dynamicTypeSize,
                                    compactLayout: true))))

                    let driftVariants = [
                        ("over_hardened", AttentionFixtures.reviewDiminishing(cause: .drift_audit)),
                        (
                            "over_hardened-simplify",
                            AttentionFixtures.reviewDiminishing(
                                cause: .drift_audit, simplificationOnContinue: true)
                        ),
                        (
                            "stuck",
                            AttentionFixtures.reviewDiminishing(cause: .drift_audit, verdict: .stuck)
                        ),
                        (
                            "long-reversals",
                            AttentionFixtures.reviewDiminishing(
                                cause: .drift_audit, longReversalList: true)
                        ),
                    ]
                    for (variant, drift) in driftVariants {
                        surfaces.append(
                            Surface(
                                name: "decision-review_diminishing_returns-drift-\(variant)-phone",
                                width: 390,
                                view: AnyView(
                                    detail.screenshotCard(
                                        drift.item,
                                        at: dynamicTypeSize,
                                        compactLayout: true))))
                        surfaces.append(
                            Surface(
                                name: "decision-review_diminishing_returns-drift-\(variant)",
                                view: AnyView(
                                    detail.screenshotCard(drift.item, at: dynamicTypeSize))))
                    }
                    surfaces.append(
                        Surface(
                            name: "decision-review_diminishing_returns-drift-over_hardened-phone-dark",
                            width: 390,
                            colorScheme: .dark,
                            view: AnyView(
                                detail.screenshotCard(
                                    driftVariants[0].1.item,
                                    at: dynamicTypeSize,
                                    compactLayout: true))))

                    let preferencesSuite = "FreesideScreenshotDiminishingPreferences-\(UUID().uuidString)"
                    guard let preferencesDefaults = UserDefaults(suiteName: preferencesSuite) else {
                        throw ScreenshotError.preferencesUnavailable
                    }
                    defer { preferencesDefaults.removePersistentDomain(forName: preferencesSuite) }
                    let footPreferences = DecisionSectionPreferences(
                        defaults: preferencesDefaults)
                    footPreferences.detailsExpanded = true
                    let footDetail = DecisionDetailView(
                        store: store,
                        itemID: snapshot.item.id,
                        expandedDisclosures: [.recordedContext],
                        graphics: graphics,
                        loadsAttachments: false,
                        showsValidationProgress: false,
                        now: screenshotNow,
                        sectionPreferences: footPreferences)
                    surfaces.append(
                        Surface(
                            name: "decision-review_diminishing_returns-foot",
                            view: AnyView(
                                footDetail.screenshotCard(
                                    snapshot.item,
                                    at: dynamicTypeSize))))
                }
            }

        }

        private func appendRunAndTaskSurfaces(
            to surfaces: inout [Surface],
            at dynamicTypeSize: DynamicTypeSize,
            adjudication: Components.Schemas.AttentionItem,
            client: Client,
            dispute: Components.Schemas.AttentionItemSnapshot,
            inbox: [Components.Schemas.AttentionItemSnapshot],
            recommendedDetail: DecisionDetailView,
            routes: [Components.Schemas.AdjudicationRoute],
            specification: Components.Schemas.AttentionItemSnapshot,
            store: InboxStore,
            tasks: [Components.Schemas.TaskSnapshot]
        ) async throws {
            let preferencesSuite = "FreesideScreenshotFootPreferences-\(UUID().uuidString)"
            guard let preferencesDefaults = UserDefaults(suiteName: preferencesSuite) else {
                throw ScreenshotError.preferencesUnavailable
            }
            defer { preferencesDefaults.removePersistentDomain(forName: preferencesSuite) }
            let footPreferences = DecisionSectionPreferences(defaults: preferencesDefaults)
            footPreferences.evidenceExpanded = true
            footPreferences.detailsExpanded = true
            let footDetail = DecisionDetailView(
                store: store,
                itemID: adjudication.id,
                expandedDisclosures: [.recordedContext],
                showsValidationProgress: false,
                sectionPreferences: footPreferences)
            var equallyWeighted = adjudication
            equallyWeighted.recommendation = nil
            surfaces.append(
                Surface(
                    name: "decision-finding_adjudication-equally-weighted",
                    view: AnyView(
                        recommendedDetail.screenshotCard(
                            equallyWeighted, at: dynamicTypeSize))))
            surfaces.append(
                Surface(
                    name: "decision-finding_adjudication-recommended-phone",
                    width: 390,
                    view: AnyView(
                        recommendedDetail.screenshotCard(
                            adjudication, at: dynamicTypeSize, compactLayout: true))))
            surfaces.append(
                Surface(
                    name: "decision-finding_adjudication-equally-weighted-phone",
                    width: 390,
                    view: AnyView(
                        recommendedDetail.screenshotCard(
                            equallyWeighted, at: dynamicTypeSize, compactLayout: true))))
            surfaces.append(
                Surface(
                    name: "decision-finding_adjudication-recommended",
                    view: AnyView(
                        recommendedDetail.screenshotCard(adjudication, at: dynamicTypeSize))))
            for route in routes {
                let single = AttentionFixtures.findingAdjudicationFixture(route: route).item
                surfaces.append(
                    Surface(
                        name: "decision-finding_adjudication-\(route.rawValue)",
                        view: AnyView(
                            recommendedDetail.screenshotCard(single, at: dynamicTypeSize))))
                surfaces.append(
                    Surface(
                        name: "decision-finding_adjudication-\(route.rawValue)-phone",
                        width: 390,
                        view: AnyView(
                            recommendedDetail.screenshotCard(
                                single, at: dynamicTypeSize, compactLayout: true))))
            }
            surfaces.append(
                Surface(
                    name: "decision-finding_adjudication-foot",
                    view: AnyView(
                        footDetail.screenshotCard(
                            adjudication,
                            at: dynamicTypeSize))))
            surfaces.append(
                Surface(
                    name: "decision-finding_adjudication-foot-phone",
                    width: 390,
                    view: AnyView(
                        footDetail.screenshotCard(
                            adjudication,
                            at: dynamicTypeSize,
                            compactLayout: true))))

            var question = AttentionFixtures.fixture(type: .agent_question).item
            question.recommendation = .init(
                value1: .init(
                    action: .stop,
                    reason: "Stopping avoids applying an unreviewed answer.",
                    source: .daemon_policy,
                    provenance: .init(
                        daemon_policy: .init(
                            value1: .init(
                                rule_digest: "sha256:rule-agent-question-stop",
                                input_digest: "sha256:input-agent-question-stop"))),
                    confidence: nil))
            let destructiveRecommendation = DecisionDetailView(
                store: store,
                itemID: question.id,
                loadsAttachments: false,
                showsValidationProgress: false
            )
            surfaces.append(
                Surface(
                    name: "decision-agent_question-recommended-stop",
                    view: AnyView(
                        destructiveRecommendation.screenshotCard(
                            question, at: dynamicTypeSize))))

            let cache = InMemoryCacheStore()
            let runs = RunFixtures.defaultRuns()
            try cache.save(
                .init(
                    cursors: .init(
                        syncEpoch: "screenshot-epoch",
                        lastFullSnapshotRevision: 12,
                        highestObservedServerRevision: 12
                    ),
                    attentionItems: inbox,
                    runs: runs,
                    schedules: RunFixtures.defaultSchedules(),
                    runTimelines: RunFixtures.defaultTimelines() + [RunFixtures.refreshedHistoryTimeline()],
                    tasks: TaskFixtures.defaultTasks()
                ))
            let coordinator = SyncCoordinator(client: client, cache: cache)
            guard let activeRun = runs.first(where: { $0.run.id == RunFixtures.activeRunID }) else {
                throw ScreenshotError.missingActiveRun
            }
            guard let retryTask = tasks.first(where: { $0.task.id == TaskFixtures.retryTaskID }) else {
                throw ScreenshotError.missingRetryTask
            }
            surfaces += try unifiedListSurfaces(inbox: inbox, tasks: tasks, runs: runs)
            let namedRows = ["task-campaign-freeside-ready", TaskFixtures.retryTaskID, TaskFixtures.legacyTaskID]
                .compactMap { id in tasks.first { $0.task.id == id } }
            for colorScheme in [ColorScheme.light, .dark] {
                for contrast in [LaunchInputs.Contrast.standard, .increased] {
                    surfaces.append(
                        Surface(
                            name: "tasks-names-\(colorScheme)-\(contrast)",
                            width: 640,
                            colorScheme: colorScheme,
                            contrast: contrast,
                            view: AnyView(
                                VStack(spacing: 12) {
                                    ForEach(namedRows, id: \.task.id) { snapshot in
                                        TaskRowView(
                                            task: snapshot.task,
                                            position: TaskDisplay.position(snapshot.task, runs: runs),
                                            time: .listed(snapshot.task, runs: runs),
                                            isSelected: false,
                                            now: RunFixtures.screenshotInstant)
                                    }
                                }
                                .padding()
                                .background(Color.sidebarGround)
                            )))
                }
            }
            var secondEqualName = retryTask
            secondEqualName.task.id = "task-\(RunFixtures.readyRunID)"
            secondEqualName.task.created_at = retryTask.task.created_at.addingTimeInterval(-26 * 3600)
            let equalNameTasks = [retryTask, secondEqualName]
            let equalNameAmbiguous = TaskDisplay.ambiguousTaskIDs(equalNameTasks)
            for colorScheme in [ColorScheme.light, .dark] {
                for (width, tail) in [(CGFloat(320), ""), (390, "-390")] {
                    surfaces.append(
                        Surface(
                            name: "tasks-equal-names" + tail + (colorScheme == .dark ? "-dark" : ""),
                            width: width,
                            colorScheme: colorScheme,
                            view: AnyView(
                                VStack(spacing: 12) {
                                    ForEach(equalNameTasks, id: \.task.id) { snapshot in
                                        TaskRowView(
                                            task: snapshot.task,
                                            position: TaskDisplay.position(snapshot.task, runs: runs),
                                            time: .listed(snapshot.task, runs: runs),
                                            isSelected: false,
                                            now: RunFixtures.screenshotInstant,
                                            showsIdentifier: equalNameAmbiguous.contains(snapshot.task.id))
                                    }
                                }
                                .padding()
                                .background(Color.sidebarGround)
                            )))
                }
            }
            for colorScheme in [ColorScheme.light, .dark] {
                surfaces.append(
                    Surface(
                        name: "tasks-selected-differentiate-without-color"
                            + (colorScheme == .dark ? "-dark" : ""),
                        width: 560,
                        colorScheme: colorScheme,
                        view: AnyView(
                            VStack(spacing: 8) {
                                ForEach([false, true], id: \.self) { isSelected in
                                    TaskRowView(
                                        task: retryTask.task,
                                        position: TaskDisplay.position(retryTask.task, runs: runs),
                                        time: .listed(retryTask.task, runs: runs),
                                        isSelected: isSelected,
                                        now: RunFixtures.screenshotInstant)
                                }
                            }
                            .padding()
                            .background(Color.sidebarGround)
                        )))
            }
            surfaces.append(
                Surface(
                    name: "tasks-row-sidebar",
                    width: 320,
                    view: AnyView(
                        TaskRowView(
                            task: retryTask.task,
                            position: TaskDisplay.position(retryTask.task, runs: runs),
                            time: .listed(retryTask.task, runs: runs),
                            isSelected: true,
                            now: RunFixtures.screenshotInstant
                        )
                        .padding()
                        .background(Color.sidebarGround)
                    )))
            guard
                let retryTimeline = TaskFixtures.defaultTimelines().first(where: {
                    $0.task_id == TaskFixtures.retryTaskID
                })
            else {
                throw ScreenshotError.missingRetryTask
            }
            let approvalFixture = TaskFixtures.approvedCampaign()
            for scheme in [ColorScheme.light, .dark] {
                let dispute = TaskProgressFixtures.make("Review dispute")
                surfaces.append(
                    Surface(
                        name: "task-review-dispute-\(scheme)", width: 390,
                        colorScheme: scheme, nativeAppearance: true,
                        view: AnyView(
                            TaskRowView(
                                task: dispute.task, position: dispute.position,
                                time: .listed(dispute.task, runs: dispute.runs, history: dispute.history),
                                now: RunFixtures.screenshotInstant
                            ).padding())))
            }
            for (group, names) in TaskProgressFixtures.groups.enumerated() {
                for width in [CGFloat(320), CGFloat(390)] {
                    for scheme in [ColorScheme.light, .dark] {
                        surfaces.append(
                            Surface(
                                name: "task-progress-\(group)-\(Int(width))-\(scheme)",
                                width: width, colorScheme: scheme, nativeAppearance: true,
                                view: AnyView(
                                    VStack(alignment: .leading, spacing: 16) {
                                        ForEach(names, id: \.self) { name in
                                            let fixture = TaskProgressFixtures.make(name)
                                            Text(name).font(FreesideFont.subheadline)
                                            TaskRowView(
                                                task: fixture.task, position: fixture.position,
                                                time: .listed(
                                                    fixture.task, runs: fixture.runs, history: fixture.history),
                                                now: RunFixtures.screenshotInstant)
                                        }
                                    }.padding())))
                    }
                }
            }
            for (group, names) in HoldPresentationFixtures.groups.enumerated() {
                for width in [CGFloat(320), CGFloat(390), CGFloat(820)] {
                    for scheme in [ColorScheme.light, .dark] {
                        surfaces.append(
                            Surface(
                                name: "task-holds-\(group)-\(Int(width))-\(scheme)",
                                width: width, colorScheme: scheme, nativeAppearance: true,
                                view: AnyView(
                                    VStack(alignment: .leading, spacing: 16) {
                                        ForEach(names, id: \.self) { name in
                                            let fixture = HoldPresentationFixtures.make(name)
                                            Text(name).font(FreesideFont.subheadline)
                                            TaskRowView(
                                                task: fixture.task, position: fixture.position,
                                                time: .listed(
                                                    fixture.task, runs: fixture.runs, history: fixture.history),
                                                now: RunFixtures.screenshotInstant)
                                        }
                                    }.padding())))
                    }
                }
            }
            let holdCalloutNames = ["Usage pool", "Capacity", "Input unavailable", "Stop requested beside capacity"]
            let holdCalloutHeaders = try holdCalloutNames.map { name in
                let fixture = HoldPresentationFixtures.make(name)
                var task = approvalFixture.task
                task.task = fixture.task
                let cache = InMemoryCacheStore()
                try cache.save(
                    .init(
                        cursors: .init(
                            syncEpoch: "hold-epoch", lastFullSnapshotRevision: task.as_of_revision,
                            highestObservedServerRevision: task.as_of_revision),
                        attentionItems: fixture.items, runs: fixture.runs, tasks: [task],
                        taskTimelines: [fixture.history].compactMap { $0 }))
                let coordinator = SyncCoordinator(
                    client: APIClientFactory.mock(server: MockServer()), cache: cache)
                return (
                    name,
                    AnyView(
                        TaskPageView(
                            coordinator: coordinator, snapshot: task, onOpenRun: { _ in },
                            screenshotTimeline: fixture.history
                        )
                        .header(fixture.history))
                )
            }
            var reentry = TaskStageFixtures.page(TaskHistoryFixtures.externallyReviewed(requested: false))
            reentry.runs[0].run.outcome = .pending
            reentry.runs[0].run.latest_milestone = .init(value1: .publication_ready)
            var reentryTask = approvalFixture.task
            reentryTask.task = reentry.task
            let reentryCache = InMemoryCacheStore()
            try reentryCache.save(
                .init(
                    cursors: .init(
                        syncEpoch: "reentry-epoch", lastFullSnapshotRevision: reentryTask.as_of_revision,
                        highestObservedServerRevision: reentryTask.as_of_revision),
                    attentionItems: reentry.items, runs: reentry.runs, tasks: [reentryTask],
                    taskTimelines: [reentry.history].compactMap { $0 }))
            let reentryCoordinator = SyncCoordinator(
                client: APIClientFactory.mock(server: MockServer()), cache: reentryCache)
            let reentryPosition = TaskDisplay.position(
                reentry.task, runs: reentry.runs, attentionItems: reentry.items, history: reentry.history,
                stage: TaskDisplay.currentStage(reentry.task, runs: reentry.runs, history: reentry.history))
            for scheme in [ColorScheme.light, .dark] {
                surfaces.append(
                    Surface(
                        name: "task-external-review-stage-390-\(scheme)", width: 390, colorScheme: scheme,
                        nativeAppearance: true,
                        view: AnyView(
                            VStack(alignment: .leading, spacing: 28) {
                                TaskRowView(
                                    task: reentry.task, position: reentryPosition,
                                    time: .listed(reentry.task, runs: reentry.runs, history: reentry.history),
                                    now: RunFixtures.screenshotInstant)
                                TaskPageView(
                                    coordinator: reentryCoordinator, snapshot: reentryTask, onOpenRun: { _ in },
                                    screenshotTimeline: reentry.history
                                ).header(reentry.history)
                            }
                            .padding(24)
                            .foregroundStyle(Color.ink)
                            .background(Color.ground))))
            }
            for width in [CGFloat(820), CGFloat(390)] {
                for scheme in [ColorScheme.light, .dark] {
                    surfaces.append(
                        Surface(
                            name: "task-hold-callout-\(Int(width))-\(scheme)",
                            width: width, colorScheme: scheme, nativeAppearance: true,
                            view: AnyView(
                                VStack(alignment: .leading, spacing: 28) {
                                    ForEach(holdCalloutHeaders, id: \.0) { _, header in
                                        header
                                    }
                                }
                                .padding(24)
                                .foregroundStyle(Color.ink)
                                .background(Color.ground))))
                }
            }
            for (name, slug) in [
                ("Machine capacity", "machine-capacity"), ("Usage pool", "usage-pool"),
                ("Quota window", "quota-window"), ("Model unserved", "model-unserved"),
                ("Cordoned launch", "cordoned-launch"), ("Cordoned launch unset", "cordoned-launch-unset"),
            ] {
                let wait = HoldPresentationFixtures.make(name)
                var waitTask = approvalFixture.task
                waitTask.task = wait.task
                let waitCache = InMemoryCacheStore()
                try waitCache.save(
                    .init(
                        cursors: .init(
                            syncEpoch: "\(slug)-epoch", lastFullSnapshotRevision: waitTask.as_of_revision,
                            highestObservedServerRevision: waitTask.as_of_revision),
                        attentionItems: wait.items, runs: wait.runs, tasks: [waitTask],
                        taskTimelines: [wait.history].compactMap { $0 }))
                let waitCoordinator = SyncCoordinator(
                    client: APIClientFactory.mock(server: MockServer()), cache: waitCache)
                waitCoordinator.daemonFeatures = [.parked_task_move]
                for width in [CGFloat(390), CGFloat(820)] {
                    for scheme in [ColorScheme.light, .dark] {
                        surfaces.append(
                            Surface(
                                name: "task-hold-\(slug)-\(Int(width))-\(scheme)", width: width,
                                colorScheme: scheme, nativeAppearance: true,
                                view: AnyView(
                                    VStack(alignment: .leading, spacing: 28) {
                                        TaskRowView(
                                            task: wait.task, position: wait.position,
                                            time: .listed(wait.task, runs: wait.runs, history: wait.history),
                                            now: RunFixtures.screenshotInstant)
                                        TaskPageView(
                                            coordinator: waitCoordinator, snapshot: waitTask, onOpenRun: { _ in },
                                            screenshotTimeline: wait.history
                                        ).header(wait.history)
                                    }
                                    .padding(24)
                                    .foregroundStyle(Color.ink)
                                    .background(Color.ground))))
                    }
                }
            }
            let longConversation = AttentionFixtures.longConversation()
            let longMessageIDs: Set<String> = [
                AttentionFixtures.longPlainMessageID, AttentionFixtures.longCodeMessageID,
                AttentionFixtures.longAttachmentMessageID,
            ]
            for (state, expanded) in [("collapsed", Set<String>()), ("expanded", longMessageIDs)] {
                for width in [CGFloat(560), CGFloat(390)] {
                    for scheme in [ColorScheme.light, .dark] {
                        surfaces.append(
                            Surface(
                                name: "conversation-long-\(state)-\(Int(width))-\(scheme)",
                                width: width, colorScheme: scheme, nativeAppearance: true,
                                view: AnyView(
                                    ConversationView(
                                        snapshot: longConversation,
                                        attachments: store.attachments,
                                        loadsAttachments: false,
                                        now: screenshotNow,
                                        rendersInteractiveControls: false,
                                        initiallyExpandedMessageIDs: expanded
                                    )
                                    .padding(16)
                                    .background(Color.ground))))
                    }
                }
            }
            var authorsConversation = longConversation
            authorsConversation.conversation.messages = [
                .init(
                    id: "msg-authors-user", conversation_id: longConversation.conversation.id, sequence: 1,
                    author: .user, body: "Can the revised spec preserve the existing migration order?",
                    attachments: [], created_at: screenshotNow.addingTimeInterval(-180)),
                .init(
                    id: "msg-authors-daemon", conversation_id: longConversation.conversation.id, sequence: 2,
                    author: .daemon, body: "The agent's reply was not delivered. The question was sent again.",
                    attachments: [], created_at: screenshotNow.addingTimeInterval(-120)),
                .init(
                    id: "msg-authors-agent", conversation_id: longConversation.conversation.id, sequence: 3,
                    author: .agent, body: "Yes. The revision keeps the order and narrows the rollback step.",
                    attachments: [], created_at: screenshotNow.addingTimeInterval(-60)),
            ]
            for scheme in [ColorScheme.light, .dark] {
                surfaces.append(
                    Surface(
                        name: "conversation-authors-\(scheme)",
                        width: 560, colorScheme: scheme, nativeAppearance: true,
                        view: AnyView(
                            ConversationView(
                                snapshot: authorsConversation,
                                attachments: store.attachments,
                                loadsAttachments: false,
                                now: screenshotNow,
                                rendersInteractiveControls: false
                            )
                            .padding(16)
                            .background(Color.ground))))
            }
            var failedImplementation = approvalFixture.runs[0]
            failedImplementation.run.outcome = .failed
            failedImplementation.run.lifecycle = .finished
            failedImplementation.run.latest_milestone = .init(value1: .terminal_recorded)
            for width in [CGFloat(820), CGFloat(390)] {
                for scheme in [ColorScheme.light, .dark] {
                    surfaces.append(
                        Surface(
                            name: "task-approval-\(Int(width))-\(scheme)", width: width, colorScheme: scheme,
                            nativeAppearance: true,
                            view: AnyView(
                                VStack(alignment: .leading, spacing: 16) {
                                    ForEach([false, true], id: \.self) { failed in
                                        Text(
                                            failed
                                                ? "Approved specification, failed implementation"
                                                : "Approved specification"
                                        )
                                        .font(FreesideFont.subheadline)
                                        TaskRowView(
                                            task: approvalFixture.task.task,
                                            position: TaskDisplay.position(
                                                approvalFixture.task.task,
                                                runs: failed ? [failedImplementation] : approvalFixture.runs,
                                                history: approvalFixture.history),
                                            time: .listed(
                                                approvalFixture.task.task,
                                                runs: failed ? [failedImplementation] : approvalFixture.runs,
                                                history: approvalFixture.history),
                                            now: RunFixtures.screenshotInstant)
                                    }
                                }.padding())))
                }
            }
            let publishedRun = try #require(RunFixtures.defaultRuns().first { $0.run.id == RunFixtures.completedRunID })
            let completeHistory = TaskHistoryFixtures.history(.published)
            let historyCoordinator = try TaskHistoryFixtures.coordinator(completeHistory)
            for width in [CGFloat(820), CGFloat(390)] {
                for scheme in [ColorScheme.light, .dark] {
                    surfaces.append(
                        Surface(
                            name: "task-history-\(Int(width))-\(scheme)", width: width, colorScheme: scheme,
                            nativeAppearance: true,
                            view: AnyView(
                                TaskPageView(
                                    coordinator: historyCoordinator,
                                    snapshot: TaskHistoryFixtures.snapshot(completeHistory),
                                    onOpenRun: { _ in }
                                ).screenshotContent(completeHistory))))
                }
            }
            let emptyHistory = TaskHistoryFixtures.history(.creation)
            let emptyTask = TaskHistoryFixtures.snapshot(emptyHistory)
            let emptyServer = MockServer(runs: [], tasks: [emptyTask])
            let emptyCoordinator = SyncCoordinator(
                client: APIClientFactory.mock(server: emptyServer), cache: InMemoryCacheStore())
            await emptyCoordinator.bootstrap()
            await emptyCoordinator.refreshTaskTimeline(for: emptyTask.task.id)
            let loadedEmptyHistory = try #require(emptyCoordinator.taskTimelinesByTaskID[emptyTask.task.id])
            #expect(emptyCoordinator.taskTimelineLoadStates[emptyTask.task.id] == .loaded)
            let failedServer = MockServer()
            let failedCoordinator = try TaskHistoryFixtures.coordinator(completeHistory, server: failedServer)
            await failedServer.setBeforeRespond { _ in throw MockServer.ForcedStatus(500) }
            await failedCoordinator.refreshTaskTimeline(for: completeHistory.task_id)
            #expect(failedCoordinator.taskTimelineLoadStates[completeHistory.task_id] == .unavailable)
            let revisedHistory = TaskHistoryFixtures.history(.revised)
            let revisedCoordinator = try TaskHistoryFixtures.coordinator(revisedHistory)
            let externalHistory = TaskHistoryFixtures.externallyReviewed(requested: false)
            let externalCoordinator = try TaskHistoryFixtures.coordinator(externalHistory)
            for (name, history, display) in [
                ("empty", loadedEmptyHistory, emptyCoordinator),
                ("failed", completeHistory, failedCoordinator),
                ("revised", revisedHistory, revisedCoordinator),
                ("external-review", externalHistory, externalCoordinator),
            ] {
                for scheme in [ColorScheme.light, .dark] {
                    surfaces.append(
                        Surface(
                            name: "task-history-\(name)-390-\(scheme)", width: 390, colorScheme: scheme,
                            nativeAppearance: true,
                            view: AnyView(
                                TaskPageView(
                                    coordinator: display, snapshot: TaskHistoryFixtures.snapshot(history),
                                    onOpenRun: { _ in }
                                ).screenshotContent(history))))
                }
            }
            let everythingOpen = TaskTimelineDisclosurePreferences(defaults: nil)
            for section in revisedHistory.sections {
                everythingOpen.setExpanded(true, .campaign(section.campaign_id), taskID: revisedHistory.task_id)
                for run in section.runs {
                    everythingOpen.setExpanded(true, .run(run.run_id), taskID: revisedHistory.task_id)
                    everythingOpen.setExpanded(true, .runDetails(run.run_id), taskID: revisedHistory.task_id)
                }
            }
            let freshCoordinator = try TaskHistoryFixtures.coordinator(revisedHistory)
            freshCoordinator.store.freshness = .fresh
            #expect(freshCoordinator.taskStop.unavailableReason == nil)
            for (width, scheme) in [(CGFloat(820), ColorScheme.light), (390, .dark)] {
                surfaces.append(
                    Surface(
                        name: "task-history-revised-fresh-\(Int(width))-\(scheme)", width: width,
                        colorScheme: scheme, nativeAppearance: true,
                        view: AnyView(
                            TaskPageView(
                                coordinator: freshCoordinator,
                                snapshot: TaskHistoryFixtures.snapshot(revisedHistory), onOpenRun: { _ in }
                            ).screenshotContent(revisedHistory))))
            }
            surfaces.append(
                Surface(
                    name: "task-history-revised-all-open-820-light", width: 820, nativeAppearance: true,
                    view: AnyView(
                        TaskPageView(
                            coordinator: revisedCoordinator,
                            snapshot: TaskHistoryFixtures.snapshot(revisedHistory), onOpenRun: { _ in }
                        ).screenshotContent(revisedHistory, disclosures: everythingOpen))))
            var heldHistory = revisedHistory
            let heldSection = heldHistory.sections.count - 1
            let heldRunID = heldHistory.sections[heldSection].runs[0].run_id
            heldHistory.sections[heldSection].runs[0].hold = .init(
                value1: ExecutionHostFixtures.hold(runID: heldRunID))
            for (width, scheme) in [
                (CGFloat(820), ColorScheme.light), (820, .dark), (390, .light), (390, .dark),
            ] {
                surfaces.append(
                    Surface(
                        name: "task-hold-run-details-\(Int(width))-\(scheme)", width: width, colorScheme: scheme,
                        nativeAppearance: true,
                        view: AnyView(
                            TaskPageView(
                                coordinator: revisedCoordinator,
                                snapshot: TaskHistoryFixtures.snapshot(heldHistory), onOpenRun: { _ in }
                            )
                            .screenshotContent(heldHistory, disclosures: everythingOpen)
                            .environment(\.executionHostNames, ExecutionHostsScreenshots.names))))
            }
            for (name, scenario) in [
                ("specification", TaskStageFixtures.Scenario.specification), ("implementation", .implementation),
                ("review", .review), ("verification-held", .verification),
            ] {
                let page = TaskStageFixtures.page(scenario)
                let history = try #require(page.history)
                let stage = try TaskStageFixtures.coordinator(page)
                for width in [CGFloat(820), CGFloat(390)] {
                    for scheme in [ColorScheme.light, .dark] {
                        surfaces.append(
                            Surface(
                                name: "task-stage-\(name)-\(Int(width))-\(scheme)", width: width,
                                colorScheme: scheme, nativeAppearance: true,
                                view: AnyView(
                                    TaskPageView(
                                        coordinator: stage.coordinator, snapshot: stage.task, onOpenRun: { _ in }
                                    ).screenshotContent(history))))
                    }
                }
            }
            let markersPage = TaskStageFixtures.page(.returned)
            let markersHistory = try #require(markersPage.history)
            let markers = try TaskStageFixtures.coordinator(markersPage)
            for scheme in [ColorScheme.light, .dark] {
                for contrast in [LaunchInputs.Contrast.standard, .increased] {
                    surfaces.append(
                        Surface(
                            name: "task-stage-markers-\(scheme)-\(contrast)", width: 390, colorScheme: scheme,
                            contrast: contrast, nativeAppearance: true,
                            view: AnyView(
                                TaskPageView(
                                    coordinator: markers.coordinator, snapshot: markers.task, onOpenRun: { _ in }
                                ).screenshotContent(markersHistory))))
                }
            }
            let publishedTask = try #require(tasks.first { $0.task.id == publishedRun.run.task_id })
            var publishedTimeline = try #require(
                RunFixtures.defaultTimelines().first { $0.run_id == publishedRun.run.id })
            var publishedRound = RunFixtures.reviewRound(.completed, availability: .available)
            publishedRound.invocation_id = "review-published-1"
            publishedTimeline.review = .init(value1: .init(rounds: [publishedRound]))
            let publishedCoordinator = SyncCoordinator(
                client: APIClientFactory.mock(server: MockServer(timelines: [publishedTimeline])),
                cache: InMemoryCacheStore())
            await publishedCoordinator.bootstrap()
            await publishedCoordinator.refreshTaskTimeline(for: publishedTask.task.id)
            await publishedCoordinator.refreshTimeline(for: publishedRun.run.id)
            let publishedHistory = try #require(publishedCoordinator.taskTimelinesByTaskID[publishedTask.task.id])
            for width in [CGFloat(820), CGFloat(390)] {
                for scheme in [ColorScheme.light, .dark] {
                    surfaces.append(
                        Surface(
                            name: "task-published-review-\(Int(width))-\(scheme == .dark ? "dark" : "light")",
                            width: width, colorScheme: scheme, nativeAppearance: true,
                            view: AnyView(
                                TaskPageView(
                                    coordinator: publishedCoordinator, snapshot: publishedTask, onOpenRun: { _ in }
                                )
                                .screenshotContent(publishedHistory))))
                }
            }
            let legacyTask = try #require(tasks.first { $0.task.id == TaskFixtures.legacyTaskID })
            var legacyTimeline = try #require(
                RunFixtures.defaultTimelines().first { $0.run_id == RunFixtures.legacyRunID })
            legacyTimeline.review = .init(value1: .init(rounds: [publishedRound]))
            let legacyCoordinator = SyncCoordinator(
                client: APIClientFactory.mock(server: MockServer(timelines: [legacyTimeline])),
                cache: InMemoryCacheStore())
            await legacyCoordinator.bootstrap()
            await legacyCoordinator.refreshTaskTimeline(for: legacyTask.task.id)
            await legacyCoordinator.refreshTaskReviews(for: legacyTask.task.id)
            let legacyHistory = try #require(legacyCoordinator.taskTimelinesByTaskID[legacyTask.task.id])
            for scheme in [ColorScheme.light, .dark] {
                surfaces.append(
                    Surface(
                        name: "task-legacy-review-390-\(scheme == .dark ? "dark" : "light")",
                        width: 390, colorScheme: scheme, nativeAppearance: true,
                        view: AnyView(
                            TaskPageView(
                                coordinator: legacyCoordinator, snapshot: legacyTask, onOpenRun: { _ in }
                            )
                            .screenshotContent(legacyHistory))))
            }
            surfaces.append(
                Surface(
                    name: "task-page-parked",
                    view: AnyView(
                        TaskPageView(coordinator: coordinator, snapshot: retryTask, onOpenRun: { _ in })
                            .screenshotContent(retryTimeline)
                    )))
            surfaces.append(
                Surface(
                    name: "task-page-parked-390",
                    width: 390,
                    view: AnyView(
                        TaskPageView(coordinator: coordinator, snapshot: retryTask, onOpenRun: { _ in })
                            .screenshotContent(retryTimeline)
                    )))
            var linedTask = retryTask
            let reviewerLine = UsageFixtures.agentSelection("codex-primary")
            linedTask.task.task_lines = [
                .init(
                    id: "sha256:" + String(repeating: "d", count: 64), task_id: retryTask.task.id, role: .reviewer,
                    agent: nil, selection: .init(value1: reviewerLine), version: 1, predecessor_id: nil,
                    source: .submit_task, set_by: "command-screenshot", set_at: RunFixtures.screenshotInstant,
                    provenance: nil)
            ]
            var linedState = try #require(cache.load())
            linedState.tasks = linedState.tasks.map { $0.task.id == retryTask.task.id ? linedTask : $0 }
            for state in ["unanswered", "refused"] {
                let lineCache = InMemoryCacheStore()
                try lineCache.save(linedState)
                let lineCoordinator = SyncCoordinator(client: client, cache: lineCache)
                if state == "unanswered" {
                    let saved = lineCoordinator.retainTaskLineChange(
                        PendingTaskLineChange(
                            command: .init(
                                command_id: "line-change-screenshot", device_id: lineCoordinator.store.device.deviceID,
                                payload: .change_task_line(
                                    .init(
                                        kind: .change_task_line, task_id: retryTask.task.id, role: .reviewer,
                                        selection: nil))),
                            syncEpoch: "screenshot-epoch"))
                    #expect(saved)
                } else {
                    lineCoordinator.taskLineChangeFailure = .init(
                        taskID: retryTask.task.id,
                        message: TaskLineChangeModel.runningMessage(role: .reviewer, task: linedTask.task))
                }
                for width in [CGFloat(820), CGFloat(390)] {
                    for scheme in [ColorScheme.light, .dark] {
                        surfaces.append(
                            Surface(
                                name: "task-page-line-change-\(state)-\(Int(width))-\(scheme)", width: width,
                                colorScheme: scheme, nativeAppearance: true,
                                view: AnyView(
                                    TaskPageView(coordinator: lineCoordinator, snapshot: linedTask, onOpenRun: { _ in })
                                        .screenshotContent(retryTimeline))))
                    }
                }
            }
            surfaces.append(
                Surface(
                    name: "task-page-details",
                    view: AnyView(
                        TaskPageView(coordinator: coordinator, snapshot: retryTask, onOpenRun: { _ in })
                            .screenshotContent(
                                retryTimeline,
                                disclosures: TaskHistoryFixtures.identifiersOpen(retryTimeline))
                    )))
            surfaces.append(
                Surface(
                    name: "task-page-details-390",
                    width: 390,
                    view: AnyView(
                        TaskPageView(coordinator: coordinator, snapshot: retryTask, onOpenRun: { _ in })
                            .screenshotContent(
                                retryTimeline,
                                disclosures: TaskHistoryFixtures.identifiersOpen(retryTimeline))
                    )))
            var attachedTask = retryTask
            attachedTask.task.attachments = [
                .init(
                    digest: "sha256:img-spec_approval", name: "Layout bug.png", media_type: .image_sol_png,
                    claimed_media_type: "image/png", size_bytes: Int64(AttentionFixtures.fixtureImagePNG.count)),
                .init(
                    digest: "sha256:log-spec_approval", name: "crash.log",
                    media_type: .application_sol_octet_hyphen_stream, claimed_media_type: "text/plain",
                    size_bytes: 48_213),
            ]
            let attachedCoordinator = SyncCoordinator(client: client, cache: cache)
            for attachment in attachedTask.task.attachments {
                await attachedCoordinator.store.attachments.load(
                    attachment.digest,
                    reference: AttachmentReference(
                        mediaType: attachment.media_type.rawValue, sizeBytes: Int(attachment.size_bytes),
                        availability: .available))
            }
            guard case .image = attachedCoordinator.store.attachments.phase(for: "sha256:img-spec_approval") else {
                throw ScreenshotError.missingSeededImage
            }
            attachedTask.task.attachments += ["brief.md", "screens/home.png", "screens/settings.png"].enumerated()
                .map { index, path in
                    .init(
                        digest: "sha256:" + String(repeating: "\(index)", count: 64), name: "design handoff/\(path)",
                        media_type: path.hasSuffix(".png") ? .image_sol_png : .application_sol_octet_hyphen_stream,
                        claimed_media_type: path.hasSuffix(".png") ? "image/png" : "text/markdown",
                        size_bytes: 412_000)
                }
            for (base, open) in [("task-page-attachments", true), ("task-page-attachments-folded", false)] {
                let disclosures = TaskTimelineDisclosurePreferences(defaults: nil)
                disclosures.setExpanded(open, .attachments, taskID: attachedTask.task.id)
                for (tail, width) in [("", CGFloat?.none), ("-390", 390)] {
                    surfaces.append(
                        Surface(
                            name: base + tail,
                            width: width,
                            view: AnyView(
                                TaskPageView(
                                    coordinator: attachedCoordinator, snapshot: attachedTask, onOpenRun: { _ in }
                                )
                                .screenshotContent(retryTimeline, disclosures: disclosures)
                            )))
                }
            }
            let remediationScript = TaskStageFixtures.script(.remediation)
            let remediation = try TaskStageFixtures.coordinator(
                TaskStageFixtures.page(.remediation), runTimelines: remediationScript.runTimelines)
            for (name, width) in [("task-page-remediation", CGFloat?.none), ("task-page-remediation-390", 390)] {
                surfaces.append(
                    Surface(
                        name: name,
                        width: width,
                        view: AnyView(
                            TaskPageView(
                                coordinator: remediation.coordinator, snapshot: remediation.task, onOpenRun: { _ in }
                            )
                            .screenshotContent(remediationScript.timeline)
                        )))
            }
            guard
                let timeline = RunFixtures.defaultTimelines().first(where: {
                    $0.run_id == activeRun.run.id
                })
            else {
                throw ScreenshotError.missingActiveTimeline
            }
            surfaces.append(
                Surface(
                    name: "run-timeline",
                    view: AnyView(
                        RunTimelineView(coordinator: coordinator, snapshot: activeRun)
                            .screenshotContent(timeline)
                    )))
            surfaces.append(
                Surface(
                    name: "run-timeline-390",
                    width: 390,
                    view: AnyView(
                        RunTimelineView(coordinator: coordinator, snapshot: activeRun)
                            .screenshotContent(timeline)
                    )))
            surfaces.append(
                Surface(
                    name: "run-timeline-details",
                    view: AnyView(
                        RunTimelineView(coordinator: coordinator, snapshot: activeRun, expandsTechnicalDetails: true)
                            .screenshotContent(timeline)
                    )))
            surfaces.append(
                Surface(
                    name: "run-timeline-details-390",
                    width: 390,
                    view: AnyView(
                        RunTimelineView(coordinator: coordinator, snapshot: activeRun, expandsTechnicalDetails: true)
                            .screenshotContent(timeline)
                    )))
            for (name, width) in [
                ("run-timeline-admission-details", CGFloat?.none), ("run-timeline-admission-details-390", 390),
            ] {
                surfaces.append(
                    Surface(
                        name: name,
                        width: width,
                        view: AnyView(
                            RunTimelineView(
                                coordinator: coordinator, snapshot: activeRun, expandsAdmissionDetails: true
                            )
                            .screenshotContent(timeline)
                        )))
            }
            for scheme in [ColorScheme.light, .dark] {
                for (tail, width) in [("", CGFloat?.none), ("-390", 390)] {
                    surfaces.append(
                        Surface(
                            name: "run-timeline-hosts" + tail + (scheme == .dark ? "-dark" : ""), width: width,
                            colorScheme: scheme, nativeAppearance: true,
                            view: AnyView(
                                RunTimelineView(
                                    coordinator: coordinator, snapshot: activeRun, expandsAdmissionDetails: true
                                )
                                .screenshotContent(ExecutionHostFixtures.placedTimeline())
                                .environment(\.executionHostNames, ExecutionHostsScreenshots.names))))
                }
            }
            for (name, slug) in [
                ("Usage pool", "usage-pool"), ("Machine capacity", "machine-capacity"), ("Capacity", "identity"),
                ("Model unserved", "model-unserved"), ("Cordoned launch", "cordoned-launch"),
                ("Cordoned launch unset", "cordoned-launch-one-host"),
            ] {
                guard let hold = HoldPresentationFixtures.hold(name, runID: activeRun.run.id) else {
                    preconditionFailure("\(name) has no recorded hold fixture")
                }
                var heldRun = activeRun
                heldRun.run.hold_reason = .init(value1: hold.reason)
                var heldTimeline = timeline
                heldTimeline.hold = .init(value1: hold)
                let hosts = slug.hasSuffix("one-host") ? ExecutionHostNames() : ExecutionHostsScreenshots.names
                for width in [CGFloat(390), CGFloat(820)] {
                    for scheme in [ColorScheme.light, .dark] {
                        surfaces.append(
                            Surface(
                                name: "run-timeline-hold-\(slug)-\(Int(width))-\(scheme)", width: width,
                                colorScheme: scheme, nativeAppearance: true,
                                view: AnyView(
                                    RunTimelineView(coordinator: coordinator, snapshot: heldRun)
                                        .screenshotContent(heldTimeline)
                                        .environment(\.executionHostNames, hosts))))
                    }
                }
            }
            let stripCache = InMemoryCacheStore()
            try stripCache.save(
                .init(
                    cursors: .init(
                        syncEpoch: "screenshot-epoch", lastFullSnapshotRevision: 12,
                        highestObservedServerRevision: 12),
                    attentionItems: AttentionFixtures.timeStripItems(),
                    runs: [RunFixtures.timeStripRun()],
                    runTimelines: [RunFixtures.timeStripTimeline()]))
            let stripCoordinator = SyncCoordinator(client: client, cache: stripCache)
            for width in [CGFloat(390), CGFloat(820)] {
                for scheme in [ColorScheme.light, .dark] {
                    surfaces.append(
                        Surface(
                            name: "run-timeline-strip-\(Int(width))-\(scheme)", width: width,
                            colorScheme: scheme, nativeAppearance: true,
                            view: AnyView(
                                RunTimelineView(
                                    coordinator: stripCoordinator, snapshot: RunFixtures.timeStripRun(),
                                    selectsStripSegmentAt: RunFixtures.timeStripInstant(minute: 100)
                                )
                                .screenshotContent(RunFixtures.timeStripTimeline())
                                .environment(\.pinnedNow, RunFixtures.timeStripNow))))
                }
            }
            let taskStrip = TaskFixtures.taskStrip()
            let taskStripCache = InMemoryCacheStore()
            try taskStripCache.save(
                .init(
                    cursors: .init(
                        syncEpoch: "screenshot-epoch", lastFullSnapshotRevision: 12,
                        highestObservedServerRevision: 12),
                    attentionItems: AttentionFixtures.taskStripItems(),
                    runs: taskStrip.runs,
                    runTimelines: RunFixtures.taskStripTimelines()))
            let taskStripCoordinator = SyncCoordinator(client: client, cache: taskStripCache)
            let stageTimes = TaskTimelineDisclosurePreferences(defaults: nil)
            stageTimes.setExpanded(true, .stageTimes, taskID: taskStrip.task.task.id)
            for width in [CGFloat(390), CGFloat(820)] {
                for scheme in [ColorScheme.light, .dark] {
                    surfaces.append(
                        Surface(
                            name: "task-page-stage-times-\(Int(width))-\(scheme)", width: width,
                            colorScheme: scheme, nativeAppearance: true,
                            view: AnyView(
                                TaskPageView(
                                    coordinator: taskStripCoordinator, snapshot: taskStrip.task, onOpenRun: { _ in }
                                )
                                .screenshotContent(taskStrip.history, disclosures: stageTimes)
                                .environment(\.pinnedNow, RunFixtures.taskStripInstant(minute: 1_245)))))
                    surfaces.append(
                        Surface(
                            name: "task-page-strip-\(Int(width))-\(scheme)", width: width,
                            colorScheme: scheme, nativeAppearance: true,
                            view: AnyView(
                                TaskPageView(
                                    coordinator: taskStripCoordinator, snapshot: taskStrip.task, onOpenRun: { _ in }
                                )
                                .screenshotContent(taskStrip.history)
                                .environment(\.pinnedNow, RunFixtures.taskStripNow))))
                }
            }
            let runsOpen = TaskTimelineDisclosurePreferences(defaults: nil)
            runsOpen.setExpanded(true, .stageTimes, taskID: taskStrip.task.task.id)
            for run in TaskTimelinePresentation.allRuns(taskStrip.history) {
                runsOpen.setExpanded(true, .runRow(run.run_id), taskID: taskStrip.task.task.id)
            }
            for width in [CGFloat(820), 390, 320] {
                for scheme in [ColorScheme.light, .dark] {
                    surfaces.append(
                        Surface(
                            name: "task-page-runs-open-\(Int(width))-\(scheme)", width: width,
                            colorScheme: scheme, nativeAppearance: true,
                            view: AnyView(
                                TaskPageView(
                                    coordinator: taskStripCoordinator, snapshot: taskStrip.task, onOpenRun: { _ in }
                                )
                                .screenshotContent(taskStrip.history, disclosures: runsOpen)
                                .environment(\.pinnedNow, RunFixtures.taskStripInstant(minute: 1_245)))))
                }
            }
            for scheme in [ColorScheme.light, .dark] {
                surfaces.append(
                    Surface(
                        name: "run-timeline-320-\(scheme)", width: 320, colorScheme: scheme, nativeAppearance: true,
                        view: AnyView(
                            RunTimelineView(coordinator: coordinator, snapshot: activeRun)
                                .screenshotContent(timeline))))
            }
            let explained = TaskFixtures.taskStripExplained()
            let explainedRow = try #require(
                TaskTimelinePresentation.rows(explained.history).first { $0.explanation != nil })
            for (suffix, open) in [("", false), ("-open", true)] {
                for scheme in [ColorScheme.light, .dark] {
                    let disclosures = TaskTimelineDisclosurePreferences(defaults: nil)
                    disclosures.setExpanded(
                        open, .explanation(TaskTimelinePresentation.explanationKey(explainedRow)),
                        taskID: explained.task.task.id)
                    surfaces.append(
                        Surface(
                            name: "task-page-explanation-820-\(scheme)\(suffix)", width: 820,
                            colorScheme: scheme, nativeAppearance: true,
                            view: AnyView(
                                TaskPageView(
                                    coordinator: taskStripCoordinator, snapshot: explained.task, onOpenRun: { _ in }
                                )
                                .screenshotContent(explained.history, disclosures: disclosures)
                                .environment(\.pinnedNow, RunFixtures.taskStripNow))))
                }
            }
            let historyRun = RunFixtures.refreshedHistoryRun()
            surfaces.append(
                Surface(
                    name: "run-timeline-history",
                    view: AnyView(
                        RunTimelineView(coordinator: coordinator, snapshot: historyRun)
                            .screenshotContent(RunFixtures.refreshedHistoryTimeline())
                    )))
            surfaces.append(
                Surface(
                    name: "run-timeline-history-390",
                    width: 390,
                    view: AnyView(
                        RunTimelineView(coordinator: coordinator, snapshot: historyRun)
                            .screenshotContent(RunFixtures.refreshedHistoryTimeline())
                    )))

            let specificationHistory = RunFixtures.specificationHistoryRun()
            let specificationWidths: [(String, CGFloat?)] = [
                ("run-timeline-specification", nil),
                ("run-timeline-specification-390", 390),
            ]
            for (name, width) in specificationWidths {
                surfaces.append(
                    Surface(
                        name: name, width: width,
                        view: AnyView(
                            RunTimelineView(coordinator: coordinator, snapshot: specificationHistory)
                                .screenshotContent(RunFixtures.specificationHistoryTimeline())
                        )))
            }

            surfaces.append(
                Surface(
                    name: "run-timeline-remediation",
                    view: AnyView(
                        RunTimelineView(coordinator: coordinator, snapshot: historyRun)
                            .screenshotContent(try remediationHistoryTimeline())
                    )))

            for colorScheme in [ColorScheme.light, .dark] {
                for width in [CGFloat(820), 390] {
                    for (name, round) in [
                        ("clean", RunFixtures.reviewRound(.completed, availability: .available)),
                        ("findings", RunFixtures.reviewRound(.completed, findings: true, availability: .available)),
                        ("diagnostic", RunFixtures.reviewRound(.failed, availability: .available)),
                        (
                            "antigravity-findings",
                            RunFixtures.reviewRound(
                                .completed, findings: true, availability: .available, provider: "google",
                                modelConfiguration: "gemini-3-pro/high")
                        ),
                        (
                            "antigravity-failed",
                            RunFixtures.reviewRound(
                                .failed, availability: .available, provider: "google",
                                modelConfiguration: "gemini-3-pro/high")
                        ),
                    ] {
                        let evidence = RunFixtures.reviewEvidence(runID: activeRun.run.id, round: round)
                        let presentation = ReviewEvidencePresentation(
                            events: Array(evidence.events?.data ?? []),
                            result: evidence.result.map { Array($0.data) }, exitStatus: evidence.exit_status,
                            provider: round.provider)
                        surfaces.append(
                            Surface(
                                name:
                                    "review-evidence-\(name)-\(Int(width))-\(colorScheme == .dark ? "dark" : "light")",
                                width: width, colorScheme: colorScheme, nativeAppearance: true,
                                view: AnyView(
                                    ReaderDocumentSheet(
                                        title: ReviewEvidenceContent.title,
                                        context: ReviewEvidenceContent.context(for: round), reading: .still
                                    ) {
                                        ReviewEvidenceContent(
                                            round: round, evidence: evidence, presentation: presentation,
                                            expandsSupportingOutput: name.hasSuffix("diagnostic")
                                                || name.hasSuffix("failed"))
                                    })))
                    }
                    surfaces.append(
                        Surface(
                            name: "review-output-invalid-utf8-\(Int(width))-\(colorScheme == .dark ? "dark" : "light")",
                            width: width, colorScheme: colorScheme, nativeAppearance: true,
                            view: AnyView(
                                ReviewOutputText(bytes: Array("Retained reviewer output: ".utf8) + [0xff, 0xfe])
                                    .font(FreesideFont.trailingSummary)
                                    .foregroundStyle(Color.ink)
                                    .padding(24))))
                    var unknownRound = RunFixtures.reviewRound(.completed, availability: .unknown)
                    unknownRound.requested_at = nil
                    unknownRound.completed_at = nil
                    unknownRound.provider = nil
                    unknownRound.model_configuration = nil
                    unknownRound.outcome = nil
                    unknownRound.findings_count = nil
                    unknownRound.dispositions = nil
                    unknownRound.source = .init(kind: "future-source", status: "quarantined")
                    var externalRound = RunFixtures.reviewRound(.failed, round: 2)
                    externalRound.retry_pending = true
                    externalRound.source = .init(kind: "github")
                    let threeRounds = [
                        RunFixtures.reviewRound(.completed, round: 1),
                        RunFixtures.reviewRound(.completed, round: 2),
                        RunFixtures.reviewRound(.completed, round: 3, findings: true, availability: .available),
                    ]
                    for (name, rounds) in [
                        ("unknown-external", [unknownRound, externalRound]),
                        ("pending", [RunFixtures.reviewRound(.pending)]),
                        ("running", [RunFixtures.reviewRound(.running)]),
                        ("findings", [RunFixtures.reviewRound(.completed, findings: true, availability: .available)]),
                        (
                            "rereview",
                            [
                                RunFixtures.reviewRound(.completed, findings: true),
                                RunFixtures.reviewRound(.running, round: 2),
                            ]
                        ),
                        ("failed", [RunFixtures.reviewRound(.failed)]),
                        ("clean", [RunFixtures.reviewRound(.completed, availability: .available)]),
                        ("three-rounds", threeRounds),
                    ] {
                        surfaces.append(
                            Surface(
                                name: "run-review-\(name)-\(Int(width))-\(colorScheme == .dark ? "dark" : "light")",
                                width: width, colorScheme: colorScheme, nativeAppearance: true,
                                view: AnyView(
                                    RunReviewSection(
                                        coordinator: coordinator, runID: activeRun.run.id, facts: .init(rounds: rounds)
                                    ).padding(24))))
                    }
                    surfaces.append(
                        Surface(
                            name: "run-review-remediation-open-\(Int(width))-"
                                + (colorScheme == .dark ? "dark" : "light"),
                            width: width, colorScheme: colorScheme, nativeAppearance: true,
                            view: AnyView(
                                RunReviewSection(
                                    coordinator: coordinator, runID: activeRun.run.id,
                                    facts: .init(rounds: [
                                        RemediationFixtures.findingsRound(),
                                        RemediationFixtures.reReview(.running),
                                    ]),
                                    stages: RemediationFixtures.stages,
                                    startsExpanded: true
                                ).padding(24))))
                    surfaces.append(
                        Surface(
                            name: "run-review-three-rounds-open-\(Int(width))-"
                                + (colorScheme == .dark ? "dark" : "light"),
                            width: width, colorScheme: colorScheme, nativeAppearance: true,
                            view: AnyView(
                                RunReviewSection(
                                    coordinator: coordinator, runID: activeRun.run.id,
                                    facts: .init(rounds: threeRounds), startsExpanded: true
                                ).padding(24))))
                    for (name, round) in [
                        (
                            "running-open",
                            RunFixtures.reviewRound(.running, requestedAt: screenshotNow.addingTimeInterval(-12 * 60))
                        ),
                        (
                            "running-long-open",
                            RunFixtures.reviewRound(.running, requestedAt: screenshotNow.addingTimeInterval(-47 * 60))
                        ),
                        (
                            "running-identified-open",
                            RunFixtures.reviewRound(
                                .running, requestedAt: screenshotNow.addingTimeInterval(-12 * 60),
                                provider: "openai", modelConfiguration: "codex/high")
                        ),
                        ("clean-open", RunFixtures.reviewRound(.completed, availability: .available)),
                    ] {
                        surfaces.append(
                            Surface(
                                name: "run-review-\(name)-\(Int(width))-\(colorScheme == .dark ? "dark" : "light")",
                                width: width, colorScheme: colorScheme, nativeAppearance: true,
                                view: AnyView(
                                    RunReviewSection(
                                        coordinator: coordinator, runID: activeRun.run.id,
                                        facts: .init(rounds: [round]), startsExpanded: true
                                    ).padding(24))))
                    }
                }
            }

        }

        private func appendPanelSurfaces(
            to surfaces: inout [Surface],
            at dynamicTypeSize: DynamicTypeSize,
            adjudication: Components.Schemas.AttentionItem,
            client: Client,
            health: Components.Schemas.AttentionItemSnapshot,
            inbox: [Components.Schemas.AttentionItemSnapshot],
            recommendedDetail: DecisionDetailView,
            server: MockServer,
            specification: Components.Schemas.AttentionItemSnapshot,
            store: InboxStore,
            tasks: [Components.Schemas.TaskSnapshot],
            unreachable: Components.Schemas.AttentionItemSnapshot
        ) async throws {
            await server.seedPairingCode("483911")
            let pairing = PairingModel(
                client: client,
                credentials: InMemoryCredentialStore(),
                pairingCode: "483911"
            )
            pairing.displayName = "Operator's iPhone"
            await pairing.refreshFacts()
            let pairingFacts = try #require(pairing.facts)
            let pairingAddress = try #require(URL(string: "http://mock-daemon.local:8677"))
            surfaces.append(
                Surface(
                    name: "pairing",
                    view: AnyView(
                        PairingView(model: pairing, address: pairingAddress) { _ in }.screenshotContent(
                            now: pairingFacts.code_expires_at.addingTimeInterval(-14 * 60)))
                ))
            let awaitingFacts = PairingModel(
                client: client,
                credentials: InMemoryCredentialStore(),
                pairingCode: "000000"
            )
            awaitingFacts.displayName = "Operator's iPhone"
            surfaces.append(
                Surface(
                    name: "pairing-awaiting-facts",
                    view: AnyView(
                        PairingView(model: awaitingFacts, address: pairingAddress) { _ in }.screenshotContent(
                            now: screenshotNow))
                ))
            let refusedCode = PairingModel(
                client: client,
                credentials: InMemoryCredentialStore(),
                pairingCode: "000000"
            )
            refusedCode.displayName = "Operator's iPhone"
            await refusedCode.refreshFacts()
            #expect(refusedCode.preview == .refused)
            surfaces.append(
                Surface(
                    name: "pairing-refused-code",
                    view: AnyView(
                        PairingView(model: refusedCode, address: pairingAddress) { _ in }.screenshotContent(
                            now: screenshotNow))
                ))
            let unreachablePairing = PairingModel(
                client: APIClientFactory.live(
                    serverURL: try #require(URL(string: "http://127.0.0.1:8677")),
                    transport: UnreachableTransport()
                ),
                credentials: InMemoryCredentialStore(),
                pairingCode: "483911"
            )
            unreachablePairing.displayName = "Operator's Mac"
            await unreachablePairing.refreshFacts()
            #expect(unreachablePairing.preview == .unreachable)
            surfaces.append(
                Surface(
                    name: "pairing-unreachable",
                    view: AnyView(
                        PairingView(model: unreachablePairing, address: URL(string: "http://127.0.0.1:8677")) { _ in }
                            .screenshotContent(now: screenshotNow))
                ))
            let getCode = PairingModel(
                client: client,
                credentials: InMemoryCredentialStore(),
                displayName: "Operator's Mac",
                codeSource: RefusingPairingCodeSource()
            )
            await getCode.getCode()
            surfaces.append(
                Surface(
                    name: "pairing-get-code",
                    view: AnyView(
                        PairingView(model: getCode) { _ in }.screenshotContent(now: screenshotNow))
                ))
            let taskProposalFacts = Components.Schemas.TaskProposalFactsSnapshot(
                as_of_revision: 12,
                entity_version: 12,
                item_version: 3,
                proposal_digest: "sha256:task-proposal-screenshot",
                supersedes: nil,
                intent: .implement_subject,
                expected_cost_units: 12,
                scope: .init(
                    component_count: 1,
                    declared_path_count: 3,
                    touches_control_plane: false))
            surfaces.append(
                Surface(
                    name: "task-proposal-revision-sheet",
                    width: 520,
                    view: AnyView(
                        TaskProposalRevisionSheet(
                            facts: taskProposalFacts, proposalName: "Repair the acceptance rig",
                            rendersInteractiveControls: false
                        ) { _ in true })))
            surfaces.append(
                Surface(
                    name: "task-proposal-revision-sheet-phone",
                    width: 390,
                    view: AnyView(
                        TaskProposalRevisionSheet(
                            facts: taskProposalFacts, proposalName: "Repair the acceptance rig",
                            rendersInteractiveControls: false
                        ) { _ in true })))
            surfaces.append(
                Surface(
                    name: "task-proposal-revision-sheet-dark",
                    width: 520,
                    colorScheme: .dark,
                    view: AnyView(
                        TaskProposalRevisionSheet(
                            facts: taskProposalFacts, proposalName: "Repair the acceptance rig",
                            rendersInteractiveControls: false
                        ) { _ in true })))
            surfaces.append(
                Surface(
                    name: "task-proposal-revision-sheet-phone-dark",
                    width: 390,
                    colorScheme: .dark,
                    view: AnyView(
                        TaskProposalRevisionSheet(
                            facts: taskProposalFacts, proposalName: "Repair the acceptance rig",
                            rendersInteractiveControls: false
                        ) { _ in true })))

            let effectProposalFacts = try #require(
                AttentionFixtures.effectProposalFacts(
                    for: AttentionFixtures.fixture(type: .effect_proposal)))
            for (suffix, width, scheme) in [
                ("", CGFloat(520), ColorScheme.light),
                ("-phone", CGFloat(390), ColorScheme.light),
                ("-dark", CGFloat(520), ColorScheme.dark),
                ("-phone-dark", CGFloat(390), ColorScheme.dark),
            ] {
                surfaces.append(
                    Surface(
                        name: "effect-proposal-revision-sheet\(suffix)",
                        width: width,
                        colorScheme: scheme,
                        view: AnyView(
                            EffectProposalRevisionSheet(
                                facts: effectProposalFacts,
                                resolves: scheme == .dark
                                    ? !(effectProposalFacts.source_issue_closure?.value1.resolves ?? false) : nil,
                                rendersInteractiveControls: false
                            ) { _ in true })))
            }

            let recommendedEffect = AttentionFixtures.recommendedEffectProposal()
            let recommendedEffectValidated = await validatedDecision(recommendedEffect)
            let recommendedEffectDetail = DecisionDetailView(
                store: recommendedEffectValidated.store,
                itemID: recommendedEffect.item.id,
                graphics: .init(),
                loadsAttachments: false,
                showsValidationProgress: false,
                now: screenshotNow,
                model: recommendedEffectValidated.model)
            let recommendedEffectFacts = AttentionFixtures.effectProposalFacts(for: recommendedEffect)
            for (suffix, width, scheme) in [
                ("", canvasWidth, ColorScheme.light),
                ("-phone", CGFloat(390), ColorScheme.light),
                ("-dark", canvasWidth, ColorScheme.dark),
                ("-phone-dark", CGFloat(390), ColorScheme.dark),
            ] {
                surfaces.append(
                    Surface(
                        name: "decision-effect_proposal-recommended\(suffix)",
                        width: width,
                        colorScheme: scheme,
                        view: AnyView(
                            recommendedEffectDetail.screenshotCard(
                                recommendedEffect.item,
                                at: dynamicTypeSize,
                                effectProposalFacts: recommendedEffectFacts,
                                compactLayout: width != canvasWidth))))
            }

            let filingEffect = AttentionFixtures.followUpFilingEffectProposal()
            let filingEffectStore = InboxStore(client: client)
            filingEffectStore.replaceAll(with: [filingEffect])
            let filingEffectDetail = DecisionDetailView(
                store: filingEffectStore,
                itemID: filingEffect.item.id,
                graphics: .init(),
                loadsAttachments: false,
                showsValidationProgress: false,
                now: screenshotNow)
            let filingEffectFacts = AttentionFixtures.effectProposalFacts(for: filingEffect)
            for (suffix, width, scheme) in [
                ("", canvasWidth, ColorScheme.light),
                ("-phone", CGFloat(390), ColorScheme.light),
                ("-dark", canvasWidth, ColorScheme.dark),
                ("-phone-dark", CGFloat(390), ColorScheme.dark),
            ] {
                surfaces.append(
                    Surface(
                        name: "decision-effect_proposal-filing\(suffix)",
                        width: width,
                        colorScheme: scheme,
                        view: AnyView(
                            filingEffectDetail.screenshotCard(
                                filingEffect.item,
                                at: dynamicTypeSize,
                                effectProposalFacts: filingEffectFacts,
                                compactLayout: width != canvasWidth))))
            }
            let adoptionEffect = AttentionFixtures.imagePolicyAdoptionEffectProposal()
            let adoptionEffectStore = InboxStore(client: client)
            adoptionEffectStore.replaceAll(with: [adoptionEffect])
            let adoptionEffectDetail = DecisionDetailView(
                store: adoptionEffectStore,
                itemID: adoptionEffect.item.id,
                graphics: .init(),
                loadsAttachments: false,
                showsValidationProgress: false,
                now: screenshotNow)
            let adoptionEffectFacts = AttentionFixtures.effectProposalFacts(for: adoptionEffect)
            for (suffix, width, scheme) in [
                ("", canvasWidth, ColorScheme.light),
                ("-phone", CGFloat(390), ColorScheme.light),
                ("-dark", canvasWidth, ColorScheme.dark),
                ("-phone-dark", CGFloat(390), ColorScheme.dark),
            ] {
                surfaces.append(
                    Surface(
                        name: "decision-effect_proposal-adoption\(suffix)",
                        width: width,
                        colorScheme: scheme,
                        view: AnyView(
                            adoptionEffectDetail.screenshotCard(
                                adoptionEffect.item,
                                at: dynamicTypeSize,
                                effectProposalFacts: adoptionEffectFacts,
                                compactLayout: width != canvasWidth))))
            }
            let commentEffect = AttentionFixtures.issueCommentEffectProposal()
            let commentEffectStore = InboxStore(client: client)
            commentEffectStore.replaceAll(with: [commentEffect])
            let commentEffectDetail = DecisionDetailView(
                store: commentEffectStore,
                itemID: commentEffect.item.id,
                graphics: .init(),
                loadsAttachments: false,
                showsValidationProgress: false,
                now: screenshotNow)
            let commentEffectFacts = AttentionFixtures.effectProposalFacts(for: commentEffect)
            for (suffix, width, scheme) in [
                ("", canvasWidth, ColorScheme.light),
                ("-phone", CGFloat(390), ColorScheme.light),
                ("-dark", canvasWidth, ColorScheme.dark),
                ("-phone-dark", CGFloat(390), ColorScheme.dark),
            ] {
                surfaces.append(
                    Surface(
                        name: "decision-effect_proposal-comment\(suffix)",
                        width: width,
                        colorScheme: scheme,
                        view: AnyView(
                            commentEffectDetail.screenshotCard(
                                commentEffect.item,
                                at: dynamicTypeSize,
                                effectProposalFacts: commentEffectFacts,
                                compactLayout: width != canvasWidth))))
            }
            surfaces.append(
                Surface(
                    name: "task-proposal-snooze-sheet",
                    width: 520,
                    view: AnyView(
                        TaskProposalSnoozeSheet(
                            now: screenshotNow,
                            proposalName: "Repair the acceptance rig",
                            screenshotTimeZone: screenshotTimeZone
                        ) { _ in true })))
            surfaces.append(
                Surface(
                    name: "task-proposal-snooze-sheet-phone",
                    width: 390,
                    view: AnyView(
                        TaskProposalSnoozeSheet(
                            now: screenshotNow,
                            proposalName: "Repair the acceptance rig",
                            screenshotTimeZone: screenshotTimeZone
                        ) { _ in true })))
            surfaces.append(
                Surface(
                    name: "task-proposal-snooze-sheet-dark",
                    width: 520,
                    colorScheme: .dark,
                    view: AnyView(
                        TaskProposalSnoozeSheet(
                            now: screenshotNow,
                            proposalName: "Repair the acceptance rig",
                            screenshotTimeZone: screenshotTimeZone
                        ) { _ in true })))
            surfaces.append(
                Surface(
                    name: "task-proposal-snooze-sheet-phone-dark",
                    width: 390,
                    colorScheme: .dark,
                    view: AnyView(
                        TaskProposalSnoozeSheet(
                            now: screenshotNow,
                            proposalName: "Repair the acceptance rig",
                            screenshotTimeZone: screenshotTimeZone
                        ) { _ in true })))
            if let selected = inbox.first?.item {
                let bannerDetail = DecisionDetailView(
                    store: store,
                    itemID: selected.id,
                    loadsAttachments: false,
                    showsValidationProgress: false)
                surfaces.append(
                    Surface(
                        name: "decision-banner",
                        width: 480,
                        view: AnyView(bannerDetail.screenshotBanner())))
                surfaces.append(
                    Surface(
                        name: "decision-retryable-receipt",
                        width: 480,
                        view: AnyView(
                            bannerDetail.screenshotRetryableReceipt(expanded: false))))
                surfaces.append(
                    Surface(
                        name: "decision-retryable-receipt-open",
                        width: 480,
                        view: AnyView(
                            bannerDetail.screenshotRetryableReceipt(expanded: true))))
                surfaces.append(
                    Surface(
                        name: "decision-retryable-receipt-phone-dark",
                        width: 390,
                        colorScheme: .dark,
                        view: AnyView(
                            bannerDetail.screenshotRetryableReceipt(expanded: false))))
            }
            surfaces += try await makeRecordedAcknowledgeSurfaces(at: dynamicTypeSize)
            surfaces += try await makeConsequenceSurfaces(at: dynamicTypeSize)
            surfaces.append(
                Surface(
                    name: "unavailable-state",
                    width: 480,
                    view: AnyView(
                        UnavailableStateView(
                            glyph: .inbox, title: "No decision selected",
                            description: "Select an item to inspect its facts."))))

            func freshnessSurface(name: String, lastUpdatedAt: Date) -> Surface {
                Surface(
                    name: name,
                    width: 640,
                    view: AnyView(
                        VStack(spacing: 0) {
                            StandingNotices(
                                freshness: .fresh, lastUpdatedAt: lastUpdatedAt, onRefresh: {})
                            Text("Inbox").padding()
                        }))
            }
            surfaces.append(
                freshnessSurface(
                    name: "freshness-banner-fresh",
                    lastUpdatedAt: Date().addingTimeInterval(3_600)))
            surfaces.append(
                freshnessSurface(
                    name: "freshness-banner-stale",
                    lastUpdatedAt: Date().addingTimeInterval(
                        -(SyncCoordinator.stalenessThreshold + 1))))
            surfaces.append(
                Surface(
                    name: "freshness-banner-incompatible",
                    width: 640,
                    view: AnyView(
                        VStack(spacing: 0) {
                            StandingNotices(
                                freshness: .incompatible(.appBelowFloor(floor: 4, daemonVersion: "1.0.0")),
                                lastUpdatedAt: nil)
                            Text("Inbox").padding()
                        })))
            let refusals: [(String, DaemonIncompatibility)] = [
                ("app-below-floor", .appBelowFloor(floor: 4, daemonVersion: "1.0.0")),
                ("daemon-below-level", .daemonBelowLevel(reportedLevel: 2, daemonVersion: "1.0.0")),
            ]
            for (name, incompatibility) in refusals {
                for (platform, width, suffix) in [
                    (CompatibilityWords.Platform.mac, CGFloat(860), ""), (.phone, 390, "-phone"),
                ] {
                    surfaces.append(
                        Surface(
                            name: "compatibility-refusal-\(name)\(suffix)",
                            width: width,
                            view: AnyView(
                                CompatibilityRefusalView(
                                    incompatibility: incompatibility, platform: platform, appLevel: 3,
                                    checkAgain: {}
                                )
                                .screenshotContent()
                                .frame(minHeight: 480, alignment: .top)
                                .background(Color.ground))))
                }
            }

            let operatorStopped = Components.Schemas.UnattendedOperationSnapshot(
                admission: .stopped,
                stops: [
                    .init(
                        kind: .operator_stop,
                        item_id: "system-health-unattended-stopped-cmd-stop",
                        command_id: "cmd-stop", since: AttentionFixtures.createdInstant)
                ])
            let findingStopped = Components.Schemas.UnattendedOperationSnapshot(
                admission: .stopped,
                stops: [
                    .init(
                        kind: .blocking_system_health,
                        item_id: "system-health-daemon-durable-stop-7",
                        command_id: nil, since: AttentionFixtures.createdInstant)
                ])
            let updateDrained = Components.Schemas.UnattendedOperationSnapshot(
                admission: .stopped, stops: [Self.updateDrainStop])
            let operatorStoppedWhileDrained = Components.Schemas.UnattendedOperationSnapshot(
                admission: .stopped, stops: operatorStopped.stops + [Self.updateDrainStop])
            func stoppedSurface(
                name: String, width: CGFloat,
                freshness: InboxStore.Freshness = .fresh,
                operation: Components.Schemas.UnattendedOperationSnapshot,
                lastUpdatedAt: Date,
                reason: String? = "The daemon stopped unattended operation after repeated restarts",
                diagnosticCode: String? = nil,
                updateDrainProgress: UpdateDrainProgress? = nil,
                colorScheme: ColorScheme = .light,
                paintsGround: Bool = false,
                content: AnyView = AnyView(Text("Inbox").padding())
            ) -> Surface {
                let inDetailColumn = width > 390
                let notices = StandingNotices(
                    saveWarning: nil, onDismissSaveWarning: {},
                    freshness: freshness, lastUpdatedAt: lastUpdatedAt, onRefresh: {}, onRePair: nil,
                    operation: operation, updateDrainProgress: updateDrainProgress,
                    reason: { _ in reason },
                    diagnosticCode: { _ in diagnosticCode },
                    onOpenSystemHealth: { _ in },
                    placement: inDetailColumn ? .detailColumn : .window)
                let view =
                    inDetailColumn
                    ? AnyView(StandingDetailColumn(notices: notices) { _ in content })
                    : AnyView(
                        VStack(spacing: 0) {
                            notices
                            content
                        })
                return Surface(
                    name: name,
                    width: width,
                    colorScheme: colorScheme,
                    view: paintsGround ? AnyView(view.background(Color.ground)) : view)
            }
            let stoppedFresh = Date().addingTimeInterval(3_600)
            let stoppedStale = Date().addingTimeInterval(
                -(SyncCoordinator.stalenessThreshold + 1))
            for (suffix, width) in [("", Self.detailColumnWidth), ("-phone", CGFloat(390))] {
                surfaces.append(
                    stoppedSurface(
                        name: "unattended-stopped-fresh" + suffix, width: width,
                        operation: operatorStopped, lastUpdatedAt: stoppedFresh))
                surfaces.append(
                    stoppedSurface(
                        name: "unattended-stopped-stale" + suffix, width: width,
                        operation: operatorStopped, lastUpdatedAt: stoppedStale))
            }
            surfaces.append(
                stoppedSurface(
                    name: "unattended-stopped-finding", width: Self.detailColumnWidth,
                    operation: findingStopped, lastUpdatedAt: stoppedFresh))
            for (suffix, width) in [("", Self.detailColumnWidth), ("-phone", CGFloat(390))] {
                surfaces.append(
                    stoppedSurface(
                        name: "unattended-stopped-start-checks" + suffix, width: width,
                        operation: findingStopped, lastUpdatedAt: stoppedFresh,
                        diagnosticCode: UnattendedStoppedPresentation.startChecksDiagnostic))
            }
            for (suffix, width) in [("", Self.detailColumnWidth), ("-phone", CGFloat(390))] {
                for (schemeSuffix, scheme) in [("", ColorScheme.light), ("-dark", ColorScheme.dark)] {
                    surfaces.append(
                        stoppedSurface(
                            name: "unattended-stopped-system-health" + suffix + schemeSuffix, width: width,
                            operation: operatorStopped, lastUpdatedAt: stoppedFresh, reason: nil,
                            colorScheme: scheme, paintsGround: true))
                }
            }
            for (suffix, width) in [("", Self.detailColumnWidth), ("-phone", CGFloat(390))] {
                for (schemeSuffix, scheme) in [("", ColorScheme.light), ("-dark", ColorScheme.dark)] {
                    surfaces += [
                        stoppedSurface(
                            name: "unattended-stopped-update-drain" + suffix + schemeSuffix, width: width,
                            operation: updateDrained, lastUpdatedAt: stoppedFresh,
                            updateDrainProgress: .workRunning,
                            colorScheme: scheme, paintsGround: true),
                        stoppedSurface(
                            name: "unattended-stopped-update-drain-stale" + suffix + schemeSuffix, width: width,
                            operation: updateDrained, lastUpdatedAt: stoppedStale,
                            colorScheme: scheme, paintsGround: true),
                        stoppedSurface(
                            name: "unattended-stopped-update-drain-operator" + suffix + schemeSuffix,
                            width: width,
                            operation: operatorStoppedWhileDrained, lastUpdatedAt: stoppedFresh,
                            updateDrainProgress: .noWorkReported,
                            colorScheme: scheme, paintsGround: true),
                    ]
                }
            }
            for (suffix, scheme) in [("", ColorScheme.light), ("-dark", ColorScheme.dark)] {
                surfaces.append(
                    Surface(
                        name: "settings-gear-badge-phone" + suffix,
                        width: 390,
                        colorScheme: scheme,
                        view: AnyView(
                            HStack {
                                SettingsGearLabel(badge: "2")
                                Spacer()
                                SettingsGearLabel(badge: "12")
                                Spacer()
                                SettingsGearLabel(badge: nil)
                            }
                            .font(.title3)
                            .foregroundStyle(Color.accentText)
                            .padding(.horizontal, 20)
                            .padding(.vertical, 14)
                            .background(Color.ground))))
            }
            let errorChainReason = (1...10).map { line in
                "production_publication: reconcile production publications: task "
                    + "\"production-publication/run-\(line)\": load publication disposition "
                    + "history: child record's parent key does not match"
            }.joined(separator: "\n")
            surfaces.append(
                stoppedSurface(
                    name: "unattended-stopped-unreachable-finding-phone", width: 390,
                    freshness: .unreachable, operation: findingStopped,
                    lastUpdatedAt: stoppedFresh, reason: errorChainReason))
            let findingOnly = InboxStore(client: client)
            findingOnly.replaceAll(with: [AttentionFixtures.blockingSystemHealth()])
            let clear = ListPlaceholder.caughtUp(
                filter: nil, hasOtherRows: false, isCurrent: true, workIsStopped: true)
            for (suffix, scheme) in [("", ColorScheme.light), ("-dark", ColorScheme.dark)] {
                surfaces.append(
                    stoppedSurface(
                        name: "unattended-stopped-clear" + suffix, width: Self.detailColumnWidth,
                        operation: findingStopped, lastUpdatedAt: stoppedFresh, colorScheme: scheme,
                        paintsGround: true,
                        content: AnyView(
                            ReaderEmptyState(clear) { _ in }.scrollingEmptyStateSeat(.detailColumn))))
                try surfaces.append(
                    stoppedSurface(
                        name: "unattended-stopped-clear-phone" + suffix, width: 390,
                        operation: findingStopped, lastUpdatedAt: stoppedFresh, colorScheme: scheme,
                        content: AnyView(
                            UnifiedListView(
                                store: findingOnly, tasks: [], runs: [],
                                navigation: screenshotNavigation(selecting: nil),
                                preferences: screenshotListPreferences()
                            ).screenshotContent(now: screenshotNow))))
            }

            let readerPreview = DecisionDetailView.NonImagePreview(
                bytes: Data("verify: 3 checks passed\nlint: clean\nbuild: ok\n".utf8))
            surfaces.append(
                Surface(
                    name: "attachment-reader-sheet",
                    width: 480,
                    view: AnyView(
                        DecisionDetailView.NonImageAttachmentSheet(
                            label: "verify_log", preview: readerPreview,
                            rendersScrollableContent: false))))
            surfaces.append(
                Surface(
                    name: "attachment-reader-sheet-phone-dark",
                    width: 390,
                    colorScheme: .dark,
                    view: AnyView(
                        DecisionDetailView.NonImageAttachmentSheet(
                            label: "verify_log", preview: readerPreview,
                            rendersScrollableContent: false))))
            surfaces.append(
                Surface(
                    name: "attachment-reader-sheet-long-title",
                    width: 480,
                    view: AnyView(
                        DecisionDetailView.NonImageAttachmentSheet(
                            label: String(
                                repeating: "verify_log for the release candidate build\n", count: 6),
                            preview: readerPreview,
                            rendersScrollableContent: false))))

            for state in AgentTranscriptScreenshots.State.allCases {
                for (platform, width) in [("", CGFloat(780)), ("-phone", 390)] {
                    for (suffix, scheme) in [("", ColorScheme.light), ("-dark", ColorScheme.dark)] {
                        surfaces.append(
                            Surface(
                                name: state.surface + platform + suffix, width: width, colorScheme: scheme,
                                view: AgentTranscriptScreenshots.sheet(state)))
                    }
                }
            }

            let stopItem = AttentionFixtures.fixture(type: .execution_failure).item
            let declineItem = AttentionFixtures.fixture(type: .task_proposal).item
            surfaces.append(
                Surface(
                    name: "consequence-sheet-stop",
                    width: 480,
                    view: AnyView(
                        ConsequenceSheet(
                            action: .stop, item: stopItem, rendersScrollableContent: false, submit: {}, cancel: {}))))
            surfaces.append(
                Surface(
                    name: "consequence-sheet-decline-phone-dark",
                    width: 390,
                    colorScheme: .dark,
                    view: AnyView(
                        ConsequenceSheet(
                            action: .decline, item: declineItem, rendersScrollableContent: false, submit: {}, cancel: {}
                        ))))
            surfaces.append(
                Surface(
                    name: "consequence-sheet-stop-unattended",
                    width: 480,
                    view: AnyView(
                        ConsequenceSheet(
                            action: .stop_unattended, item: AttentionFixtures.blockingSystemHealth().item,
                            rendersScrollableContent: false, submit: {}, cancel: {}))))
            for (suffix, width) in [("", CGFloat(480)), ("-phone", 390)] {
                for scheme in [ColorScheme.light, .dark] {
                    surfaces.append(
                        Surface(
                            name: "consequence-sheet-host-loss" + suffix + (scheme == .dark ? "-dark" : ""),
                            width: width,
                            colorScheme: scheme,
                            view: AnyView(
                                ConsequenceSheet(
                                    action: .declare_host_lost, item: ExecutionHostFixtures.unreachableNotice().item,
                                    rendersScrollableContent: false, submit: {}, cancel: {}
                                )
                                .environment(\.executionHostNames, ExecutionHostsScreenshots.names))))
                }
            }

            let panelHealth = DaemonHealth(version: "1.0.0", startedAt: AttentionFixtures.createdInstant)
            let panelIncompatible = DaemonHealth(
                version: "1.0.0", startedAt: AttentionFixtures.createdInstant,
                compatibilityLevel: 1_000, compatibilityFloor: 1_000)
            let panelActions = DaemonMenuPanel.Actions(
                openApp: {}, showNeedsYou: {}, showSystemHealth: {}, openStopItem: { _ in }, pairDevice: {},
                start: {}, stop: {}, openApprovalSettings: {}, quit: {})
            surfaces.append(
                Surface(
                    name: "menu-panel-running",
                    width: 320,
                    view: AnyView(
                        DaemonMenuPanel(
                            state: .running(panelHealth, restartObserved: false),
                            actionError: nil,
                            needsYou: .init(rows: 6),
                            actions: panelActions
                        )
                        .screenshotHovering(.showNeedsYou))))
            let operatorStopPresentation = try #require(
                UnattendedStoppedPresentation.make(
                    operation: operatorStopped, freshness: .fresh, lastUpdatedAt: screenshotNow,
                    now: screenshotNow, reason: { $0 }, diagnosticCode: { _ in nil }))
            for (suffix, scheme) in [("", ColorScheme.light), ("-dark", ColorScheme.dark)] {
                surfaces.append(
                    Surface(
                        name: "menu-panel-unattended-stopped" + suffix,
                        width: 320,
                        colorScheme: scheme,
                        view: AnyView(
                            DaemonMenuPanel(
                                state: .running(panelHealth, restartObserved: false),
                                actionError: nil,
                                needsYou: .init(rows: 6),
                                unattendedStopped: .init(operatorStopPresentation),
                                actions: panelActions))))
                surfaces.append(
                    Surface(
                        name: "menu-panel-stop-confirm" + suffix,
                        width: 320,
                        colorScheme: scheme,
                        view: AnyView(
                            DaemonMenuPanel(
                                state: .running(panelHealth, restartObserved: false),
                                actionError: nil,
                                needsYou: .init(rows: 6),
                                actions: panelActions
                            )
                            .screenshotConfirmingStop()
                            .screenshotHighlighting(.cancelStop))))
            }
            for (suffix, scheme) in [("", ColorScheme.light), ("-dark", ColorScheme.dark)] {
                surfaces.append(
                    Surface(
                        name: "menu-panel-system-health" + suffix,
                        width: 320,
                        colorScheme: scheme,
                        view: AnyView(
                            DaemonMenuPanel(
                                state: .running(panelHealth, restartObserved: false),
                                actionError: nil,
                                needsYou: .init(rows: 6),
                                systemHealth: .init(open: 2),
                                unattendedStopped: .init(
                                    sentence: "Unattended operation is stopped by a system health finding.",
                                    actionTitle: "Open Finding",
                                    itemID: AttentionFixtures.blockingSystemHealth().item.id),
                                actions: panelActions))))
            }
            for (name, operation) in [
                ("menu-panel-update-drain", updateDrained),
                ("menu-panel-update-drain-operator", operatorStoppedWhileDrained),
            ] {
                let presentation = try #require(
                    UnattendedStoppedPresentation.make(
                        operation: operation, freshness: .fresh, lastUpdatedAt: screenshotNow,
                        now: screenshotNow, updateDrainProgress: .workRunning, reason: { $0 },
                        diagnosticCode: { _ in nil }))
                for (suffix, scheme) in [("", ColorScheme.light), ("-dark", ColorScheme.dark)] {
                    surfaces.append(
                        Surface(
                            name: name + suffix,
                            width: 320,
                            colorScheme: scheme,
                            view: AnyView(
                                DaemonMenuPanel(
                                    state: .running(panelHealth, restartObserved: false),
                                    actionError: nil,
                                    needsYou: .init(rows: 6),
                                    unattendedStopped: .init(presentation),
                                    actions: panelActions))))
                }
            }
            for (name, release) in try ReleaseUpdateScreenshots.states() {
                for (suffix, scheme) in [("", ColorScheme.light), ("-dark", ColorScheme.dark)] {
                    surfaces.append(
                        Surface(
                            name: "menu-panel-release-\(name)" + suffix,
                            width: 320,
                            colorScheme: scheme,
                            view: AnyView(
                                DaemonMenuPanel(
                                    state: .running(panelHealth, restartObserved: false),
                                    actionError: nil,
                                    needsYou: .init(rows: 6),
                                    release: ReleaseUpdateSummary(
                                        release, locale: Locale(identifier: "en_US"), timeZone: .gmt),
                                    actions: panelActions))))
                }
            }
            let startChecksPresentation = try #require(
                UnattendedStoppedPresentation.make(
                    operation: findingStopped, freshness: .fresh, lastUpdatedAt: screenshotNow,
                    now: screenshotNow, reason: { $0 },
                    diagnosticCode: { _ in UnattendedStoppedPresentation.startChecksDiagnostic }))
            surfaces.append(
                Surface(
                    name: "menu-panel-start-checks",
                    width: 320,
                    view: AnyView(
                        DaemonMenuPanel(
                            state: .running(panelHealth, restartObserved: false),
                            actionError: nil,
                            needsYou: .init(rows: 6),
                            systemHealth: .init(open: 1),
                            unattendedStopped: .init(startChecksPresentation),
                            actions: panelActions))))
            surfaces.append(
                Surface(
                    name: "menu-panel-incompatible-restart-dark",
                    width: 320,
                    colorScheme: .dark,
                    view: AnyView(
                        DaemonMenuPanel(
                            state: .running(panelIncompatible, restartObserved: true),
                            actionError: nil,
                            needsYou: .init(rows: 6),
                            actions: panelActions))))
            surfaces.append(
                Surface(
                    name: "menu-panel-stopped",
                    width: 320,
                    view: AnyView(
                        DaemonMenuPanel(
                            state: .stopped,
                            actionError: nil,
                            needsYou: .init(rows: 6),
                            actions: panelActions))))
            surfaces.append(
                Surface(
                    name: "menu-panel-unsupervised",
                    width: 320,
                    view: AnyView(
                        DaemonMenuPanel(
                            state: .unsupervised,
                            actionError: nil,
                            needsYou: .init(rows: 6),
                            actions: panelActions))))
            surfaces.append(
                Surface(
                    name: "menu-panel-unreachable-error-dark",
                    width: 320,
                    colorScheme: .dark,
                    view: AnyView(
                        DaemonMenuPanel(
                            state: .unreachable,
                            actionError: "The daemon could not be stopped: launchctl exited 3.",
                            needsYou: .init(rows: 6),
                            actions: panelActions))))

            let pairCode = MintedPairingCode(
                code: "7KQ4M2XP", expiresAt: screenshotNow.addingTimeInterval(9 * 60 + 41),
                apiURL: URL(string: "http://127.0.0.1:7331")!)
            let pairTailnet = URL(string: "http://100.101.102.103:7331")!
            for (name, colorScheme, state, thisMac, now) in [
                (
                    "pair-device-forwarded", ColorScheme.light,
                    PairDeviceModel.State.minted(pairCode, .forwarded(pairTailnet), .fullOperator),
                    PairDeviceModel.ThisMacPairing?.none, screenshotNow
                ),
                (
                    "pair-device-tailnet-dark", .dark, .minted(pairCode, .tailnet(pairTailnet), .fullOperator), nil,
                    screenshotNow
                ),
                (
                    "pair-device-this-mac-only", .light,
                    .minted(pairCode, .thisMacOnly(pairCode.apiURL), .fullOperator), nil, screenshotNow
                ),
                (
                    "pair-device-expired", .light, .minted(pairCode, .forwarded(pairTailnet), .fullOperator), nil,
                    pairCode.expiresAt.addingTimeInterval(1)
                ),
                ("pair-device-failed", .light, .failed(.refused(exitStatus: 1)), nil, screenshotNow),
                (
                    "pair-device-submit-only", .light, .minted(pairCode, .forwarded(pairTailnet), .submitOnly),
                    .idle, screenshotNow
                ),
                (
                    "pair-device-submit-only-paired", .dark,
                    .minted(pairCode, .thisMacOnly(pairCode.apiURL), .submitOnly),
                    .paired(
                        deviceID: "dev_8f2c41", previousDeviceID: "dev_51ab07",
                        configPath: "~/.config/freeside-submit/config.json"),
                    screenshotNow
                ),
            ] {
                let scope: PairingCodeScope = if case .minted(_, _, let scope) = state { scope } else { .fullOperator }
                surfaces.append(
                    Surface(
                        name: name,
                        width: 420,
                        colorScheme: colorScheme,
                        view: AnyView(
                            PairDeviceView(
                                state: state, scope: scope, thisMac: thisMac, selectScope: { _ in }, newCode: {},
                                pairThisMac: {}, now: now))))
            }

            var due = AttentionFixtures.degradedReady().item
            due.expires_when = screenshotNow.addingTimeInterval(2 * 3_600)
            let age = AttentionFixtures.fixture(type: .spec_approval).item
            let agentChange = HoldPresentationFixtures.make("Model unserved")
            let agentChangeTime = RowTime.listed(
                agentChange.task, runs: agentChange.runs, history: agentChange.history)
            for colorScheme in [ColorScheme.light, .dark] {
                surfaces.append(
                    Surface(
                        name: "inbox-time-grammar" + (colorScheme == .dark ? "-dark" : ""),
                        width: 480,
                        colorScheme: colorScheme,
                        view: AnyView(
                            VStack(spacing: 8) {
                                InboxRowView(
                                    item: due, time: .listed(due), deadlineItem: due, now: screenshotNow)
                                InboxRowView(item: age, time: .listed(age), now: screenshotNow)
                                TaskRowView(
                                    task: agentChange.task, position: agentChange.position, time: agentChangeTime,
                                    now: agentChangeTime?.since.addingTimeInterval(42 * 60),
                                    sectionRow: TaskDisplay.sectionRow(
                                        agentChange.task, in: agentChangeTime?.section,
                                        position: agentChange.position, stage: nil))
                            }.padding().background(Color.ground))))
            }
            for surface in surfaces
            where [
                "pairing", "pairing-unreachable", "freshness-banner-stale", "freshness-banner-incompatible",
            ].contains(surface.name) {
                surfaces.append(
                    Surface(
                        name: surface.name + "-dark",
                        width: surface.width,
                        colorScheme: .dark,
                        view: AnyView(
                            try surface.makeView()
                                .frame(maxWidth: .infinity, alignment: .leading)
                                .background(Color.ground))))
            }

            surfaces.append(contentsOf: try taskStopSurfaces())
            surfaces.append(contentsOf: try taskPageSurfaces(at: dynamicTypeSize))
            surfaces.append(contentsOf: taskSpecificationReaderSurfaces())
            surfaces.append(contentsOf: taskPromptReaderSurfaces())
            surfaces.append(contentsOf: taskStyleSurfaces())
            surfaces.append(contentsOf: cardStyleSurfaces())
            surfaces.append(contentsOf: choiceListSurfaces())
            surfaces.append(contentsOf: finalReviewFrameSurfaces(store: store, at: dynamicTypeSize))

            if let snapshot = inbox.first(where: { $0.item._type == .review_dispute }) {
                let validated = await validatedDecision(snapshot)
                let detail = DecisionDetailView(
                    store: validated.store,
                    itemID: snapshot.item.id,
                    graphics: graphicPresentations(for: snapshot.item),
                    loadsAttachments: false,
                    showsValidationProgress: false,
                    now: screenshotNow,
                    model: validated.model)
                let name = "decision-\(snapshot.item._type.rawValue)"
                for (suffix, width, scheme) in [
                    ("phone", CGFloat(390), ColorScheme.light),
                    ("dark", canvasWidth, ColorScheme.dark),
                    ("phone-dark", CGFloat(390), ColorScheme.dark),
                ] {
                    surfaces.append(
                        Surface(
                            name: "\(name)-\(suffix)",
                            width: width,
                            colorScheme: scheme,
                            view: AnyView(
                                detail.screenshotCard(
                                    snapshot.item,
                                    at: dynamicTypeSize,
                                    compactLayout: width < canvasWidth))))
                }
                let oneClaimDetail = DecisionDetailView(
                    store: store,
                    itemID: snapshot.item.id,
                    loadsAttachments: false,
                    showsValidationProgress: false,
                    now: screenshotNow)
                for (variant, item) in [
                    ("one-claim", snapshot.item),
                    ("no-inline-text", AttentionFixtures.disputeWithoutInlineText().item),
                ] {
                    for (suffix, width) in [("", canvasWidth), ("-phone", CGFloat(390))] {
                        surfaces.append(
                            Surface(
                                name: "\(name)-\(variant)\(suffix)",
                                width: width,
                                view: AnyView(
                                    oneClaimDetail.screenshotCard(
                                        item,
                                        at: dynamicTypeSize,
                                        compactLayout: width < canvasWidth))))
                    }
                }
            }

            for (variant, routed) in [
                ("routed", AttentionFixtures.routedReviewDispute()),
                ("subset", AttentionFixtures.subsetReviewDispute()),
                ("settled", AttentionFixtures.settledReviewDispute()),
            ] {
                let routedClient = APIClientFactory.mock(server: MockServer(items: [routed]))
                let routedStore = InboxStore(client: routedClient)
                routedStore.replaceAll(with: [routed])
                await preloadReferences(routed.item, into: routedStore)
                let routedModel = DecisionModel(store: routedStore, itemID: routed.item.id)
                await routedModel.validate()
                await routedModel.refreshActionSurface()
                #expect(routedModel.validation == .validated)
                let routedDetail = DecisionDetailView(
                    store: routedStore, itemID: routed.item.id,
                    loadsAttachments: false, showsValidationProgress: false,
                    now: screenshotNow, model: routedModel)
                let expandedRoutedDetail = DecisionDetailView(
                    store: routedStore, itemID: routed.item.id, expandedDisclosures: [.runDetails],
                    loadsAttachments: false, showsValidationProgress: false,
                    now: screenshotNow, model: routedModel)
                let selectedRoutedDetail = DecisionDetailView(
                    store: routedStore, itemID: routed.item.id,
                    alternativeSelections: ["finding-1": .remediate, "finding-2": ._defer],
                    loadsAttachments: false, showsValidationProgress: false,
                    now: screenshotNow, model: routedModel)
                let reasonRoutedDetail = DecisionDetailView(
                    store: routedStore, itemID: routed.item.id, expandedFindings: ["finding-1"],
                    alternativeSelections: ["finding-1": .remediate],
                    loadsAttachments: false, showsValidationProgress: false,
                    now: screenshotNow, model: routedModel)
                let declineRoutedDetail = DecisionDetailView(
                    store: routedStore, itemID: routed.item.id,
                    alternativeSelections: ["finding-1": .decline, "finding-2": ._defer],
                    loadsAttachments: false, showsValidationProgress: false,
                    now: screenshotNow, model: routedModel)
                for (suffix, width, scheme) in [
                    ("", canvasWidth, ColorScheme.light),
                    ("-dark", canvasWidth, ColorScheme.dark),
                    ("-phone", CGFloat(390), ColorScheme.light),
                    ("-phone-dark", CGFloat(390), ColorScheme.dark),
                ] {
                    surfaces.append(
                        Surface(
                            name: "decision-review_dispute-\(variant)\(suffix)", width: width, colorScheme: scheme,
                            view: AnyView(
                                routedDetail.screenshotCard(
                                    routed.item, at: dynamicTypeSize, compactLayout: width < canvasWidth))))
                    surfaces.append(
                        Surface(
                            name: "decision-review_dispute-\(variant)-selected\(suffix)", width: width,
                            colorScheme: scheme,
                            view: AnyView(
                                selectedRoutedDetail.screenshotCard(
                                    routed.item, at: dynamicTypeSize, compactLayout: width < canvasWidth))))
                    if variant == "routed" {
                        surfaces.append(
                            Surface(
                                name: "decision-review_dispute-routed-decline\(suffix)", width: width,
                                colorScheme: scheme,
                                view: AnyView(
                                    declineRoutedDetail.screenshotCard(
                                        routed.item, at: dynamicTypeSize, compactLayout: width < canvasWidth))))
                        surfaces.append(
                            Surface(
                                name: "decision-review_dispute-routed-reason\(suffix)", width: width,
                                colorScheme: scheme,
                                view: AnyView(
                                    reasonRoutedDetail.screenshotCard(
                                        routed.item, at: dynamicTypeSize, compactLayout: width < canvasWidth))))
                    }
                    if variant == "subset" {
                        surfaces.append(
                            Surface(
                                name: "decision-review_dispute-subset-details\(suffix)", width: width,
                                colorScheme: scheme,
                                view: AnyView(
                                    expandedRoutedDetail.screenshotCard(
                                        routed.item, at: dynamicTypeSize, compactLayout: width < canvasWidth))))
                    }
                }
            }

            if var untyped = inbox.first(where: { $0.item._type == .agent_question })?.item {
                untyped.agent_question = nil
                let detail = DecisionDetailView(
                    store: store,
                    itemID: untyped.id,
                    loadsAttachments: false,
                    showsValidationProgress: false,
                    now: screenshotNow)
                surfaces.append(
                    Surface(
                        name: "decision-agent_question-untyped-phone",
                        width: 390,
                        view: AnyView(
                            detail.screenshotCard(
                                untyped, at: dynamicTypeSize, compactLayout: true))))
            }

            for type in [Components.Schemas.AttentionType.agent_question, .review_dispute] {
                guard let item = inbox.first(where: { $0.item._type == type })?.item else {
                    continue
                }
                let suite = "FreesideScreenshotCardFootPreferences-\(UUID().uuidString)"
                guard let defaults = UserDefaults(suiteName: suite) else {
                    throw ScreenshotError.preferencesUnavailable
                }
                defer { defaults.removePersistentDomain(forName: suite) }
                let preferences = DecisionSectionPreferences(defaults: defaults)
                preferences.evidenceExpanded = true
                preferences.detailsExpanded = true
                let foot = DecisionDetailView(
                    store: store,
                    itemID: item.id,
                    expandedDisclosures: [.recordedContext],
                    graphics: graphicPresentations(for: item),
                    loadsAttachments: false,
                    showsValidationProgress: false,
                    now: screenshotNow,
                    sectionPreferences: preferences)
                surfaces.append(
                    Surface(
                        name: "decision-\(type.rawValue)-foot",
                        view: AnyView(foot.screenshotCard(item, at: dynamicTypeSize))))
            }

            let realisticFindings = AttentionFixtures.findingAdjudicationRealisticMessages().item
            let findingsDetail = DecisionDetailView(
                store: store,
                itemID: realisticFindings.id,
                loadsAttachments: false,
                showsValidationProgress: false)
            for (suffix, colorScheme) in [("", ColorScheme.light), ("-dark", .dark)] {
                surfaces.append(
                    Surface(
                        name: "decision-finding_adjudication-realistic-messages\(suffix)",
                        colorScheme: colorScheme,
                        view: AnyView(
                            findingsDetail.screenshotCard(
                                realisticFindings, at: dynamicTypeSize))))
                surfaces.append(
                    Surface(
                        name: "decision-finding_adjudication-realistic-messages-phone\(suffix)",
                        width: 390,
                        colorScheme: colorScheme,
                        view: AnyView(
                            findingsDetail.screenshotCard(
                                realisticFindings, at: dynamicTypeSize, compactLayout: true))))
            }
            let expandedFindingsDetail = DecisionDetailView(
                store: store,
                itemID: realisticFindings.id,
                expandedFindings: ["review-finding-17"],
                loadsAttachments: false,
                showsValidationProgress: false,
                now: screenshotNow)
            surfaces.append(
                Surface(
                    name: "decision-finding_adjudication-expanded-phone",
                    width: 390,
                    view: AnyView(
                        expandedFindingsDetail.screenshotCard(
                            realisticFindings, at: dynamicTypeSize, compactLayout: true))))
            let selectedAlternativeSnapshot = AttentionFixtures.findingAdjudicationRealisticMessages()
            let selectedAlternativeStore = InboxStore(
                client: APIClientFactory.mock(server: MockServer(items: [selectedAlternativeSnapshot])))
            selectedAlternativeStore.replaceAll(with: [selectedAlternativeSnapshot])
            await preloadReferences(realisticFindings, into: selectedAlternativeStore)
            let selectedAlternativeModel = DecisionModel(
                store: selectedAlternativeStore, itemID: realisticFindings.id)
            await selectedAlternativeModel.validate()
            await selectedAlternativeModel.refreshActionSurface()
            #expect(selectedAlternativeModel.validation == .validated)
            let selectedAlternativeDetail = DecisionDetailView(
                store: selectedAlternativeStore,
                itemID: realisticFindings.id,
                alternativeSelections: ["review-finding-17": .dispute],
                loadsAttachments: false,
                showsValidationProgress: false,
                now: screenshotNow,
                model: selectedAlternativeModel)
            surfaces.append(
                Surface(
                    name: "decision-finding_adjudication-alternative-selected",
                    view: AnyView(
                        selectedAlternativeDetail.screenshotCard(
                            realisticFindings, at: dynamicTypeSize))))
            surfaces.append(
                Surface(
                    name: "decision-finding_adjudication-alternative-selected-phone",
                    width: 390,
                    view: AnyView(
                        selectedAlternativeDetail.screenshotCard(
                            realisticFindings, at: dynamicTypeSize, compactLayout: true))))
            let expandedReason = FindingReasonPreferences(defaults: nil)
            expandedReason.setExpanded(
                true, findingID: "review-finding-17", itemID: realisticFindings.id)
            let expandedReasonDetail = DecisionDetailView(
                store: store,
                itemID: realisticFindings.id,
                loadsAttachments: false,
                showsValidationProgress: false,
                now: screenshotNow,
                findingReasonPreferences: expandedReason)
            for (suffix, colorScheme) in [("", ColorScheme.light), ("-dark", .dark)] {
                surfaces.append(
                    Surface(
                        name: "decision-finding_adjudication-reason-expanded\(suffix)",
                        colorScheme: colorScheme,
                        view: AnyView(
                            expandedReasonDetail.screenshotCard(
                                realisticFindings, at: dynamicTypeSize))))
                surfaces.append(
                    Surface(
                        name: "decision-finding_adjudication-reason-expanded-phone\(suffix)",
                        width: 390,
                        colorScheme: colorScheme,
                        view: AnyView(
                            expandedReasonDetail.screenshotCard(
                                realisticFindings, at: dynamicTypeSize, compactLayout: true))))
            }
            var settled = try #require(inbox.first)
            settled.item.status = .resolved
            let emptyStore = InboxStore(client: client)
            emptyStore.replaceAll(with: [settled])
            for colorScheme in [ColorScheme.light, .dark] {
                try surfaces.append(
                    Surface(
                        name: "unified-list-empty-needs-you" + (colorScheme == .dark ? "-dark" : ""),
                        width: 320,
                        colorScheme: colorScheme,
                        view: AnyView(
                            UnifiedListView(
                                store: emptyStore, tasks: tasks,
                                navigation: screenshotNavigation(selecting: nil),
                                preferences: screenshotListPreferences()
                            ).screenshotContent(now: screenshotNow, sidebarHeight: 640))))
            }
            var framed = adjudication
            var report = try #require(framed.evidence_snapshot.first)
            report.id = "art-report-finding_adjudication"
            report._type = .verification_report
            report.digest = "sha256:report-finding_adjudication"
            report.metadata.media_type = .application_sol_json
            report.metadata.size_bytes = 8_192
            var transcript = report
            transcript.id = "art-transcript-finding_adjudication"
            transcript._type = .command_transcript
            transcript.digest = "sha256:transcript-finding_adjudication"
            transcript.metadata.media_type = .text_sol_plain
            transcript.metadata.size_bytes = 2_048
            framed.evidence_snapshot += [report, transcript]
            var reviewerLog = try #require(framed.agent_claims.first { $0.text == nil })
            reviewerLog.label = "reviewer log"
            reviewerLog.artifact_id = "art-reviewer-log-finding_adjudication"
            reviewerLog.digest = "sha256:reviewer-log-finding_adjudication"
            framed.agent_claims.append(reviewerLog)
            let framedSuite = "FreesideScreenshotFramedFootPreferences-\(UUID().uuidString)"
            guard let framedDefaults = UserDefaults(suiteName: framedSuite) else {
                throw ScreenshotError.preferencesUnavailable
            }
            defer { framedDefaults.removePersistentDomain(forName: framedSuite) }
            let framedPreferences = DecisionSectionPreferences(defaults: framedDefaults)
            framedPreferences.evidenceExpanded = true
            framedPreferences.detailsExpanded = true
            let framedDetail = DecisionDetailView(
                store: store,
                itemID: framed.id,
                loadsAttachments: false,
                showsValidationProgress: false,
                sectionPreferences: framedPreferences)
            for (suffix, colorScheme) in [("", ColorScheme.light), ("-dark", .dark)] {
                surfaces.append(
                    Surface(
                        name: "decision-finding_adjudication-foot-attachments\(suffix)",
                        colorScheme: colorScheme,
                        view: AnyView(
                            framedDetail.screenshotCard(framed, at: dynamicTypeSize))))
            }
            let segments: [FreesideSegmentedControl<Int>.Segment] = [
                .init(value: 0, label: "Open", count: 6),
                .init(value: 1, label: "Snoozed", count: 2),
                .init(value: 2, label: "Done"),
            ]
            for (suffix, colorScheme) in [("", ColorScheme.light), ("-dark", .dark)] {
                surfaces.append(
                    Surface(
                        name: "segmented-control-pointer-states\(suffix)",
                        width: 280,
                        colorScheme: colorScheme,
                        view: AnyView(
                            VStack(spacing: 12) {
                                FreesideSegmentedControl(
                                    accessibilityLabel: "Scope", segments: segments,
                                    selection: .constant(0), screenshotHovered: 1)
                                FreesideSegmentedControl(
                                    accessibilityLabel: "Scope", segments: segments,
                                    selection: .constant(0), screenshotPressed: 1)
                            }
                            .padding(12)
                            .background(Color.sidebarGround))))
            }

            surfaces.append(
                Surface(
                    name: "freshness-banner-revoked",
                    width: 640,
                    view: AnyView(
                        VStack(spacing: 0) {
                            StandingNotices(freshness: .unauthenticated, lastUpdatedAt: nil, onRePair: {})
                            Text("Inbox").padding()
                        })))
            for (suffix, scheme) in [("", ColorScheme.light), ("-dark", .dark)] {
                surfaces.append(
                    Surface(
                        name: "revoked-pane" + suffix,
                        width: 860,
                        colorScheme: scheme,
                        view: AnyView(
                            StandingDetailColumn(
                                notices: StandingNotices(
                                    saveWarning: nil, onDismissSaveWarning: {},
                                    freshness: .unauthenticated, lastUpdatedAt: nil, onRePair: nil,
                                    operation: nil, reason: { _ in nil }, onOpenSystemHealth: nil,
                                    placement: .detailColumn)
                            ) { _ in
                                RevokedPane(onRePair: {}).frame(height: 320)
                            }
                            .background(Color.ground))))
            }
            surfaces.append(
                Surface(
                    name: "detail-column-standing-notices",
                    width: 1_300,
                    view: AnyView(
                        StandingDetailColumn(
                            notices: StandingNotices(
                                saveWarning:
                                    "The task was accepted, but its prompt history couldn't be saved.",
                                onDismissSaveWarning: {},
                                freshness: .fresh, lastUpdatedAt: stoppedStale, onRefresh: {},
                                operation: operatorStopped,
                                reason: { _ in
                                    "The daemon stopped unattended operation after repeated restarts"
                                },
                                onOpenSystemHealth: { _ in },
                                placement: .detailColumn)
                        ) { topMargin in
                            recommendedDetail.screenshotCard(
                                adjudication, at: dynamicTypeSize, topMargin: topMargin)
                        }
                        .background(Color.ground))))
            for (suffix, scheme) in [("", ColorScheme.light), ("-dark", .dark)] {
                surfaces.append(
                    Surface(
                        name: "standing-notices-small-phone" + suffix,
                        width: 375,
                        colorScheme: scheme,
                        view: AnyView(
                            VStack(spacing: 0) {
                                StandingNotices(
                                    freshness: .fresh, lastUpdatedAt: stoppedFresh, onRefresh: {},
                                    operation: findingStopped,
                                    reason: { _ in
                                        "The daemon stopped unattended operation after repeated restarts"
                                    },
                                    onOpenSystemHealth: { _ in })
                                recommendedDetail.screenshotCard(adjudication, at: dynamicTypeSize)
                            }
                            .frame(height: 667, alignment: .top)
                            .clipped()
                            .background(Color.ground))))
                surfaces.append(
                    Surface(
                        name: "standing-notices-open-small-phone" + suffix,
                        width: 375,
                        colorScheme: scheme,
                        view: AnyView(
                            StandingNotices(
                                freshness: .unauthenticated, lastUpdatedAt: stoppedStale, onRePair: {},
                                operation: findingStopped,
                                reason: { _ in
                                    "The daemon stopped unattended operation after repeated restarts"
                                },
                                onOpenSystemHealth: { _ in },
                                isExpanded: true
                            )
                            .frame(height: 667, alignment: .top)
                            .background(Color.ground))))
                surfaces.append(
                    Surface(
                        name: "standing-notices-stack-phone" + suffix,
                        width: 390,
                        colorScheme: scheme,
                        view: AnyView(
                            VStack(spacing: 0) {
                                StandingNotices(
                                    saveWarning:
                                        "The task was accepted, but its prompt history couldn't be saved.",
                                    freshness: .unauthenticated, lastUpdatedAt: stoppedStale, onRePair: {},
                                    operation: operatorStopped,
                                    reason: { _ in
                                        "The daemon stopped unattended operation after repeated restarts"
                                    },
                                    onOpenSystemHealth: { _ in })
                                Text("Inbox").padding()
                            }
                            .background(Color.ground))))
            }
            surfaces.append(
                Surface(
                    name: "pairing-phone",
                    width: 390,
                    view: AnyView(
                        PairingView(model: pairing, address: pairingAddress) { _ in }.screenshotContent(
                            now: pairingFacts.code_expires_at.addingTimeInterval(-14 * 60)))))
            surfaces.append(
                Surface(
                    name: "pairing-expiring-phone",
                    width: 390,
                    view: AnyView(
                        PairingView(model: pairing, address: pairingAddress) { _ in }.screenshotContent(
                            now: pairingFacts.code_expires_at.addingTimeInterval(-45)))))
            var submitOnlyFacts = MockServer.pairingFacts
            submitOnlyFacts.granted_scope = .submit_only
            let submitOnlyPairing = PairingModel(
                client: APIClientFactory.mock(
                    server: MockServer(
                        authMode: .enforcing, pairingCodes: ["483911": .valid], pairingFacts: submitOnlyFacts)),
                credentials: InMemoryCredentialStore(),
                pairingCode: "483911",
                displayName: "Operator's iPhone")
            await submitOnlyPairing.refreshFacts()
            #expect(submitOnlyPairing.facts?.granted_scope == .submit_only)
            surfaces.append(
                Surface(
                    name: "pairing-scope-mismatch-phone",
                    width: 390,
                    view: AnyView(
                        PairingView(model: submitOnlyPairing, address: pairingAddress) { _ in }.screenshotContent(
                            now: submitOnlyFacts.code_expires_at.addingTimeInterval(-14 * 60)))))
            let paneRevised = AttentionFixtures.revisedSpecification()
            let paneStore = InboxStore(client: client)
            paneStore.replaceAll(with: [paneRevised])
            let paneDetail = DecisionDetailView(
                store: paneStore,
                itemID: paneRevised.item.id,
                graphics: .init(),
                loadsAttachments: false,
                showsValidationProgress: false,
                now: screenshotNow)
            for width in [CGFloat(320), 480] {
                surfaces.append(
                    Surface(
                        name: "decision-spec_approval-specification-reader-\(Int(width))",
                        width: width,
                        view: AnyView(
                            paneDetail.screenshotSpecApprovalReader(.specification, item: paneRevised.item))))
                surfaces.append(
                    Surface(
                        name: "decision-spec_approval-diff-reader-\(Int(width))",
                        width: width,
                        view: AnyView(
                            paneDetail.screenshotSpecApprovalReader(.diff, item: paneRevised.item))))
            }
            surfaces.append(
                Surface(
                    name: "decision-spec_approval-diff-reader-later-hunks",
                    width: 720,
                    view: AnyView(
                        paneDetail.screenshotSpecApprovalReader(
                            .diff, item: paneRevised.item, expandsLaterHunks: true))))
            surfaces.append(
                Surface(
                    name: "menu-panel-keyboard-control",
                    width: 320,
                    view: AnyView(
                        DaemonMenuPanel(
                            state: .running(panelHealth, restartObserved: false),
                            actionError: nil,
                            needsYou: .init(rows: 6),
                            actions: panelActions
                        )
                        .screenshotHovering(.showNeedsYou)
                        .screenshotHighlighting(.control))))
            surfaces.append(
                Surface(
                    name: "menu-panel-keyboard-stop-action",
                    width: 320,
                    view: AnyView(
                        DaemonMenuPanel(
                            state: .running(panelHealth, restartObserved: false),
                            actionError: nil,
                            needsYou: .init(rows: 6),
                            unattendedStopped: .init(
                                sentence: "Unattended operation is stopped by operator decision.",
                                actionTitle: "Review to Resume",
                                itemID: "system-health-unattended-stopped-operator"),
                            actions: panelActions
                        )
                        .screenshotHighlighting(.stopAction))))
            surfaces.append(contentsOf: try pendingStopsSurfaces())
            let markdownDispute = AttentionFixtures.markdownReviewDispute()
            let markdownDisputeStore = InboxStore(
                client: APIClientFactory.mock(server: MockServer(items: [markdownDispute])))
            markdownDisputeStore.replaceAll(with: [markdownDispute])
            await preloadReferences(markdownDispute.item, into: markdownDisputeStore)
            let markdownDisputeModel = DecisionModel(store: markdownDisputeStore, itemID: markdownDispute.item.id)
            await markdownDisputeModel.validate()
            await markdownDisputeModel.refreshActionSurface()
            #expect(markdownDisputeModel.validation == .validated)
            let markdownDisputeDetail = DecisionDetailView(
                store: markdownDisputeStore, itemID: markdownDispute.item.id,
                loadsAttachments: false, showsValidationProgress: false,
                now: screenshotNow, model: markdownDisputeModel)
            let markdownFindings = AttentionFixtures.findingAdjudicationMarkdownMessages().item
            let markdownFindingsDetail = DecisionDetailView(
                store: store,
                itemID: markdownFindings.id,
                loadsAttachments: false,
                showsValidationProgress: false)
            for (suffix, width) in [("", canvasWidth), ("-phone", CGFloat(390))] {
                surfaces.append(
                    Surface(
                        name: "decision-review_dispute-markdown\(suffix)", width: width,
                        view: AnyView(
                            markdownDisputeDetail.screenshotCard(
                                markdownDispute.item, at: dynamicTypeSize, compactLayout: width < canvasWidth))))
                surfaces.append(
                    Surface(
                        name: "decision-finding_adjudication-markdown\(suffix)", width: width,
                        view: AnyView(
                            markdownFindingsDetail.screenshotCard(
                                markdownFindings, at: dynamicTypeSize, compactLayout: width < canvasWidth))))
            }
            let unreachableStore = InboxStore(client: client)
            unreachableStore.freshness = .unreachable
            let unreachableAttemptAt = screenshotNow.addingTimeInterval(-30)
            let unreachableHostStatus = HostDaemonStatus(
                state: .unreachable,
                startFailure: DaemonStartFailure(
                    message: #"listen "100.64.0.1:7331": bind: address already in use"#,
                    loggedAt: screenshotNow.addingTimeInterval(-3 * 60),
                    logURL: URL(
                        fileURLWithPath: "/Users/operator/Library/Application Support/Freeside/daemon/freesided.log")))
            for (device, width) in [("mac", CGFloat(320)), ("iphone", CGFloat(390))] {
                for (theme, scheme) in [("light", ColorScheme.light), ("dark", ColorScheme.dark)] {
                    let list = UnifiedListView(
                        store: unreachableStore,
                        tasks: [],
                        navigation: screenshotNavigation(selecting: nil),
                        preferences: try screenshotListPreferences(),
                        lastAttemptAt: unreachableAttemptAt)
                    let view: AnyView =
                        if device == "mac" {
                            AnyView(
                                VStack(spacing: 0) {
                                    list
                                    SidebarFooter(
                                        freshness: .unreachable, lastUpdatedAt: nil, showsWorkStatus: false,
                                        listLoaded: false, onOpenSettings: {}, onOpenWorkStatus: {},
                                        onOpenUsage: {}, onLeaveWorkStatus: {})
                                }
                                .frame(minHeight: 640)
                                .background(Color.sidebarGround)
                                .environment(\.hostDaemonStatus, unreachableHostStatus))
                        } else {
                            AnyView(
                                list
                                    .frame(minHeight: 640)
                                    .background(Color.sidebarGround)
                                    .environment(\.hostDaemonStatus, nil))
                        }
                    surfaces.append(
                        Surface(
                            name: "unified-list-unreachable-\(device)-\(theme)",
                            width: width,
                            colorScheme: scheme,
                            view: view))
                }
            }
        }

        private func taskStyleSurfaces() -> [Surface] {
            let rail: [TimelineRail.Row] = [
                .init(kind: .event, label: "Review round 3 · Findings", recordedAt: screenshotNow, isNewest: true),
                .init(kind: .event, label: "Implementation completed · Pass 2", recordedAt: nil),
                .init(kind: .stageStart(nil), label: "Run submitted", recordedAt: nil),
            ]
            return [ColorScheme.light, .dark].map { scheme in
                Surface(
                    name: "task-style-\(scheme)", width: 390, colorScheme: scheme,
                    view: AnyView(
                        VStack(alignment: .leading, spacing: 12) {
                            StateChip(label: "Specification Approval Required", cut: .attention)
                            StateChip(label: "Stopping", cut: .ink)
                            StateChip(label: "Superseded Run · Historical", cut: .faint)
                            StateChip(
                                label: "Stop Unconfirmed · No New Work · Inspect the Recorded Outcome",
                                cut: .ink)
                            SentenceDisclosure(
                                label: "Campaign", summary: "current · 2 attempts · from Sep 11",
                                isExpanded: .constant(false)
                            ) { EmptyView() }
                            SentenceDisclosure(
                                label: "Run Details", summary: "Implementation · retry of attempt 1",
                                isExpanded: .constant(true)
                            ) {
                                Text("Reason: retry").font(FreesideFont.callout)
                                    .frame(maxWidth: .infinity, alignment: .leading)
                            }
                            FreesideLink(title: "Open run history")
                            TimelineRail(rows: rail)
                        }.padding(24).foregroundStyle(Color.ink).background(Color.ground)))
            }
        }

        private func finalReviewFrameSurfaces(
            store: InboxStore, at dynamicTypeSize: DynamicTypeSize
        ) -> [Surface] {
            let clean = AttentionFixtures.fixture(type: .ready_for_final_review).item
            let detail = DecisionDetailView(
                store: store,
                itemID: clean.id,
                loadsAttachments: false,
                showsValidationProgress: false,
                now: screenshotNow)
            let width = Self.detailColumnWidth
            return [("clean", clean), ("degraded", AttentionFixtures.degradedReady().item)].flatMap {
                name, item in
                [("light", ColorScheme.light), ("dark", ColorScheme.dark)].map { theme, scheme in
                    Surface(
                        name: "decision-ready-4b-\(name)-\(theme)",
                        width: width,
                        colorScheme: scheme,
                        view: AnyView(
                            detail.screenshotCard(item, at: dynamicTypeSize)))
                }
            }
        }

        private func cardStyleSurfaces() -> [Surface] {
            [ColorScheme.light, .dark].map { scheme in
                Surface(
                    name: "card-style-\(scheme)", width: 390, colorScheme: scheme,
                    view: AnyView(
                        VStack(alignment: .leading, spacing: 12) {
                            CardEyebrow(
                                keyword: "Ready for Final Review",
                                chip: StateChip(label: "High", cut: .attention))
                            CardEyebrow(
                                keyword: "Agent Question", carriesInfo: true,
                                rendersInteractiveControls: false)
                            QuoteBlock(
                                producer: "Agent summary", carriesInfo: true,
                                rendersInteractiveControls: false
                            ) {
                                Text("Both review rounds converged; one concern remains open.")
                                    .font(FreesideFont.statement)
                            }
                            QuoteBlock {
                                Text("The retry reuses the approved specification.")
                                    .font(FreesideFont.cardBody)
                            }
                            SystemCallout {
                                Text("Accepting publishes the pull request.")
                                    .font(FreesideFont.cardBody)
                            }
                            Notice(
                                tone: .neutral, keyword: "Stale",
                                sentence: "The base advanced after this card was raised.")
                            Notice(
                                tone: .accent, keyword: "Revised",
                                sentence: "A revised specification is ready.",
                                action: .init(label: "Open", handler: {}))
                            Notice(
                                tone: .wax, keyword: "Failed",
                                sentence: "The daemon could not confirm the submission.")
                            HStack(alignment: .firstTextBaseline, spacing: 8) {
                                Text("Store first, then API").font(FreesideFont.cardBody)
                                CompactMark(text: "Agent recommends")
                            }
                            FactRow(label: "Checks", chip: StateChip(label: "Degraded", cut: .attention))
                            FactRow(label: "Pull request", value: "owner/repo#7")
                        }.padding(24).foregroundStyle(Color.ink).background(Color.ground)))
            }
        }

        private func choiceListSurfaces() -> [Surface] {
            [ColorScheme.light, .dark].map { scheme in
                Surface(
                    name: "choice-list-\(scheme)", width: 390, colorScheme: scheme,
                    view: AnyView(
                        VStack(alignment: .leading, spacing: 22) {
                            VStack(alignment: .leading, spacing: 10) {
                                KeywordLabel(text: "Route")
                                ChoiceList(
                                    accessibilityLabel: "Route for finding 1",
                                    options: [
                                        .init(
                                            value: "decline", label: "Decline the finding",
                                            consequence:
                                                "Nothing changes in the PR; the finding is recorded as declined.",
                                            mark: "Proposed", register: .quote),
                                        .init(
                                            value: "fix", label: "Fix in this PR",
                                            consequence:
                                                "Starts a remediator limited to the run's allowed paths and re-reviews the PR.",
                                            register: .quote),
                                    ],
                                    selection: .constant("fix"))
                            }
                            VStack(alignment: .leading, spacing: 10) {
                                KeywordLabel(text: "Route")
                                ChoiceList(
                                    accessibilityLabel: "What to do with the answer",
                                    options: [
                                        .init(value: "retry", label: "Retry implementation", register: .item),
                                        .init(value: "revise", label: "Revise specification", register: .item),
                                    ],
                                    selection: .constant("retry"))
                            }
                        }.padding(24).foregroundStyle(Color.ink).background(Color.ground2)))
            } + [ColorScheme.light, .dark].map(quietChoiceListSurface)
        }

        private func quietChoiceListSurface(_ scheme: ColorScheme) -> Surface {
            let options: [ChoiceList<String>.Option] = [
                .init(
                    value: "keep", label: "Keep the two-question limit",
                    consequence: "Preserves the size of a decision card.",
                    mark: "Agent recommends", key: .number(2), register: .quote),
                .init(
                    value: "raise", label: "Raise the limit to four",
                    consequence: "Needs a longer card and a scroll test.", key: .number(1), register: .quote),
                .init(
                    value: "write", label: "Write Your Own Answer",
                    consequence: "Your words go in the note.", key: .writing, register: .item),
            ]
            return Surface(
                name: "choice-list-quiet-\(scheme)", width: 390, colorScheme: scheme,
                view: AnyView(
                    VStack(alignment: .leading, spacing: ReaderScale.sectionGap) {
                        ChoiceList(
                            accessibilityLabel: "Answer", options: options, selection: .constant("raise"),
                            style: .quiet)
                        ReaderRule()
                        VStack(alignment: .leading, spacing: ReaderScale.lineGap) {
                            ReaderHeading(title: "Choices Offered")
                            ChoiceList(
                                accessibilityLabel: "Choices offered", options: options,
                                selection: .constant(""), isInert: true, style: .quiet)
                        }
                    }
                    .padding(24).foregroundStyle(Color.ink).background(Color.ground).readerTreatment()))
        }

        private func pendingStopsSurfaces() throws -> [Surface] {
            let snapshots = Array(TaskFixtures.defaultTasks().prefix(2))
            try #require(snapshots.count == 2)
            let revision = try #require(snapshots.map(\.as_of_revision).max())
            let cache = InMemoryCacheStore()
            try cache.save(
                .init(
                    cursors: .init(
                        syncEpoch: "fixture-epoch", lastFullSnapshotRevision: revision,
                        highestObservedServerRevision: revision), attentionItems: [],
                    tasks: snapshots))
            let coordinator = SyncCoordinator(client: APIClientFactory.mock(), cache: cache)
            coordinator.store.freshness = .fresh
            for (index, snapshot) in snapshots.enumerated() {
                let prepared = try #require(coordinator.taskStop.prepare(taskID: snapshot.task.id))
                var command = prepared.entry.command
                command.command_id = "cmd-stop-\(index)"
                #expect(
                    coordinator.retainTaskStop(
                        PendingTaskStop(
                            command: command, taskName: prepared.entry.taskName,
                            projectName: prepared.entry.projectName)))
            }
            return [ColorScheme.light, .dark].map { scheme in
                Surface(
                    name: "task-stop-pending-\(scheme)", width: 390, colorScheme: scheme,
                    view: AnyView(TaskStopRecoveryView(coordinator: coordinator, rendersScrollableContent: false)))
            }
        }

        private func taskPageSurfaces(at dynamicTypeSize: DynamicTypeSize) throws -> [Surface] {
            let lines = [
                TaskStageFixtures.line(.implementer, agent: "claude", pool: "A"),
                TaskStageFixtures.line(.reviewer, agent: "codex", pool: nil),
            ]
            let question = TaskStageFixtures.item(.agent_question, id: "page-question", hoursOld: 0)
            let approval = TaskStageFixtures.item(.spec_approval, id: "page-approval", hoursOld: 2)
            let adjudication = TaskStageFixtures.item(.finding_adjudication, id: "page-adjudication", hoursOld: 6)

            var open = TaskStageFixtures.page(.review)
            open.task.task_lines = lines
            open.items = [question]
            var several = open
            several.items = [question, approval, adjudication]
            var working = TaskStageFixtures.page(.implementation)
            working.task.source = .init(
                value1: .work_item_artifact(
                    .init(
                        kind: .work_item_artifact, work_item_artifact_id: "artifact-working",
                        work_item_artifact_digest: .init(value1: "sha256:" + String(repeating: "e", count: 64)))))
            working.task.issue = nil
            working.task.task_lines = lines
            var liveWriterPage = working
            liveWriterPage.task.issue = .init(
                value1: .init(repo: "freeside-ai/freeside", repository_id: 1, issue_number: 654))
            let workingRun = try #require(working.runs.first).run
            let writer = try #require(
                workingRun.stages.last {
                    RunDisplay.canonicalStageName($0.name) == Components.Schemas.StageName.implementation.rawValue
                }?.attempts.last?.invocation_id)
            let liveWriter = Components.Schemas.RunTimeline(
                as_of_revision: 12, as_of: RunFixtures.screenshotInstant, run_id: workingRun.id, milestones: [],
                invocations: [
                    .init(
                        invocation_id: writer, run_id: workingRun.id, status: .running, live: true,
                        observed_at: RunFixtures.screenshotInstant)
                ],
                review: nil, admissions: [], outcomes: RunFixtures.noOutcomes)
            var placed = liveWriter
            placed.invocations = []
            placed.admissions = [
                RunFixtures.writerAdmission(
                    writer, at: RunFixtures.screenshotInstant, isolationClass: "cordoned_host_process")
            ]
            placed.admissions[0].execution_host_id = ExecutionHostFixtures.studioID
            var specifying = TaskStageFixtures.page(.specification)
            specifying.task.task_lines = [TaskStageFixtures.line(.specifier, agent: "claude", pool: "A")]
            let specifyingRun = try #require(specifying.runs.first).run
            let specifier = try #require(
                specifyingRun.stages.last {
                    RunDisplay.canonicalStageName($0.name) == Components.Schemas.StageName.specification.rawValue
                }?.attempts.last?.invocation_id)
            let liveSpecifier = Components.Schemas.RunTimeline(
                as_of_revision: 12, as_of: RunFixtures.screenshotInstant, run_id: specifyingRun.id, milestones: [],
                invocations: [
                    .init(
                        invocation_id: specifier, run_id: specifyingRun.id, status: .running, live: true,
                        observed_at: RunFixtures.screenshotInstant)
                ],
                review: nil,
                admissions: [
                    RunFixtures.writerAdmission(specifier, role: .specifier, at: RunFixtures.screenshotInstant)
                ],
                outcomes: RunFixtures.noOutcomes)
            let verifying = RunFixtures.verifyingTimeline(
                runID: workingRun.id, stepStartedAt: screenshotNow.addingTimeInterval(-7 * 60))
            var externalRound = TaskStageFixtures.page(TaskHistoryFixtures.externalRoundVerifying())
            externalRound.task.task_lines = lines
            externalRound.runs[0].run.outcome = .pending
            externalRound.runs[0].run.latest_milestone = .init(value1: .verification_started)
            var finished = TaskStageFixtures.page(.review)
            finished.task.task_lines = lines
            finished.task.lifecycle = .finished
            finished.task.wip = false
            finished.runs[0].run.lifecycle = .finished
            finished.runs[0].run.outcome = .published
            finished.runs[0].run.completion = .init(
                value1: .init(
                    pr_number: 2431, pr_reference: .init(value1: .init(repo: "freeside-ai/freeside", number: 2431)),
                    merge_commit_sha: "4be1d0a7", recorded_at: Date(timeIntervalSince1970: 1_786_500_000)))

            var lookAlike = open
            lookAlike.task.created_at = try #require(
                open.history?.events.first { $0.kind == .task_created }?.recorded_at)
            var twin = TaskFixtures.approvedCampaign().task
            twin.task = lookAlike.task
            twin.task.id = "task-\(RunFixtures.readyRunID)"
            twin.task.created_at = lookAlike.task.created_at.addingTimeInterval(-26 * 3600)

            var surfaces: [Surface] = []
            for (name, page, leading, identifiersOpen, others, runTimelines) in [
                ("task-page-open", open, Optional(question), false, [], []),
                ("task-page-open-identifiers", open, Optional(question), true, [], []),
                ("task-page-look-alike", lookAlike, Optional(question), false, [twin], []),
                ("task-page-several", several, Optional(question), false, [], []),
                ("task-page-several-approval", several, Optional(approval), false, [], []),
                ("task-page-working", working, nil, false, [], []),
                ("task-page-live-writer", liveWriterPage, nil, false, [], [liveWriter]),
                ("task-page-host", working, nil, false, [], [placed]),
                ("task-page-live-specifier", specifying, nil, false, [], [liveSpecifier]),
                ("task-page-verifying", working, nil, false, [], [verifying]),
                ("task-page-external-round", externalRound, nil, false, [], []),
                ("task-page-finished", finished, nil, false, [], []),
            ] {
                let (coordinator, task) = try TaskStageFixtures.coordinator(
                    page, runTimelines: runTimelines, conversations: AttentionFixtures.defaultConversations(),
                    otherTasks: others)
                let timeline = try #require(page.history)
                let disclosures = TaskTimelineDisclosurePreferences(defaults: nil)
                disclosures.setExpanded(identifiersOpen, .identifiers, taskID: timeline.task_id)
                let view = TaskPageView(coordinator: coordinator, snapshot: task, onOpenRun: { _ in })
                let card = DecisionDetailView(
                    store: coordinator.store, itemID: (leading ?? question).item.id, loadsAttachments: false,
                    showsValidationProgress: false)
                for scheme in [ColorScheme.light, .dark] {
                    let suffix = scheme == .dark ? "-dark" : ""
                    for (width, compact, tail) in [(CGFloat?.none, false, ""), (390, true, "-390")] {
                        surfaces.append(
                            Surface(
                                name: name + tail + suffix, width: width, colorScheme: scheme,
                                nativeAppearance: true,
                                view: AnyView(
                                    view.screenshotContent(
                                        timeline, disclosures: disclosures, leadingItemID: leading?.item.id,
                                        leadingCard: leading.map {
                                            AnyView(
                                                card.screenshotPageCard(
                                                    $0.item, at: dynamicTypeSize, compactLayout: compact))
                                        },
                                        decisionIdentifiers: leading.map {
                                            DecisionDetailView.identifierRows(
                                                $0.item, proposalFacts: nil, effectProposalFacts: nil)
                                        } ?? []
                                    )
                                    .environment(\.executionHostNames, ExecutionHostsScreenshots.names))))
                    }
                }
            }
            var approved = approval
            approved.item.status = .resolved
            var answered = TaskStageFixtures.item(.agent_question, id: "page-answered", hoursOld: 1)
            answered.item.status = .superseded
            answered.item.conversation_id = "conv-page-answered"
            var answeredThread = try #require(AttentionFixtures.defaultConversations().first)
            answeredThread.conversation.id = "conv-page-answered"
            answeredThread.conversation.messages = zip(
                answeredThread.conversation.messages,
                [
                    "Should the migration pause between projects?",
                    "Yes. Each project finishes and verifies before the next one starts.",
                ]
            ).map { message, body in
                var message = message
                message.id = "answered-" + message.id
                message.conversation_id = "conv-page-answered"
                message.body = body
                return message
            }
            var earlier = finished
            earlier.items = [answered, approved]
            let (earlierCoordinator, earlierTask) = try TaskStageFixtures.coordinator(
                earlier, conversations: AttentionFixtures.defaultConversations() + [answeredThread])
            let earlierTimeline = try #require(earlier.history)
            let earlierFolds = TaskTimelineDisclosurePreferences(defaults: nil)
            earlierFolds.setExpanded(true, .conversation("conv-page-answered"), taskID: earlierTimeline.task_id)
            let earlierView = TaskPageView(coordinator: earlierCoordinator, snapshot: earlierTask, onOpenRun: { _ in })
            for scheme in [ColorScheme.light, .dark] {
                let suffix = scheme == .dark ? "-dark" : ""
                for (width, tail) in [(CGFloat?.none, ""), (390, "-390")] {
                    surfaces.append(
                        Surface(
                            name: "task-page-earlier-conversations" + tail + suffix, width: width,
                            colorScheme: scheme, nativeAppearance: true,
                            view: AnyView(earlierView.screenshotContent(earlierTimeline, disclosures: earlierFolds))))
                }
            }
            let earlierCard = DecisionDetailView(
                store: earlierCoordinator.store, itemID: approved.item.id, loadsAttachments: false,
                showsValidationProgress: false, tasks: earlierCoordinator.tasks)
            for scheme in [ColorScheme.light, .dark] {
                surfaces.append(
                    Surface(
                        name: "task-page-earlier-card" + (scheme == .dark ? "-dark" : ""), colorScheme: scheme,
                        nativeAppearance: true,
                        view: AnyView(
                            earlierView.screenshotContent(
                                earlierTimeline, leadingItemID: approved.item.id,
                                leadingCard: AnyView(
                                    earlierCard.screenshotPageCard(approved.item, at: dynamicTypeSize)),
                                decisionIdentifiers: DecisionDetailView.identifierRows(
                                    approved.item, proposalFacts: nil, effectProposalFacts: nil),
                                returnsToTask: true))))
            }
            return surfaces
        }

        private func taskSpecificationReaderSurfaces() -> [Surface] {
            let digest = "sha256:" + String(repeating: "c", count: 64)
            let loader = AttachmentLoader(client: APIClientFactory.mock(server: MockServer(attachments: [:])))
            let bytes = Data(
                """
                # Specification

                Store first, then API. Existing rows migrate before any client can read them.

                ## Acceptance

                - The API keeps the old shape for one release.
                """.utf8)
            var surfaces: [Surface] = []
            for (name, version, content) in [
                ("task-specification-reader", 2, TaskDocumentReaderSheet.Content.loaded(bytes)),
                ("task-specification-reader-unavailable", nil, .unavailable),
            ] {
                let sheet = TaskDocumentReaderSheet(
                    request: .init(digest: digest, document: .specification(version: version)), attachments: loader,
                    content: content)
                for scheme in [ColorScheme.light, .dark] {
                    let suffix = scheme == .dark ? "-dark" : ""
                    for (width, tail) in [(CGFloat(720), ""), (390, "-phone")] {
                        surfaces.append(
                            Surface(
                                name: name + tail + suffix, width: width, colorScheme: scheme,
                                view: AnyView(sheet.screenshotContent)))
                    }
                }
            }
            return surfaces
        }

        private func taskPromptReaderSurfaces() -> [Surface] {
            let digest = "sha256:" + String(repeating: "e", count: 64)
            let loader = AttachmentLoader(client: APIClientFactory.mock(server: MockServer(attachments: [:])))
            let bytes = Data(
                """
                Add a health endpoint to the daemon's API so the app can tell a stopped daemon from a slow one.

                Keep the old status route for one release, and say so in the README.
                """.utf8)
            var surfaces: [Surface] = []
            for (name, content) in [
                ("task-prompt-reader", TaskDocumentReaderSheet.Content.loaded(bytes)),
                ("task-prompt-reader-unavailable", .unavailable),
            ] {
                let sheet = TaskDocumentReaderSheet(
                    request: .init(digest: digest, document: .prompt), attachments: loader, content: content)
                for scheme in [ColorScheme.light, .dark] {
                    let suffix = scheme == .dark ? "-dark" : ""
                    for (width, tail) in [(CGFloat(720), ""), (390, "-phone")] {
                        surfaces.append(
                            Surface(
                                name: name + tail + suffix, width: width, colorScheme: scheme,
                                view: AnyView(sheet.screenshotContent)))
                    }
                }
            }
            return surfaces
        }

        private func taskStopSurfaces() throws -> [Surface] {
            var surfaces: [Surface] = []
            let original = try #require(TaskFixtures.defaultTasks().first)
            for state in [
                "queued", "specification", "implementation", "uncertain", "accepted", "failed", "confirmed", "offline",
                "finished", "abandoned",
            ] {
                var snapshot = original
                snapshot.task.display_names.task = .init(
                    text: "Update the release notes and verify the download links", source: ._operator)
                if state == "queued" {
                    snapshot.task.run_ids = []
                    snapshot.task.campaign_ids = []
                    snapshot.task.current_position = nil
                    snapshot.task.wip = false
                }
                if state == "specification" { snapshot.task.current_position?.value1.stage = "specification" }
                if state == "finished" { snapshot.task.lifecycle = .finished }
                if state == "abandoned" { snapshot = TaskFixtures.explicitlyAbandoned(snapshot) }
                if ["accepted", "failed", "confirmed"].contains(state) {
                    snapshot = TaskFixtures.confirmedStopped(snapshot)
                    if state != "confirmed" {
                        snapshot.task.lifecycle = original.task.lifecycle
                        snapshot.task.wip = original.task.wip
                        snapshot.task.cancellation?.value1.state = state == "failed" ? .failed_to_stop : .requested
                        if state == "failed" {
                            snapshot.task.cancellation?.value1.acknowledgement?.value1.state = .failed_to_stop
                        } else {
                            snapshot.task.cancellation?.value1.acknowledgement = nil
                        }
                    }
                }
                let cache = InMemoryCacheStore()
                try cache.save(
                    .init(
                        cursors: .init(
                            syncEpoch: "fixture-epoch", lastFullSnapshotRevision: snapshot.as_of_revision,
                            highestObservedServerRevision: snapshot.as_of_revision), attentionItems: [],
                        tasks: [snapshot]))
                let coordinator = SyncCoordinator(client: APIClientFactory.mock(), cache: cache)
                coordinator.store.freshness = state == "offline" ? .unreachable : .fresh
                if state == "uncertain", let prepared = coordinator.taskStop.prepare(taskID: snapshot.task.id) {
                    #expect(coordinator.retainTaskStop(prepared.entry))
                }
                for scheme in [ColorScheme.light, .dark] {
                    surfaces.append(
                        Surface(
                            name: "task-stop-\(state)-\(scheme)", width: 390, colorScheme: scheme,
                            view: AnyView(
                                VStack(alignment: .leading, spacing: 16) {
                                    Text(snapshot.task.display_names.task.text).font(FreesideFont.title)
                                    Text(TaskDisplay.projectName(snapshot.task)).font(FreesideFont.callout)
                                    TaskActionsMenu(
                                        coordinator: coordinator, taskID: snapshot.task.id,
                                        confirmation: .constant(nil), completion: .constant(nil),
                                        deletion: .constant(nil),
                                        lineChange: .constant(nil), rendersInteractiveControls: false)
                                    TaskStopView(coordinator: coordinator, taskID: snapshot.task.id)
                                }.padding(24).foregroundStyle(Color.ink).background(Color.ground))))
                    if state == "queued", let confirmation = coordinator.taskStop.prepare(taskID: snapshot.task.id) {
                        surfaces.append(
                            Surface(
                                name: "task-stop-confirmation-\(scheme)", width: 390, colorScheme: scheme,
                                view: AnyView(
                                    TaskStopConfirmationView(
                                        entry: confirmation.entry, rendersScrollableContent: false, onConfirm: {}))))
                    }
                }
            }
            var completable = try #require(
                TaskFixtures.defaultTasks().first { $0.task.wip && TaskDisplay.offersCompletion($0.task) })
            completable.task.display_names.task = .init(
                text: "Update the release notes and verify the download links", source: ._operator)
            let confirmCache = InMemoryCacheStore()
            try confirmCache.save(
                .init(
                    cursors: .init(
                        syncEpoch: "fixture-epoch", lastFullSnapshotRevision: completable.as_of_revision,
                        highestObservedServerRevision: completable.as_of_revision), attentionItems: [],
                    tasks: [completable]))
            let confirmCoordinator = SyncCoordinator(client: APIClientFactory.mock(), cache: confirmCache)
            confirmCoordinator.store.freshness = .fresh
            if let confirmation = confirmCoordinator.taskCompletion.prepare(taskID: completable.task.id) {
                for scheme in [ColorScheme.light, .dark] {
                    surfaces.append(
                        Surface(
                            name: "task-complete-confirmation-\(scheme)", width: 390, colorScheme: scheme,
                            view: AnyView(
                                TaskCompletionConfirmationView(
                                    entry: confirmation.entry, rendersScrollableContent: false, onConfirm: {}))))
                }
            }
            let deletion = TaskDeletionModel.Confirmation(
                entry: PendingTaskDeletion(
                    command: .init(
                        command_id: "fixture-delete", device_id: "fixture-device",
                        expected_entity_version: completable.entity_version,
                        payload: .delete_task(
                            .init(
                                kind: .delete_task, task_id: completable.task.id,
                                project_id: completable.task.project_id, expected_sync_epoch: "fixture-epoch"))),
                    taskName: completable.task.display_names.task.text,
                    projectName: TaskDisplay.projectName(completable.task)),
                isFromLabelIntake: true)
            for scheme in [ColorScheme.light, .dark] {
                surfaces.append(
                    Surface(
                        name: "task-delete-confirmation-\(scheme)", width: 390, colorScheme: scheme,
                        view: AnyView(
                            TaskDeletionConfirmationView(
                                confirmation: deletion, rendersScrollableContent: false, onConfirm: {}))))
            }
            var completing = TaskFixtures.confirmedStopped(completable)
            completing.task.lifecycle = .completing
            completing.task.wip = completable.task.wip
            completing.task.cancellation?.value1.state = .requested
            completing.task.cancellation?.value1.acknowledgement = nil
            let completingCache = InMemoryCacheStore()
            try completingCache.save(
                .init(
                    cursors: .init(
                        syncEpoch: "fixture-epoch", lastFullSnapshotRevision: completing.as_of_revision,
                        highestObservedServerRevision: completing.as_of_revision), attentionItems: [],
                    tasks: [completing]))
            let completingCoordinator = SyncCoordinator(client: APIClientFactory.mock(), cache: completingCache)
            completingCoordinator.store.freshness = .fresh
            for scheme in [ColorScheme.light, .dark] {
                surfaces.append(
                    Surface(
                        name: "task-complete-completing-\(scheme)", width: 390, colorScheme: scheme,
                        view: AnyView(
                            VStack(alignment: .leading, spacing: 16) {
                                Text(completing.task.display_names.task.text).font(FreesideFont.title)
                                Text(TaskDisplay.projectName(completing.task)).font(FreesideFont.callout)
                                TaskActionsMenu(
                                    coordinator: completingCoordinator, taskID: completing.task.id,
                                    confirmation: .constant(nil), completion: .constant(nil), deletion: .constant(nil),
                                    lineChange: .constant(nil), rendersInteractiveControls: false)
                                TaskStopView(coordinator: completingCoordinator, taskID: completing.task.id)
                            }.padding(24).foregroundStyle(Color.ink).background(Color.ground))))
            }
            var deleting = completing
            deleting.task.lifecycle = .deleting
            let deletingCache = InMemoryCacheStore()
            try deletingCache.save(
                .init(
                    cursors: .init(
                        syncEpoch: "fixture-epoch", lastFullSnapshotRevision: deleting.as_of_revision,
                        highestObservedServerRevision: deleting.as_of_revision), attentionItems: [],
                    tasks: [deleting]))
            let deletingCoordinator = SyncCoordinator(client: APIClientFactory.mock(), cache: deletingCache)
            deletingCoordinator.store.freshness = .fresh
            let deletingRow = try #require(deletingCoordinator.unifiedList.rows.first?.taskSnapshot?.task)
            for scheme in [ColorScheme.light, .dark] {
                surfaces.append(
                    Surface(
                        name: "task-delete-deleting-\(scheme)", width: 390, colorScheme: scheme,
                        view: AnyView(
                            VStack(alignment: .leading, spacing: 16) {
                                TaskRowView(
                                    task: deletingRow, position: nil, time: .listed(deletingRow),
                                    now: RunFixtures.screenshotInstant,
                                    sectionRow: TaskDisplay.isActive(deletingRow)
                                        ? TaskDisplay.workingRow(deletingRow, position: nil, stage: nil)
                                        : TaskDisplay.finishedRow(deletingRow, position: nil))
                                TaskActionsMenu(
                                    coordinator: deletingCoordinator, taskID: deletingRow.id,
                                    confirmation: .constant(nil), completion: .constant(nil), deletion: .constant(nil),
                                    lineChange: .constant(nil), rendersInteractiveControls: false)
                                TaskStopView(coordinator: deletingCoordinator, taskID: deletingRow.id)
                            }.padding(24).foregroundStyle(Color.ink).background(Color.ground))))
            }
            return surfaces
        }

        private func rolePickerSurfaces() -> [Surface] {
            let catalog = UsageFixtures.defaultAgentCatalog()
            let policy = UsageFixtures.defaultRoutingPolicy()
            let pools = UsageFixtures.defaultUsagePools()
            let now = Date(timeIntervalSince1970: 1_786_502_400 + 3_000)
            let mac = UsageFixtures.readingCollectorID
            var chosen = RolePicker.draft(role: .implementer, chosen: nil, catalog: catalog)
            chosen.pick(.enrollment(mac), catalog: catalog)
            chosen.pick(.effort("max"), catalog: catalog)
            let lineup = RolePicker.draft(role: .implementer, chosen: nil, catalog: catalog)
            var dropped = catalog
            dropped.enrollments.removeAll { $0.enrollment_id == UsageFixtures.readingSecondEnrollmentID }
            var change = RolePicker.change(
                role: .specifier, current: UsageFixtures.agentSelection("claude-primary"), byName: nil,
                catalog: catalog)
            change.pick(.enrollment(UsageFixtures.unsupportedCollectorID), catalog: catalog)
            change.pick(.effort("medium"), catalog: catalog)
            let phone = CGFloat(390)
            let popover = RolePickerLayout.popoverWidth
            let cases: [(String, CGFloat, ColorScheme, RolePicker, AgentChoiceDisplay.Catalog)] = [
                ("role-picker-phone", phone, .light, chosen, catalog),
                ("role-picker-phone-dark", phone, .dark, chosen, catalog),
                ("role-picker-popover", popover, .light, chosen, catalog),
                ("role-picker-popover-dark", popover, .dark, chosen, catalog),
                ("role-picker-phone-default", phone, .light, lineup, catalog),
                ("role-picker-popover-dropped", popover, .light, chosen, dropped),
                ("role-picker-phone-change", phone, .light, change, catalog),
                ("role-picker-popover-change-dark", popover, .dark, change, catalog),
            ]
            return cases.map { name, width, scheme, picker, live in
                Surface(
                    name: name, width: width, colorScheme: scheme,
                    view: AnyView(
                        RolePickerView(
                            picker: picker, catalog: live, policy: policy, pools: pools, now: now,
                            onConfirm: { _ in }, onCancel: {}
                        ).content))
            }
        }

        private func attachmentStates() async -> AnyView {
            let digest = "sha256:attachment-state-fixture"
            let imageLoader = AttachmentLoader(
                client: APIClientFactory.mock(
                    server: MockServer(
                        attachments: [digest: AttentionFixtures.fixtureImagePNG])))
            let notImageLoader = AttachmentLoader(
                client: APIClientFactory.mock(
                    server: MockServer(
                        attachments: [digest: Data("fixture verification log\n".utf8)])))
            let unavailableLoader = AttachmentLoader(
                client: APIClientFactory.mock(server: MockServer(attachments: [:])))
            let fetchFailedLoader = AttachmentLoader(
                client: APIClientFactory.mock(server: MockServer(attachments: [:])))
            let tooLargeLoader = AttachmentLoader(
                client: APIClientFactory.mock(
                    server: MockServer(
                        attachments: [digest: Data(repeating: 0x41, count: 64)])),
                maxBytes: 16)
            let loadingLoader = AttachmentLoader(
                client: APIClientFactory.mock(
                    server: MockServer(
                        attachments: [digest: AttentionFixtures.fixtureImagePNG])))

            await imageLoader.load(digest)
            await notImageLoader.load(digest)
            await unavailableLoader.load(
                digest,
                reference: AttachmentReference(
                    mediaType: "image/png", sizeBytes: 256, availability: .bytesAbsent))
            await fetchFailedLoader.load(digest)
            await tooLargeLoader.load(digest)

            return AnyView(
                VStack(alignment: .leading, spacing: 18) {
                    DecisionDetailView.AttachmentRow(
                        label: "verify_log", digest: digest, attachments: loadingLoader,
                        loadsAttachments: false,
                        rendersInteractiveControls: false)
                    DecisionDetailView.AttachmentRow(
                        label: "verify_log", digest: digest, attachments: imageLoader,
                        loadsAttachments: false,
                        rendersInteractiveControls: false)
                    DecisionDetailView.AttachmentRow(
                        label: "verify_log", digest: digest, attachments: notImageLoader,
                        loadsAttachments: false,
                        rendersInteractiveControls: false)
                    DecisionDetailView.AttachmentRow(
                        label: "verify_log", digest: digest, attachments: unavailableLoader,
                        loadsAttachments: false,
                        rendersInteractiveControls: false)
                    DecisionDetailView.AttachmentRow(
                        label: "verify_log", digest: digest, attachments: fetchFailedLoader,
                        loadsAttachments: false,
                        rendersInteractiveControls: false)
                    DecisionDetailView.AttachmentRow(
                        label: "verify_log", digest: digest, attachments: tooLargeLoader,
                        loadsAttachments: false,
                        rendersInteractiveControls: false)
                }
                .padding(14)
                .freesideCard()
                .padding())
        }

        private func remediationHistoryTimeline() throws -> Components.Schemas.RunTimeline {
            var timeline = RunFixtures.refreshedHistoryTimeline()
            let original = try #require(timeline.review?.value1.rounds.first)
            let remediator = try #require(
                timeline.milestones.first { $0.invocation_id?.contains("remediation") == true })
            let remediatorID = try #require(remediator.invocation_id)
            var findings = original
            findings.outcome = .init(value1: .findings)
            findings.findings_count = 2
            findings.requested_at = remediator.recorded_at.addingTimeInterval(-600)
            findings.completed_at = remediator.recorded_at.addingTimeInterval(-300)
            findings.subject = .init(
                value1: .init(kind: .implementation, invocation_id: "inv-\(timeline.run_id)-2"))
            findings.remediation = .init(
                value1: .init(
                    invocation_id: remediatorID, finding_ids: ["finding-1", "finding-2"],
                    decided_at: remediator.recorded_at.addingTimeInterval(-60)))
            var reReview = original
            reReview.round = 2
            reReview.invocation_id = original.invocation_id + "-2"
            reReview.head_sha = String(repeating: "c", count: 40)
            reReview.subject = .init(
                value1: .init(kind: .remediation, invocation_id: remediatorID, remediates_round: 1))
            timeline.review = .init(value1: .init(rounds: [findings, reReview]))
            return timeline
        }

        private func makeConsequenceSurfaces(at dynamicTypeSize: DynamicTypeSize) async throws -> [Surface] {
            var surfaces: [Surface] = []
            func add(
                _ name: String, _ snapshot: Components.Schemas.AttentionItemSnapshot,
                proposalFacts: Components.Schemas.TaskProposalFactsSnapshot? = nil,
                effectProposalFacts: Components.Schemas.EffectProposalFactsSnapshot? = nil,
                model: DecisionModel? = nil, store: InboxStore? = nil,
                disclosures: Set<DecisionDisclosure> = [],
                variants: [(suffix: String, width: CGFloat, scheme: ColorScheme)]
            ) {
                let cardStore = store ?? InboxStore(client: APIClientFactory.mock(server: MockServer()))
                if store == nil { cardStore.replaceAll(with: [snapshot]) }
                for variant in variants {
                    surfaces.append(
                        Surface(
                            name: "decision-\(name)\(variant.suffix)", width: variant.width,
                            colorScheme: variant.scheme, nativeAppearance: true,
                            view: AnyView(
                                DecisionDetailView(
                                    store: cardStore, itemID: snapshot.item.id, expandedDisclosures: disclosures,
                                    loadsAttachments: false, showsValidationProgress: false, now: screenshotNow,
                                    model: model
                                )
                                .screenshotCard(
                                    snapshot.item, at: dynamicTypeSize, proposalFacts: proposalFacts,
                                    effectProposalFacts: effectProposalFacts,
                                    compactLayout: variant.width != canvasWidth))))
                }
            }
            let canvas = ("", canvasWidth, ColorScheme.light)
            let dark = ("-dark", canvasWidth, ColorScheme.dark)
            let phone = ("-phone", CGFloat(390), ColorScheme.light)
            let phoneDark = ("-phone-dark", CGFloat(390), ColorScheme.dark)
            let narrow = ("-narrow", CGFloat(320), ColorScheme.light)

            var titled = AttentionFixtures.fixture(type: .task_proposal)
            titled.item.id = "item-task_proposal-agent-title"
            titled.item.interruption_class = .planned_gate
            titled.item.display_names?.value1.task = .init(
                text: "Bound how long the delivery scheduler retries a receiver that keeps refusing", source: .agent)
            let titledDecision = await validatedDecision(titled)
            add(
                "task_proposal-agent_title", titled, proposalFacts: titledDecision.model.proposalFacts,
                model: titledDecision.model, store: titledDecision.store, variants: [dark, phone, phoneDark, narrow])

            let long = AttentionFixtures.followUpFilingEffectProposal()
            var longFacts = try #require(AttentionFixtures.effectProposalFacts(for: long))
            let paragraph = try #require(longFacts.follow_up_filing?.value1.body.text)
            longFacts.follow_up_filing?.value1.title.text =
                "Bound the delivery retry budget for receivers that answer 503 for the whole retry window"
            longFacts.follow_up_filing?.value1.body.text =
                Array(repeating: paragraph, count: 3).joined(separator: "\n\n")
                + "\n\nhttps://example.com/deliveries/with-a-path-that-has-no-place-to-break/0123456789abcdef0123456789"
            longFacts.follow_up_filing?.value1.labels = ["deferred-finding", "reliability", "delivery-scheduler"]
            add("effect_proposal-filing-long", long, effectProposalFacts: longFacts, variants: [canvas, narrow])

            let closedEffect = AttentionFixtures.supersededEffectProposal()
            add(
                "effect_proposal-superseded-request", closedEffect,
                effectProposalFacts: AttentionFixtures.effectProposalFacts(for: closedEffect),
                disclosures: [.originalRequest], variants: [canvas, phoneDark])

            var held = AttentionFixtures.fixture(type: .publish_blocked)
            held.item.id = "item-publish_blocked-held"
            held.item.reason = "publication waits for the repository's trust profile"
            held.item.publish_block = .init(
                value1: .init(hold_reason: .init(value1: .admission_policy_refused)))
            add("publish_blocked-held", held, variants: [canvas, phoneDark])

            var publishedRerun = AttentionFixtures.publishBlockedAfterPublication()
            publishedRerun.item.id = "item-publish_blocked-published-rerun"
            publishedRerun.item.publish_block = .init(
                value1: .init(trust_rule: .init(value1: .target_base_advanced)))
            publishedRerun.item.requested_decision = [
                .open_pr, .rerun_trust_evaluation, .inspect_trust_failure, .stop,
            ]
            let rerun = await validatedDecision(publishedRerun)
            add(
                "publish_blocked-published-rerun", publishedRerun, model: rerun.model, store: rerun.store,
                variants: [canvas, dark, phone, phoneDark, narrow])

            add("publish_blocked-expired", AttentionFixtures.expiredPublishBlocked(), variants: [phoneDark])

            let filing = AttentionFixtures.followUpFilingEffectProposal()
            let outage = MockServer(items: [filing])
            let outageStore = InboxStore(client: APIClientFactory.mock(server: outage))
            outageStore.replaceAll(with: [filing])
            let unconfirmed = DecisionModel(store: outageStore, itemID: filing.item.id)
            await unconfirmed.validate()
            await outage.setBeforeRespond { operation in
                if operation == "submitCommand" { throw URLError(.networkConnectionLost) }
            }
            await unconfirmed.submit(.approve)
            #expect(unconfirmed.canRetryLostResponse && !unconfirmed.actionsEnabled)
            let waiting = try #require(unconfirmed.snapshot)
            #expect(waiting.item.status == .open)
            add(
                "effect_proposal-unconfirmed_submission", waiting,
                effectProposalFacts: unconfirmed.effectProposalFacts, model: unconfirmed, store: outageStore,
                variants: [canvas, phoneDark])

            let refusing = MockServer(items: [filing], authMode: .enforcing)
            await refusing.seedPairingCode("483911")
            let grant = try await APIClientFactory.mock(server: refusing).pairDevice(
                body: .json(.init(pairing_code: "483911", display_name: "Example iPhone"))
            ).created.body.json
            guard case .active(let device) = grant.device.device else {
                Issue.record("expected an active device")
                return surfaces
            }
            let refusedStore = InboxStore(
                client: APIClientFactory.mock(server: refusing) { grant.device_token },
                device: DeviceIdentity(deviceID: device.id))
            await refusedStore.refresh()
            let refused = DecisionModel(store: refusedStore, itemID: filing.item.id)
            await refused.validate()
            #expect(refused.actionsEnabled)
            _ = try await refusedStore.client.revokeDevice(path: .init(device_id: device.id)).ok
            await refused.submit(.approve)
            #expect(refused.submissionError != nil && !refused.actionsEnabled && refused.appliedRecord == nil)
            add(
                "effect_proposal-permission_refused", filing, effectProposalFacts: refused.effectProposalFacts,
                model: refused, store: refusedStore, variants: [canvas, phoneDark])
            return surfaces
        }

        private func makeRecordedAcknowledgeSurfaces(
            at dynamicTypeSize: DynamicTypeSize
        ) async throws -> [Surface] {
            var stall = AttentionFixtures.fixture(type: .system_health)
            stall.item.requested_decision = [.acknowledge]
            stall.item.posture = .init(value1: .advisory)
            stall.item.health_diagnostic = .init(
                value1: .init(code: "invocation_stalled", impairs: .none))
            stall.item.codex_reenrollment_recovery_binding = nil
            stall.item.reason =
                "Invocation inv-7 has had no provider response for 5m0s. The writer is still running, "
                + "possibly a long tool command, and its hard budget is unchanged. This notice resolves "
                + "itself when provider responses resume or the writer stops."
            let server = MockServer(items: [stall])
            let store = InboxStore(client: APIClientFactory.mock(server: server))
            store.replaceAll(with: [stall])
            await preloadReferences(stall.item, into: store)

            var surfaces: [Surface] = []
            for (name, presses) in [("decision-stall-acknowledged", 1), ("decision-stall-acknowledged-twice", 2)] {
                let model = DecisionModel(store: store, itemID: stall.item.id)
                await model.validate()
                for _ in 0..<presses {
                    await model.submit(.acknowledge)
                }
                #expect(model.appliedRecordRepeat == presses)
                #expect(model.phase == .idle)
                let item = try #require(model.snapshot?.item)
                #expect(item.status == .open && item.requested_decision == [.acknowledge])
                let detail = DecisionDetailView(
                    store: store,
                    itemID: item.id,
                    loadsAttachments: false,
                    showsValidationProgress: false,
                    now: screenshotNow,
                    model: model)
                surfaces.append(
                    Surface(
                        name: name,
                        view: AnyView(detail.screenshotCard(item, at: dynamicTypeSize))))
                surfaces.append(
                    Surface(
                        name: "\(name)-phone",
                        width: 390,
                        view: AnyView(
                            detail.screenshotCard(item, at: dynamicTypeSize, compactLayout: true))))
            }
            return surfaces
        }

        private func makeUnavailableAttachmentSurface(
            at dynamicTypeSize: DynamicTypeSize
        ) async throws -> Surface {
            let server = MockServer()
            let client = APIClientFactory.mock(server: server)
            let health = AttentionFixtures.fixture(type: .system_health)
            let store = InboxStore(client: client)
            store.replaceAll(with: [health])
            let unheld = "sha256:img-system_health"
            await preloadReferences(health.item, into: store, withoutBytesFor: [unheld])
            #expect(store.attachments.phase(for: unheld) == .unavailable)
            let detail = DecisionDetailView(
                store: store,
                itemID: health.item.id,
                loadsAttachments: false,
                showsValidationProgress: false,
                now: screenshotNow)
            return Surface(
                name: "decision-system_health-unavailable",
                view: AnyView(detail.screenshotCard(health.item, at: dynamicTypeSize)))
        }

        private func makeImageAttachmentSurface(
            at dynamicTypeSize: DynamicTypeSize
        ) async throws -> Surface {
            let server = MockServer()
            let client = APIClientFactory.mock(server: server)
            let approval = AttentionFixtures.fixture(type: .spec_approval)
            let store = InboxStore(client: client)
            store.replaceAll(with: [approval])
            await store.attachments.load(
                "sha256:img-spec_approval",
                reference: AttachmentReference(
                    mediaType: "image/png",
                    sizeBytes: AttentionFixtures.fixtureImagePNG.count,
                    availability: .available))
            guard case .image = store.attachments.phase(for: "sha256:img-spec_approval") else {
                throw ScreenshotError.missingSeededImage
            }
            let detail = DecisionDetailView(
                store: store,
                itemID: approval.item.id,
                loadsAttachments: false,
                showsValidationProgress: false,
                now: screenshotNow)
            return Surface(
                name: "decision-spec_approval-image",
                view: AnyView(detail.screenshotCard(approval.item, at: dynamicTypeSize)))
        }

        private func graphicPresentations(
            for item: Components.Schemas.AttentionItem
        ) -> DecisionGraphicPresentations {
            switch item._type {
            case .ready_for_final_review:
                return .init(
                    changeSummary: .init(
                        text: "Adds shared card compositions and accessible graphic summaries."))
            case .execution_failure:
                return .init(
                    stageRail: DecisionStageRailPresentation.failure(
                        stages: ["Import", "Build", "Verify", "Publish"],
                        failedStageIndex: 1),
                    attemptTimings: .init(
                        title: "Attempt timings",
                        facts: [
                            .init(label: "Attempt 1", value: "1m 42s"),
                            .init(label: "Attempt 2", value: "1m 38s"),
                        ]),
                    prominentClaimIndex: item.agent_claims.firstIndex {
                        $0.label == "Likely cause (unverified)"
                    })
            case .review_dispute:
                return .init(
                    comparison: .init(
                        positions: [
                            .init(
                                title: "Reviewer",
                                text: "The reconstruction boundary needs a second guard."),
                            .init(
                                title: "Agent",
                                text: "The existing trusted gate makes that state unreachable."),
                        ],
                        verifiableFacts: [
                            .init(label: "Caller", value: "Store reconstruction"),
                            .init(label: "Current gate", value: "Approved recipe set"),
                        ]))
            case .spec_approval, .review_contradiction, .review_diminishing_returns, .review_configuration,
                .finding_adjudication, .agent_question, .publish_blocked,
                .task_proposal, .effect_proposal, .system_health, .blocked, .unknown:
                return .init()
            }
        }

        private func render(
            _ view: AnyView,
            at size: DynamicTypeSize,
            width: CGFloat,
            colorScheme: ColorScheme,
            contrast: LaunchInputs.Contrast? = nil,
            nativeAppearance: Bool = false,
            key: String = "supplemental"
        ) async throws -> CGImage {
            guard let timeZone = TimeZone(secondsFromGMT: 0) else {
                throw ScreenshotError.missingGMT
            }
            let root =
                view
                .environment(\.dynamicTypeSize, size)
                .environment(\.colorScheme, colorScheme)
                .environment(\.locale, Locale(identifier: "en_US_POSIX"))
                .environment(\.calendar, Calendar(identifier: .gregorian))
                .environment(\.timeZone, timeZone)
                .environment(\.pinnedNow, screenshotNow)
                .transformEnvironment(\.horizontalSizeClass) { if width <= 430 { $0 = .compact } }
                .frame(width: width, alignment: .topLeading)
                .fixedSize(horizontal: false, vertical: true)
                .background(Color.ground)
                .transformEnvironment(\.colorScheme) { if nativeAppearance { $0 = colorScheme } }
            return try await ScreenshotCapture.settled(key: key) {
                let tracing = ProcessInfo.processInfo.environment["FREESIDE_SCREENSHOT_TRACE"] == "1"
                if tracing {
                    print(
                        "SCREENSHOT_INPUT \(key) explicit=\(contrast?.rawValue ?? "none") fallback=\(LaunchInputs.accessibilityContrastOverride()?.rawValue ?? "host") hostIncreased=\(NSWorkspace.shared.accessibilityDisplayShouldIncreaseContrast)"
                    )
                }
                let renderer = ImageRenderer(content: root)
                renderer.proposedSize = ProposedViewSize(width: width, height: nil)
                renderer.scale = 1
                let started = UInt64(Date().timeIntervalSince1970 * 1_000_000_000)
                defer {
                    if tracing {
                        let ended = UInt64(Date().timeIntervalSince1970 * 1_000_000_000)
                        print("SCREENSHOT_CAPTURE \(key) \(started) \(ended)")
                    }
                }
                return try LaunchInputs.$screenshotIncreasedContrast.withValue(contrast.map { $0 == .increased }) {
                    if nativeAppearance {
                        var result: Result<CGImage, Error>?
                        NSAppearance(named: colorScheme == .dark ? .darkAqua : .aqua)?
                            .performAsCurrentDrawingAppearance {
                                result = Result { try ScreenshotCapture.bitmap(renderer) }
                            }
                        guard let result else { throw ScreenshotError.renderFailed }
                        return try result.get()
                    }
                    return try ScreenshotCapture.bitmap(renderer)
                }
            }
        }

        private func digest(_ image: CGImage) throws -> String {
            try ScreenshotCapture.digest(image)
        }

        private func loadManifest(
            families: [ScreenshotFamily] = ScreenshotFamily.all,
            overrides: [String: [String: String]],
            hosted: Bool? = nil
        ) throws -> [String: String] {
            try verifyBundleHasNoUnknownFamilyFiles()
            var decoded: [(family: ScreenshotFamily, digests: [String: String])] = []
            decoded.reserveCapacity(families.count)
            for family in families {
                let url = try digestFileURL(named: family.resourceName)
                let digests = try JSONDecoder().decode(
                    [String: String].self, from: Data(contentsOf: url))
                decoded.append((family: family, digests: digests))
            }
            let baseline = try ScreenshotFamily.mergeDecodedFiles(decoded)
            let applicable = (hosted ?? isHostedRunner) ? overrides[operatingSystemKey] ?? [:] : [:]
            guard !applicable.isEmpty else { return baseline }
            let familySet = Set(families)
            let scoped = try applicable.filter { key, _ in
                familySet.contains(try ScreenshotFamily.family(ofKey: key))
            }
            return baseline.merging(scoped) { _, override in
                override
            }
        }

        private func verifyBundleHasNoUnknownFamilyFiles() throws {
            let urls = Bundle.module.urls(forResourcesWithExtension: "json", subdirectory: nil) ?? []
            try ScreenshotFamily.validateResourceFileNames(urls.map(\.lastPathComponent))
        }

        private var isHostedRunner: Bool {
            ProcessInfo.processInfo.environment["GITHUB_ACTIONS"] == "true"
        }

        private func validateRecordingHost(hosted: Bool) throws {
            guard !hosted else { throw ScreenshotError.recordingRefusedOnHostedRunner }
        }

        private func loadOverrides() throws -> [String: [String: String]] {
            let overridesURL = try digestFileURL(named: "ScreenshotDigestOverrides")
            return try JSONDecoder().decode(
                [String: [String: String]].self,
                from: Data(contentsOf: overridesURL))
        }

        private func digestFileURL(named name: String) throws -> URL {
            guard let url = Bundle.module.url(forResource: name, withExtension: "json") else {
                throw ScreenshotError.missingDigestFile(name)
            }
            return url
        }

        private func validateRecordingOperatingSystem(
            _ key: String,
            baselineKey: String
        ) throws {
            guard key == baselineKey else {
                throw ScreenshotError.recordingRequiresBaselineOperatingSystem(
                    expected: baselineKey, actual: key)
            }
        }

        private var operatingSystemKey: String {
            let version = ProcessInfo.processInfo.operatingSystemVersion
            return "macOS-\(version.majorVersion).\(version.minorVersion)"
        }

        private static let dumpRunID =
            "\(Int(Date().timeIntervalSince1970))-\(ProcessInfo.processInfo.processIdentifier)"

        private static func dumpDirectory(
            environment: [String: String],
            temporaryDirectory: URL,
            runID: String
        ) -> URL {
            if let output = environment["FREESIDE_SCREENSHOT_OUTPUT"] {
                return URL(fileURLWithPath: output, isDirectory: true)
            }
            return
                temporaryDirectory
                .appendingPathComponent("freeside-screenshot-regressions", isDirectory: true)
                .appendingPathComponent(runID, isDirectory: true)
        }

        private func dump(_ image: CGImage, named name: String) throws -> URL {
            let directory = Self.dumpDirectory(
                environment: ProcessInfo.processInfo.environment,
                temporaryDirectory: FileManager.default.temporaryDirectory,
                runID: Self.dumpRunID)
            try FileManager.default.createDirectory(
                at: directory, withIntermediateDirectories: true)
            let url = directory.appendingPathComponent("\(name).png")
            let bitmap = NSBitmapImageRep(cgImage: image)
            guard let png = bitmap.representation(using: .png, properties: [:]) else {
                throw ScreenshotError.pngEncodingFailed
            }
            try png.write(to: url, options: .atomic)
            return url
        }
    }

    private enum ScreenshotError: Error, CustomStringConvertible {
        case diagnosticRecordingRefused
        case familyAndShardConflict
        case invalidDiagnosticSelection
        case invalidShardSelection(String)
        case missingActiveRun
        case missingActiveTimeline
        case missingReadyTimeline
        case missingDigestFile(String)
        case missingRetryTask
        case missingGMT
        case missingSeededImage
        case pngEncodingFailed
        case preferencesUnavailable
        case recordingRefusedOnHostedRunner
        case recordingRequiresBaselineOperatingSystem(expected: String, actual: String)
        case renderFailed
        case shardedRecordingRefused
        case staleOverrides([ScreenshotFamily.StaleOverride])

        var description: String {
            switch self {
            case .diagnosticRecordingRefused:
                return "Recording is refused during diagnostic screenshot probes."
            case .familyAndShardConflict:
                return "FREESIDE_SCREENSHOT_FAMILY cannot be combined with FREESIDE_SCREENSHOT_SHARD."
            case .invalidDiagnosticSelection:
                return "Invalid diagnostic screenshot selection."
            case .invalidShardSelection(let value):
                return "Invalid FREESIDE_SCREENSHOT_SHARD selection '\(value)'."
            case .missingActiveRun:
                return "Missing active run fixture."
            case .missingActiveTimeline:
                return "Missing active timeline fixture."
            case .missingReadyTimeline:
                return "Missing ready timeline fixture."
            case .missingDigestFile(let name):
                return "Missing screenshot digest resource '\(name).json'."
            case .missingRetryTask:
                return "Missing retry task fixture."
            case .missingGMT:
                return "GMT timezone unavailable."
            case .missingSeededImage:
                return "Missing seeded image fixture."
            case .pngEncodingFailed:
                return "Failed to encode screenshot PNG."
            case .preferencesUnavailable:
                return "Temporary screenshot preferences suite unavailable."
            case .recordingRefusedOnHostedRunner:
                return "Recording screenshot baselines is refused on hosted CI runners."
            case .recordingRequiresBaselineOperatingSystem(let expected, let actual):
                return "Recording screenshot baselines requires \(expected), got \(actual)."
            case .renderFailed:
                return "Failed to render screenshot surface."
            case .shardedRecordingRefused:
                return "Recording screenshot baselines cannot be combined with FREESIDE_SCREENSHOT_SHARD."
            case .staleOverrides(let stale):
                let summary = stale.map { "\($0.key) (\($0.operatingSystems.joined(separator: ", ")))" }
                    .joined(separator: ", ")
                return
                    "Recorded baselines changed keys with entries in ScreenshotDigestOverrides.json: \(summary). Refresh or remove those overrides from the CI job report after inspecting the screenshot-mismatches artifact (see app/README.md)."
            }
        }
    }
#endif
