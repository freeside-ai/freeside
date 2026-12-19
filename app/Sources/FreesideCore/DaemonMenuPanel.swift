#if os(macOS)
    import AppKit
    import SwiftUI

    public struct DaemonMenuPanel: View {
        public struct NeedsYouCount: Equatable, Sendable {
            public let rows: Int

            public init(rows: Int) {
                self.rows = rows
            }

            @MainActor
            public init?(coordinator: SyncCoordinator) {
                guard
                    let rows = UnifiedListView.needsYouCount(
                        in: coordinator.unifiedList, store: coordinator.store)
                else { return nil }
                self.rows = rows
            }
        }

        public struct SystemHealthCount: Equatable, Sendable {
            public let open: Int

            public init(open: Int) {
                self.open = open
            }

            @MainActor
            public init?(coordinator: SyncCoordinator) {
                guard let open = coordinator.openFindingCount else { return nil }
                self.open = open
            }
        }

        public struct StoppedNotice: Equatable, Sendable {
            let keyword: String
            let title: String
            let tone: Notice.Tone
            public let sentence: String
            public let actionTitle: String?
            public let itemID: String?

            public init(sentence: String, actionTitle: String?, itemID: String?) {
                self.keyword = "Stopped"
                self.title = "Unattended Work Stopped"
                self.tone = .wax
                self.sentence = sentence
                self.actionTitle = actionTitle
                self.itemID = itemID
            }
        }

        public struct Actions {
            public let openApp: () -> Void
            public let showNeedsYou: () -> Void
            public let showSystemHealth: () -> Void
            public let openStopItem: (String?) -> Void
            public let pairDevice: () -> Void
            public let start: () -> Void
            public let stop: () -> Void
            public let openApprovalSettings: () -> Void
            public let updateRelease: (ReleaseUpdateAction) -> Void
            public let quit: () -> Void

            public init(
                openApp: @escaping () -> Void,
                showNeedsYou: @escaping () -> Void,
                showSystemHealth: @escaping () -> Void,
                openStopItem: @escaping (String?) -> Void,
                pairDevice: @escaping () -> Void,
                start: @escaping () -> Void,
                stop: @escaping () -> Void,
                openApprovalSettings: @escaping () -> Void,
                updateRelease: @escaping (ReleaseUpdateAction) -> Void = { _ in },
                quit: @escaping () -> Void
            ) {
                self.openApp = openApp
                self.showNeedsYou = showNeedsYou
                self.showSystemHealth = showSystemHealth
                self.openStopItem = openStopItem
                self.pairDevice = pairDevice
                self.start = start
                self.stop = stop
                self.openApprovalSettings = openApprovalSettings
                self.updateRelease = updateRelease
                self.quit = quit
            }
        }

        enum Row: Hashable {
            case openApp
            case showNeedsYou
            case showSystemHealth
            case pairDevice
            case openApprovalSettings
            case stopAction
            case control
            case cancelStop
            case confirmStop
            case release(ReleaseUpdateAction)
            case quit
        }

        let state: DaemonMenuState
        let actionError: String?
        let needsYou: NeedsYouCount?
        let systemHealth: SystemHealthCount?
        let unattendedStopped: StoppedNotice?
        let release: ReleaseUpdateSummary?
        let actions: Actions
        private var screenshotHoveredRow: Row?
        private var screenshotKeyboardRow: Row?
        private var screenshotConfirmsStop = false

        @Environment(\.dismiss) private var dismiss
        @Environment(\.timeZone) private var timeZone
        @Environment(\.locale) private var locale
        @Environment(\.pinnedNow) private var pinnedNow
        @FocusState private var panelFocused: Bool
        @State private var keyboardRow: Row?
        @State private var hoveredRow: Row?
        @State private var confirmingStop = false

        public init(
            state: DaemonMenuState,
            actionError: String?,
            needsYou: NeedsYouCount?,
            systemHealth: SystemHealthCount? = nil,
            unattendedStopped: StoppedNotice? = nil,
            release: ReleaseUpdateSummary? = nil,
            actions: Actions
        ) {
            self.state = state
            self.actionError = actionError
            self.needsYou = needsYou
            self.systemHealth = systemHealth
            self.unattendedStopped = unattendedStopped
            self.release = release
            self.actions = actions
        }

        func screenshotHovering(_ row: Row) -> Self {
            var panel = self
            panel.screenshotHoveredRow = row
            return panel
        }

        func screenshotHighlighting(_ row: Row) -> Self {
            var panel = self
            panel.screenshotKeyboardRow = row
            return panel
        }

        func screenshotConfirmingStop() -> Self {
            var panel = self
            panel.screenshotConfirmsStop = true
            return panel
        }

        private var highlightedRow: Row? { keyboardRow ?? screenshotKeyboardRow }

        var confirmsStop: Bool { (confirmingStop || screenshotConfirmsStop) && control == .stop }

        private var highlightedReleaseAction: ReleaseUpdateAction? {
            if case .release(let action) = highlightedRow { action } else { nil }
        }

        public var body: some View {
            VStack(alignment: .leading, spacing: 2) {
                row(.openApp, "Open Freeside") { actions.openApp() }
                row(.showNeedsYou, "Show Needs You", enabled: needsYou != nil, trailing: needsYouTrailing) {
                    actions.showNeedsYou()
                }
                if let openFindings {
                    row(.showSystemHealth, "System Health", trailing: countTrailing(openFindings)) {
                        actions.showSystemHealth()
                    }
                }
                if offersPairDevice {
                    row(.pairDevice, "Pair a Device…", enabled: canPairDevice) { actions.pairDevice() }
                }
                divider
                stateBlock
                if state == .needsApproval {
                    row(.openApprovalSettings, "Open Login Items…") { actions.openApprovalSettings() }
                }
                if case .running(let health, let restartObserved) = state {
                    if let incompatibility = health.incompatibility {
                        incompatibilityCard(incompatibility)
                    }
                    if restartObserved {
                        HStack(spacing: 8) {
                            Text("↻")
                            Text("Restart observed")
                        }
                        .font(FreesideFont.readerContext)
                        .foregroundStyle(Color.inkDim)
                        .padding(.horizontal, 10)
                        .padding(.bottom, 8)
                        .accessibilityElement(children: .combine)
                    }
                }
                if let unattendedStopped {
                    panelNotice(
                        SettingsNotice(
                            tone: unattendedStopped.tone, title: unattendedStopped.title,
                            sentence: unattendedStopped.sentence,
                            action: stopAction(for: unattendedStopped), opensPlace: true),
                        isHighlighted: highlightedRow == .stopAction)
                }
                if let actionError {
                    panelNotice(
                        SettingsNotice(tone: .wax, title: "Daemon Action Failed", sentence: actionError))
                }
                if confirmsStop {
                    stopConfirmation
                } else if let control {
                    controlButton(control)
                }
                if let release {
                    divider
                    ReleaseUpdateSection(
                        summary: release, highlightedAction: highlightedReleaseAction, perform: actions.updateRelease)
                }
                divider
                row(.quit, "Quit Freeside", trailing: shortcutGloss("⌘Q")) { actions.quit() }
            }
            .textSelection(.enabled)
            .padding(6)
            .frame(width: 320)
            .background(RoundedRectangle(cornerRadius: 10).fill(Color.ground2))
            .overlay(RoundedRectangle(cornerRadius: 10).strokeBorder(Color.secondaryBorder, lineWidth: 1))
            .focusable(interactions: .edit)
            .focused($panelFocused)
            .focusEffectDisabled()
            .defaultFocus($panelFocused, true)
            .onAppear {
                keyboardRow = nil
                panelFocused = true
            }
            .onKeyPress(.downArrow) {
                moveFocus(by: 1)
                return .handled
            }
            .onKeyPress(.upArrow) {
                moveFocus(by: -1)
                return .handled
            }
            .onKeyPress(.return) { activateKeyboardRow() }
            .onKeyPress(.escape) {
                if confirmsStop {
                    cancelStop()
                } else {
                    dismiss()
                }
                return .handled
            }
        }

        private func row(
            _ id: Row,
            _ label: String,
            enabled: Bool = true,
            action: @escaping () -> Void
        ) -> some View {
            row(id, label, enabled: enabled, trailing: EmptyView(), action: action)
        }

        private func row(
            _ id: Row,
            _ label: String,
            enabled: Bool = true,
            trailing: some View,
            action: @escaping () -> Void
        ) -> some View {
            Button {
                perform(action)
            } label: {
                HStack(spacing: 8) {
                    Text(label)
                    Spacer(minLength: 8)
                    trailing
                }
            }
            .buttonStyle(PanelRowStyle(isHovered: isHovered(id), isHighlighted: highlightedRow == id))
            .disabled(!enabled)
            .onHover { hovering in
                if hovering {
                    hoveredRow = id
                } else if hoveredRow == id {
                    hoveredRow = nil
                }
            }
        }

        private func isHovered(_ id: Row) -> Bool {
            hoveredRow == id || screenshotHoveredRow == id
        }

        @ViewBuilder private var needsYouTrailing: some View {
            if let needsYou {
                countTrailing(needsYou.rows)
            }
        }

        var openFindings: Int? {
            guard let open = systemHealth?.open, open > 0 else { return nil }
            return open
        }

        var offersPairDevice: Bool { state != .unsupervised }

        var canPairDevice: Bool {
            if case .running = state { true } else { false }
        }

        private func countTrailing(_ count: Int) -> some View {
            Text("\(count)")
                .font(FreesideFont.trailingSummary)
                .foregroundStyle(Color.inkDim)
        }

        private func shortcutGloss(_ keys: String) -> some View {
            Text(keys)
                .font(FreesideFont.trailingSummary)
                .foregroundStyle(Color.inkDim)
                .accessibilityElement(children: .ignore)
                .accessibilityAddTraits(.isStaticText)
                .accessibilityLabel("Command Q")
        }

        private var divider: some View {
            Rectangle()
                .fill(Color.rule)
                .frame(height: 1)
                .padding(.horizontal, 4)
                .padding(.vertical, 6)
                .accessibilityHidden(true)
        }

        private func perform(_ action: () -> Void) {
            action()
            dismiss()
        }

        private var stateBlock: some View {
            VStack(alignment: .leading, spacing: 3) {
                HStack(alignment: .firstTextBaseline, spacing: 8) {
                    Text("Daemon")
                        .font(FreesideFont.readerHeading)
                        .foregroundStyle(Color.inkDim)
                    DaemonStateWord(state: state)
                }
                .accessibilityElement(children: .ignore)
                .accessibilityLabel(stateAccessibilityLabel)
                if let secondary = stateSecondaryLine {
                    secondary
                        .fixedSize(horizontal: false, vertical: true)
                        .accessibilityHidden(true)
                }
            }
            .padding(.horizontal, 10)
            .padding(.top, 4)
            .padding(.bottom, 8)
        }

        private var stateSecondaryLine: Text? {
            if case .running(let health, _) = state {
                return Text(
                    "v\(health.version) · started "
                        + FreesideFormat.shortTime(
                            health.startedAt, now: pinnedNow ?? Date(), locale: locale, timeZone: timeZone)
                )
                .font(FreesideFont.readerContext)
                .foregroundStyle(Color.inkDim)
            }
            return state.explanation.map {
                Text($0)
                    .font(FreesideFont.readerContext)
                    .foregroundStyle(Color.inkDim)
            }
        }

        private var stateAccessibilityLabel: String {
            switch state {
            case .checking:
                "Checking daemon"
            case .running(let health, _):
                "Daemon running, version \(health.version), from "
                    + health.startedAt.formatted(date: .abbreviated, time: .shortened)
            case .stopped:
                "Daemon stopped. Actions in the app are disabled until it starts."
            case .needsApproval:
                "Approval needed. Allow Freeside in Login Items to start the daemon."
            case .unavailable:
                "LaunchAgent unavailable"
            case .unreachable:
                "Daemon unreachable. launchd is keeping the service enabled, but health is not answering."
            case .unsupervised:
                "No supervised daemon. This ephemeral app doesn't start or stop a daemon."
            }
        }

        private func incompatibilityCard(_ incompatibility: DaemonIncompatibility) -> some View {
            panelNotice(
                SettingsNotice(
                    tone: .accent, title: "Update Needed",
                    sentence: CompatibilityWords(incompatibility: incompatibility, platform: .mac).notice))
        }

        func stopAction(for notice: StoppedNotice) -> Notice.Action? {
            guard let title = notice.actionTitle else { return nil }
            return .init(label: title, isHighlighted: highlightedRow == .stopAction) {
                perform { actions.openStopItem(notice.itemID) }
            }
        }

        private func panelNotice(
            _ notice: SettingsNotice, isHighlighted: Bool = false
        ) -> some View {
            notice
                .readerFocusRing(isHighlighted)
                .padding(.horizontal, 4)
                .padding(.bottom, 8)
        }

        private var control: DaemonMenuState.LifecycleControl? { state.lifecycleControl }

        private func controlButton(_ control: DaemonMenuState.LifecycleControl) -> some View {
            let label: String
            let tone: FreesideActionButtonStyle.Tone
            let action: () -> Void
            switch control {
            case .start:
                label = "Start Daemon"
                tone = .primary
                action = actions.start
            case .stop:
                label = DaemonStopConfirmation.request
                tone = .secondary
                action = requestStop
            }
            return panelButton(label, tone: tone, row: .control, action: action)
                .padding(.horizontal, 10)
                .padding(.top, 2)
                .padding(.bottom, 8)
        }

        private var stopConfirmation: some View {
            VStack(alignment: .leading, spacing: 10) {
                VStack(alignment: .leading, spacing: 2) {
                    Text(DaemonStopConfirmation.title)
                        .font(FreesideFont.readerHeading)
                        .foregroundStyle(Color.ink)
                        .accessibilityAddTraits(.isHeader)
                    Text(DaemonStopConfirmation.message)
                        .font(FreesideFont.readerContext)
                        .foregroundStyle(Color.inkDim)
                        .fixedSize(horizontal: false, vertical: true)
                }
                ViewThatFits(in: .horizontal) {
                    HStack(spacing: 8) { stopConfirmationButtons }
                    VStack(alignment: .leading, spacing: 8) { stopConfirmationButtons }
                }
            }
            .padding(.horizontal, 14)
            .padding(.vertical, 11)
            .frame(maxWidth: .infinity, alignment: .leading)
            .background(Color.ground, in: RoundedRectangle(cornerRadius: ReaderScale.blockRadius))
            .padding(.horizontal, 4)
            .padding(.bottom, 8)
            .accessibilityElement(children: .contain)
        }

        @ViewBuilder private var stopConfirmationButtons: some View {
            panelButton("Cancel", tone: .secondary, row: .cancelStop, action: cancelStop)
            panelButton(
                DaemonStopConfirmation.confirm, tone: .destructive, row: .confirmStop, action: confirmStop)
        }

        private func panelButton(
            _ label: String, tone: FreesideActionButtonStyle.Tone, row: Row, action: @escaping () -> Void
        ) -> some View {
            Button(label, action: action)
                .buttonStyle(FreesideActionButtonStyle(tone: tone, compact: true, expands: false))
                .overlay(
                    RoundedRectangle(cornerRadius: 8)
                        .strokeBorder(highlightedRow == row ? Color.accentBorder : .clear, lineWidth: 1)
                        .padding(-2)
                )
        }

        private func requestStop() {
            confirmingStop = true
            if keyboardRow == .control {
                keyboardRow = .cancelStop
            }
        }

        private func cancelStop() {
            confirmingStop = false
            if keyboardRow == .cancelStop || keyboardRow == .confirmStop {
                keyboardRow = .control
            }
        }

        private func confirmStop() {
            confirmingStop = false
            if keyboardRow == .cancelStop || keyboardRow == .confirmStop {
                keyboardRow = nil
            }
            actions.stop()
        }

        var keyboardOrder: [Row] {
            var order: [Row] = [.openApp]
            if needsYou != nil {
                order.append(.showNeedsYou)
            }
            if openFindings != nil {
                order.append(.showSystemHealth)
            }
            if canPairDevice {
                order.append(.pairDevice)
            }
            if state == .needsApproval {
                order.append(.openApprovalSettings)
            }
            if unattendedStopped?.actionTitle != nil {
                order.append(.stopAction)
            }
            if confirmsStop {
                order += [.cancelStop, .confirmStop]
            } else if control != nil {
                order.append(.control)
            }
            if let release {
                order.append(contentsOf: release.controls.map { .release($0.action) })
            }
            order.append(.quit)
            return order
        }

        private func moveFocus(by offset: Int) {
            let order = keyboardOrder
            guard let keyboardRow, let index = order.firstIndex(of: keyboardRow) else {
                self.keyboardRow = offset > 0 ? order.first : order.last
                return
            }
            let next = index + offset
            guard order.indices.contains(next) else { return }
            self.keyboardRow = order[next]
        }

        private func activateKeyboardRow() -> KeyPress.Result {
            guard let keyboardRow else { return .ignored }
            switch keyboardRow {
            case .openApp:
                perform(actions.openApp)
            case .showNeedsYou:
                perform(actions.showNeedsYou)
            case .showSystemHealth:
                perform(actions.showSystemHealth)
            case .pairDevice:
                perform(actions.pairDevice)
            case .openApprovalSettings:
                perform(actions.openApprovalSettings)
            case .stopAction:
                guard let unattendedStopped else { return .ignored }
                perform { actions.openStopItem(unattendedStopped.itemID) }
            case .control:
                switch control {
                case .start: actions.start()
                case .stop: requestStop()
                case nil: return .ignored
                }
            case .cancelStop:
                guard confirmsStop else { return .ignored }
                cancelStop()
            case .confirmStop:
                guard confirmsStop else { return .ignored }
                confirmStop()
            case .release(let action):
                guard keyboardOrder.contains(keyboardRow) else { return .ignored }
                actions.updateRelease(action)
            case .quit:
                perform(actions.quit)
            }
            return .handled
        }
    }

    struct DaemonStateWord: View {
        let state: DaemonMenuState

        var body: some View {
            Text(state.word)
                .font(FreesideFont.readerHeading)
                .foregroundStyle(state.wordColor)
        }
    }

    enum DaemonStopConfirmation {
        static let title = "Stop the Daemon?"
        static let message =
            "New work and sync pause until the daemon starts again. To close only this app and leave the daemon running, quit Freeside instead."
        static let confirm = "Stop Daemon"
        static let request = "Stop Daemon…"
    }

    private struct PanelRowStyle: ButtonStyle {
        let isHovered: Bool
        let isHighlighted: Bool
        @Environment(\.isEnabled) private var isEnabled

        func makeBody(configuration: Configuration) -> some View {
            configuration.label
                .font(FreesideFont.factLabel)
                .foregroundStyle(isEnabled ? Color.ink : Color.inkFaint)
                .padding(.horizontal, 10)
                .padding(.vertical, 4)
                .frame(maxWidth: .infinity, minHeight: 26, alignment: .leading)
                .background(RoundedRectangle(cornerRadius: 6).fill(fill(isPressed: configuration.isPressed)))
                .overlay(
                    RoundedRectangle(cornerRadius: 6)
                        .strokeBorder(isHighlighted ? Color.accentBorder : .clear, lineWidth: 1)
                )
                .contentShape(RoundedRectangle(cornerRadius: 6))
        }

        private func fill(isPressed: Bool) -> Color {
            guard isEnabled else { return .clear }
            if isPressed { return .accentWashSoft }
            return isHovered ? .hover : .clear
        }
    }

    extension DaemonMenuState {
        var word: String {
            switch self {
            case .checking: "Checking…"
            case .running: "Running"
            case .stopped: "Stopped"
            case .needsApproval: "Approval Needed"
            case .unavailable: "LaunchAgent Unavailable"
            case .unreachable: "Unreachable"
            case .unsupervised: "No Supervised Daemon"
            }
        }

        var wordColor: Color {
            switch self {
            case .checking, .unsupervised: .inkDim
            case .running: .waterText
            case .stopped, .needsApproval: .accentText
            case .unavailable, .unreachable: .waxText
            }
        }

        var explanation: String? {
            switch self {
            case .stopped: "Actions in the app are disabled until it starts."
            case .needsApproval: "Allow Freeside in Login Items to start the daemon."
            case .unreachable: "launchd is keeping the service enabled, but health is not answering."
            case .unsupervised: "This ephemeral app doesn't start or stop a daemon."
            case .running, .checking, .unavailable: nil
            }
        }

        enum LifecycleControl {
            case start
            case stop
        }

        var lifecycleControl: LifecycleControl? {
            switch self {
            case .running, .unreachable, .needsApproval: .stop
            case .stopped, .unavailable: .start
            case .checking, .unsupervised: nil
            }
        }

        public var menuBadgeColor: NSColor? {
            switch self {
            case .checking, .unsupervised:
                nil
            case .running(let health, _):
                health.incompatibility == nil ? nil : NSColor(hex: FreesidePalette.accentText.day)
            case .stopped, .needsApproval:
                NSColor(hex: FreesidePalette.accentText.day)
            case .unavailable, .unreachable:
                NSColor(hex: FreesidePalette.waxText.day)
            }
        }

        public func menuBadgeColor(unattendedStopped: Bool) -> NSColor? {
            menuBadgeColor
                ?? (unattendedStopped ? NSColor(hex: FreesidePalette.waxText.day) : nil)
        }

        public func accessibilityDescription(unattendedStopped: Bool) -> String {
            unattendedStopped
                ? "\(accessibilityDescription), unattended operation stopped"
                : accessibilityDescription
        }

        public var accessibilityDescription: String {
            switch self {
            case .checking:
                "checking daemon"
            case .stopped:
                "daemon stopped"
            case .needsApproval:
                "approval needed"
            case .unavailable:
                "LaunchAgent unavailable"
            case .unreachable:
                "daemon unreachable"
            case .unsupervised:
                "no supervised daemon"
            case .running(let health, _):
                health.incompatibility == nil ? "daemon running" : "daemon running, update needed"
            }
        }
    }
#endif
