import Foundation
import FreesideAPI

public struct LaunchInputs {
    public enum Contrast: String {
        case standard
        case increased
    }

    public enum Composer: String, CaseIterable, Sendable {
        case discuss
        case requestChanges = "request_changes"
        case returnToAgent = "return_to_agent"
        case answerAndRetry = "answer_and_retry"
        case answerWithoutRetry = "answer_without_retry"

        public var action: Components.Schemas.Action {
            switch self {
            case .discuss: .discuss
            case .requestChanges: .request_changes
            case .returnToAgent: .return_to_agent
            case .answerAndRetry: .answer_and_retry
            case .answerWithoutRetry: .answer_without_retry
            }
        }
    }

    package let colorSchemeRaw: String?

    public let contrast: Contrast?

    package let dynamicTypeSizeRaw: String?

    public let selection: NavigationModel.Destination?

    public let projectID: String?
    public let detailsExpanded: Bool

    public let devicesPresented: Bool
    public let routingPresented: Bool
    public let usagePresented: Bool
    public let systemHealthPresented: Bool

    public let composer: Composer?

    public init(
        colorSchemeRaw: String?, contrastRaw: String? = nil, selectionRaw: String?,
        projectIDRaw: String? = nil, detailsExpanded: Bool = false,
        dynamicTypeSizeRaw: String? = nil, devicesPresented: Bool = false,
        routingPresented: Bool = false, usagePresented: Bool = false,
        systemHealthPresented: Bool = false, composerRaw: String? = nil
    ) {
        self.colorSchemeRaw = colorSchemeRaw
        contrast = Contrast(rawValue: contrastRaw ?? "")
        self.dynamicTypeSizeRaw = dynamicTypeSizeRaw
        selection = Self.resolveSelection(selectionRaw)
        if selectionRaw != nil, selection == nil {
            FileHandle.standardError.write(
                Data("FreesideSelect ignored: unknown id \(selectionRaw ?? "")\n".utf8))
        }
        projectID = projectIDRaw
        self.detailsExpanded = detailsExpanded
        self.devicesPresented = devicesPresented
        self.routingPresented = routingPresented
        self.usagePresented = usagePresented
        self.systemHealthPresented = systemHealthPresented
        switch Self.resolveComposer(composerRaw, selection: selection) {
        case .resolved(let resolved):
            composer = resolved
        case .ignored(let reason):
            composer = nil
            FileHandle.standardError.write(
                Data("FreesideComposer ignored: \(reason)\n".utf8))
        }
    }

    private static func resolveSelection(_ raw: String?) -> NavigationModel.Destination? {
        guard let raw else { return nil }
        if AttentionFixtures.defaultInboxItemIDs().contains(raw) {
            return .attentionItem(raw)
        }
        if TaskFixtures.defaultTaskIDs().contains(raw) {
            return .task(raw)
        }
        return RunFixtures.defaultRuns().first { $0.run.id == raw }.map {
            .run(taskID: $0.run.task_id, runID: $0.run.id)
        }
    }

    private enum ComposerResolution {
        case resolved(Composer?)
        case ignored(reason: String)
    }

    private static func resolveComposer(
        _ raw: String?, selection: NavigationModel.Destination?
    ) -> ComposerResolution {
        guard let raw else { return .resolved(nil) }
        guard let composer = Composer(rawValue: raw) else {
            return .ignored(reason: "\(raw) names no composer")
        }
        guard case .attentionItem(let selection)? = selection else {
            return .ignored(reason: "\(raw) needs an inbox item from FreesideSelect")
        }
        let item = AttentionFixtures.defaultInbox().first { $0.item.id == selection }?.item
        guard item?.requested_decision.contains(composer.action) == true else {
            return .ignored(reason: "\(selection) does not offer \(raw)")
        }
        return .resolved(composer)
    }

    public static func standard() -> LaunchInputs {
        let defaults = UserDefaults.standard
        return LaunchInputs(
            colorSchemeRaw: defaults.string(forKey: "FreesideColorScheme"),
            contrastRaw: accessibilityContrastOverride(defaults: defaults)?.rawValue,
            selectionRaw: defaults.string(forKey: "FreesideSelect"),
            projectIDRaw: defaults.string(forKey: "FreesideProject"),
            detailsExpanded: defaults.bool(forKey: "FreesideDetailsExpanded"),
            dynamicTypeSizeRaw: defaults.string(forKey: "FreesideDynamicType"),
            devicesPresented: defaults.bool(forKey: "FreesideDevices"),
            routingPresented: defaults.bool(forKey: "FreesideRouting"),
            usagePresented: defaults.bool(forKey: "FreesideUsage"),
            systemHealthPresented: defaults.bool(forKey: "FreesideSystemHealth"),
            composerRaw: defaults.string(forKey: "FreesideComposer"))
    }

    @TaskLocal static var screenshotIncreasedContrast: Bool?

    package static func accessibilityContrastOverride(defaults: UserDefaults = .standard) -> Contrast? {
        if let increased = screenshotIncreasedContrast {
            return increased ? .increased : .standard
        }
        return Contrast(rawValue: defaults.string(forKey: "FreesideContrast") ?? "")
    }
}
