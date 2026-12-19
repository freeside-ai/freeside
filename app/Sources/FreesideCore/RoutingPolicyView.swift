import FreesideAPI
import SwiftUI

struct RoutingPolicyView: View {
    @Environment(\.locale) private var locale
    @Environment(\.timeZone) private var timeZone
    @Environment(\.pinnedNow) private var pinnedNow
    let model: RoutingPolicyModel
    let deviceNames: [String: String]
    var client: SettingsClient = .current
    var rendersInteractiveControls = true

    var body: some View {
        VStack(alignment: .leading, spacing: SettingsPaneInsets.sectionSpacing(client)) {
            SettingsPaneHead(
                title: "Agents",
                line:
                    "A new task goes to the role's agent whose weekly usage resets soonest; the order decides when no reset is known."
            )
            routing
        }
        .sheet(isPresented: editing) {
            ScrollView { RoutingPolicyEditor(model: model) }
                #if os(macOS)
                    .frame(width: 480, height: 560)
                #endif
                .background(Color.ground)
        }
    }

    private var editing: Binding<Bool> {
        Binding(get: { model.draft != nil }, set: { if !$0 { model.cancelEditing() } })
    }

    private enum RoutingRow: Hashable {
        case popup(RoutingPopup)
        case setBy
        case drainFirst
    }

    private var routingRows: [RoutingRow] {
        RoutingPopup.allCases.map(RoutingRow.popup) + (model.policy == nil ? [] : [.setBy]) + [.drainFirst]
    }

    private var routing: some View {
        SettingsSection(keyword: "Routing") {
            VStack(alignment: .leading, spacing: 8) {
                RoutingPolicyNotices(model: model)
            }
            SettingsGroup(routingRows) { row in
                routingRow(row)
            }
            ViewThatFits(in: .horizontal) {
                HStack(alignment: .firstTextBaseline, spacing: 16) {
                    routingNote
                    Spacer(minLength: 0)
                    editOrderButton
                }
                VStack(alignment: .leading, spacing: 8) {
                    routingNote
                    editOrderButton
                }
            }
            .padding(.top, 4)
        }
    }

    @ViewBuilder private var routingNote: some View {
        if let line = model.unavailableReason ?? model.choiceBlocker
            ?? (model.policy == nil ? "No routing policy recorded." : nil)
        {
            Text(line)
                .font(FreesideFont.readerContext)
                .foregroundStyle(Color.inkDim)
                .fixedSize(horizontal: false, vertical: true)
        }
    }

    private var editOrderButton: some View {
        Button("Edit Order…") { model.beginEditing() }
            .buttonStyle(FreesideActionButtonStyle(tone: .secondary, compact: true, expands: false))
            .disabled(!model.canEdit)
    }

    @ViewBuilder private func routingRow(_ row: RoutingRow) -> some View {
        switch row {
        case .popup(let popup):
            let shared = model.sharedOrder(popup)
            let text = popupText(popup, shared: shared)
            SettingsRow(label: popup.title, line: popupLine(popup, shared: shared), warning: missingEntries(popup)) {
                popupControl(text: text, accessibilityLabel: popup == .writer ? "Writer agents" : "Reviewer agent") {
                    ForEach(model.catalog?.enrollments ?? [], id: \.enrollment_id) { enrollment in
                        Button(enrollment.enrollment_id) {
                            Task { await model.choose(enrollment.enrollment_id, for: popup) }
                        }
                    }
                    Divider()
                    Button("Change order…") { model.beginEditing() }
                }
            }
        case .setBy:
            if let policy = model.policy {
                SettingsRow(
                    label: "Set by",
                    line: Self.setBy(policy, deviceNames: deviceNames) + " · "
                        + FreesideFormat.shortTime(
                            policy.set_at, now: pinnedNow ?? .now, locale: locale, timeZone: timeZone)
                ) {
                    Text("Revision \(policy.revision)")
                        .font(FreesideFont.trailingSummary)
                        .foregroundStyle(Color.inkDim)
                }
                .exactInstant(policy.set_at)
            }
        case .drainFirst:
            let account = model.policy?.drain_first_account
            let stale =
                account.map { account in
                    model.catalog != nil && !model.drainFirstPools.contains { $0.pool.id == account }
                } ?? false
            SettingsRow(
                label: "Drain first", line: account.flatMap(model.usagePool).map(Self.poolDetail),
                warning: stale ? Self.staleAccount : nil
            ) {
                popupControl(text: account ?? "None", accessibilityLabel: "Drain-first account") {
                    Button("None") { Task { await model.chooseDrainFirst(nil) } }
                    ForEach(model.drainFirstPools, id: \.pool.id) { offered in
                        Button(offered.pool.id) { Task { await model.chooseDrainFirst(offered.pool.id) } }
                    }
                }
            }
        }
    }

    @ViewBuilder private func popupControl(
        text: String, accessibilityLabel: String, @ViewBuilder entries: () -> some View
    ) -> some View {
        let label = SettingsPopupLabel(text: text)
        Group {
            if rendersInteractiveControls {
                Menu {
                    entries()
                } label: {
                    label
                }
                .menuStyle(.button)
                .buttonStyle(.plain)
                .menuIndicator(.hidden)
                .accessibilityLabel(accessibilityLabel)
                .accessibilityValue(text)
            } else {
                label
            }
        }
        .disabled(!model.canEdit)
        .layoutPriority(client == .mac ? 1 : 0)
    }

    private func popupText(_ popup: RoutingPopup, shared: [String]?) -> String {
        guard let shared else { return "Differs by role" }
        guard shared.isEmpty else { return Self.orderText(shared) }
        return Self.lineupText(model.sharedLineupSelection(popup))
    }

    private func popupLine(_ popup: RoutingPopup, shared: [String]?) -> String? {
        switch popup {
        case .writer:
            guard shared == nil else { return "Specifies, implements and remediates." }
            return popup.roles.map { role in
                let order = model.storedOrder(for: role)
                let text = order.isEmpty ? Self.lineupText(model.lineupSelection(for: role)) : Self.orderText(order)
                return "\(Self.roleName(role)) · \(text)"
            }
            .joined(separator: "\n")
        case .reviewer:
            return nil
        }
    }

    private func missingEntries(_ popup: RoutingPopup) -> String? {
        guard let catalog = model.catalog else { return nil }
        let held = Set(catalog.enrollments.map(\.enrollment_id))
        let roles = popup.roles.compactMap { role in model.policy?.roles.first { $0.role == role } }
        func unique(_ entries: [String]) -> [String] {
            var seen = Set<String>()
            return entries.filter { seen.insert($0).inserted }
        }
        let enrollments = unique(roles.flatMap { $0.enrollments ?? [] }.filter { !held.contains($0) })
        let agents = unique(roles.flatMap { $0.agents ?? [] })
        let lines =
            (enrollments.isEmpty ? [] : ["\(enrollments.joined(separator: ", ")) \(Self.notHeld)"])
            + (agents.isEmpty ? [] : ["\(Self.ordersNothing): \(agents.joined(separator: ", "))"])
        return lines.isEmpty ? nil : lines.joined(separator: "\n")
    }

    static let staleAccount = "No ordered enrollment is on this account."
    static let notHeld = "not an enrollment the daemon holds"
    static let ordersNothing = "Agent names order nothing; choose enrollments"

    static func poolDetail(_ pool: Components.Schemas.UsagePoolUsage) -> String {
        [pool.provider, pool.plan].compactMap(\.self).joined(separator: " · ")
    }

    static func orderText(_ entries: [String]) -> String {
        entries.joined(separator: ", then ")
    }

    static func roleName(_ role: RoutingPolicyDraft.Role) -> String {
        role.rawValue.prefix(1).uppercased() + role.rawValue.dropFirst()
    }

    static func lineupText(_ selection: Components.Schemas.TaskLineSelection?) -> String {
        selection.map { "Lineup: \(AgentChoiceDisplay.selectionLabel($0))" } ?? "Lineup"
    }

    static func setBy(_ policy: Components.Schemas.RoutingPolicy, deviceNames: [String: String]) -> String {
        switch policy.source {
        case .client_routing_set:
            let id = policy.set_by.hasPrefix("device:") ? String(policy.set_by.dropFirst(7)) : policy.set_by
            return deviceNames[id] ?? policy.set_by
        case .cli_routing_set:
            return "\(policy.set_by) on the daemon host"
        case .unknown:
            return policy.set_by
        }
    }

    static func policyLine(_ policy: Components.Schemas.RoutingPolicy) -> String {
        let roles = policy.roles.map {
            "\(roleName($0.role)): \(($0.enrollments ?? $0.agents ?? []).joined(separator: ", "))"
        }
        let drainFirst = policy.drain_first_account.map { ["Drain first: \($0)"] } ?? []
        return (["Revision \(policy.revision)"] + roles + drainFirst).joined(separator: " · ")
    }
}

struct RoutingPolicyNotices: View {
    let model: RoutingPolicyModel

    var body: some View {
        if let failure = model.failure {
            VStack(alignment: .leading, spacing: 8) {
                SettingsNotice(tone: .wax, title: "Change Failed", sentence: failure.message)
                if let current = failure.currentPolicy {
                    Text(RoutingPolicyView.policyLine(current))
                        .font(FreesideFont.monoValue)
                        .foregroundStyle(Color.inkDim)
                        .fixedSize(horizontal: false, vertical: true)
                        .accessibilityElement(children: .ignore)
                        .accessibilityAddTraits(.isStaticText)
                        .accessibilityLabel("The daemon holds \(RoutingPolicyView.policyLine(current))")
                }
            }
        }
        if let pending = model.pending {
            if pending.receipt == nil {
                SettingsNotice(
                    tone: .accent, title: "Change Unconfirmed",
                    sentence: model.sending
                        ? "Sending the change…"
                        : "The daemon hasn't answered. Retry sends the same change to recover its result.",
                    action: .init(
                        label: "Retry", accessibilityLabel: "Retry sending the routing change",
                        isEnabled: !model.sending
                    ) { Task { await model.retry() } })
            } else {
                SettingsNotice(
                    tone: .neutral, title: "Change Accepted", sentence: "Waiting for sync to show the change.")
            }
        } else if let confirmed = model.confirmed {
            SettingsNotice(
                tone: .neutral, title: "Change Recorded",
                sentence: confirmed.recorded
                    ? "Revision \(confirmed.policy.revision) is the policy now."
                    : "Revision \(confirmed.policy.revision) already held this policy."
            )
        }
    }
}

struct RoutingPolicyEditor: View {
    let model: RoutingPolicyModel
    @Environment(\.dynamicTypeSize) private var dynamicTypeSize

    var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            ReaderSheetHeader(title: "Change Agent Order")
            VStack(alignment: .leading, spacing: 20) {
                RoutingPolicyNotices(model: model)
                if let draft = model.draft {
                    editor(draft)
                }
            }
            .padding(.horizontal, ReaderSheetScale.inset)
            .padding(.bottom, 20)
        }
        .frame(maxWidth: .infinity, alignment: .leading)
        .readerTreatment()
    }

    @ViewBuilder private func editor(_ draft: RoutingPolicyDraft) -> some View {
        card(title: "Drain First") {
            ChoiceList(
                accessibilityLabel: "Drain-first account",
                options: drainFirstOptions(current: draft.drainFirstAccount),
                selection: Binding(
                    get: { model.draft?.drainFirstAccount },
                    set: { model.draft?.drainFirstAccount = $0 }))
        }
        ForEach(AgentChoiceDisplay.roleOrder, id: \.self) { role in
            card(title: RoutingPolicyView.roleName(role)) {
                let enrollments = draft.enrollments(for: role)
                if enrollments.isEmpty {
                    lineupLine(role)
                } else {
                    orderedEnrollments(enrollments, role: role)
                }
                if let catalog = model.catalog {
                    let offered = draft.offered(for: role, catalog: catalog)
                    if !offered.isEmpty {
                        WrappingHStack(horizontalSpacing: 6, verticalSpacing: 6) {
                            ForEach(offered, id: \.self) { enrollment in
                                Button("+ \(enrollment)") { model.draft?.add(enrollment, to: role) }
                                    .buttonStyle(FreesideActionButtonStyle(tone: .tertiary))
                                    .accessibilityLabel("Add \(enrollment) to \(RoutingPolicyView.roleName(role))")
                            }
                        }
                    }
                }
            }
        }
        if let blocker = model.saveBlocker {
            Text(blocker)
                .font(FreesideFont.readerContext)
                .foregroundStyle(Color.inkDim)
                .fixedSize(horizontal: false, vertical: true)
        }
        HStack(spacing: 8) {
            Spacer(minLength: 0)
            Button("Cancel") { model.cancelEditing() }
                .buttonStyle(FreesideActionButtonStyle(tone: .secondary))
                .keyboardShortcut(.cancelAction)
            Button("Save") { Task { await model.save() } }
                .buttonStyle(FreesideActionButtonStyle(tone: .primary))
                .disabled(model.saveBlocker != nil || model.sending)
        }
    }

    @ViewBuilder private func orderedEnrollments(_ enrollments: [String], role: RoutingPolicyDraft.Role) -> some View {
        let rows = { (stacked: Bool) in
            VStack(alignment: .leading, spacing: 8) {
                ForEach(Array(enrollments.enumerated()), id: \.element) { index, enrollment in
                    editableEnrollment(
                        enrollment, role: role, index: index, count: enrollments.count, stacked: stacked)
                }
            }
        }
        if dynamicTypeSize.isAccessibilitySize {
            rows(true)
        } else {
            ViewThatFits(in: .horizontal) {
                rows(false)
                rows(true)
            }
        }
    }

    @ViewBuilder private func editableEnrollment(
        _ enrollment: String, role: RoutingPolicyDraft.Role, index: Int, count: Int, stacked: Bool
    ) -> some View {
        let roleName = RoutingPolicyView.roleName(role)
        let held = model.catalog?.enrollments.contains { $0.enrollment_id == enrollment } ?? false
        let name = orderedEnrollment(index: index, name: enrollment, held: held)
        let controls = HStack(spacing: 6) {
            iconButton("↑", label: "Move \(enrollment) up in \(roleName)", enabled: index > 0) {
                model.draft?.move(enrollment, in: role, by: -1)
            }
            iconButton("↓", label: "Move \(enrollment) down in \(roleName)", enabled: index < count - 1) {
                model.draft?.move(enrollment, in: role, by: 1)
            }
            iconButton("✕", label: "Remove \(enrollment) from \(roleName)", enabled: true) {
                model.draft?.remove(enrollment, from: role)
            }
        }
        if stacked {
            VStack(alignment: .leading, spacing: 4) {
                name.frame(maxWidth: .infinity, alignment: .leading)
                controls
            }
        } else {
            HStack(spacing: 6) {
                name
                Spacer(minLength: 0)
                controls
            }
        }
    }

    private func iconButton(
        _ glyph: String, label: String, enabled: Bool, action: @escaping () -> Void
    ) -> some View {
        Button(action: action) {
            Text(glyph)
                .font(FreesideFont.readerAction)
                .foregroundStyle(enabled ? Color.ink : Color.inkFaint)
                .frame(minWidth: iconHitSize, minHeight: iconHitSize)
                .contentShape(Rectangle())
        }
        .buttonStyle(.plain)
        .freesideFocusRing(cornerRadius: 4)
        .disabled(!enabled)
        .accessibilityLabel(label)
        .help(label)
    }

    private var iconHitSize: CGFloat { dynamicTypeSize.isAccessibilitySize ? 44 : 28 }

    private func drainFirstOptions(current: String?) -> [ChoiceList<String?>.Option] {
        let pools = model.drainFirstPools
        var options: [ChoiceList<String?>.Option] = [
            .init(value: nil, label: "None", consequence: "Reset order alone decides.", register: .item)
        ]
        options += pools.map { offered in
            .init(
                value: offered.pool.id, label: offered.pool.id,
                consequence:
                    "\(RoutingPolicyView.poolDetail(offered.pool))\nEnrollments: \(offered.enrollments.joined(separator: ", "))",
                register: .item)
        }
        if let current, !pools.contains(where: { $0.pool.id == current }) {
            options.append(
                .init(value: current, label: current, consequence: RoutingPolicyView.staleAccount, register: .item))
        }
        return options
    }

    private func card(title: String, @ViewBuilder content: () -> some View) -> some View {
        VStack(alignment: .leading, spacing: 8) {
            SettingsSectionTitle(text: title)
            content()
        }
        .frame(maxWidth: .infinity, alignment: .leading)
    }

    private func orderedEnrollment(index: Int, name: String, held: Bool) -> some View {
        HStack(alignment: .firstTextBaseline, spacing: 8) {
            Text("\(index + 1).")
                .font(FreesideFont.monoValue)
                .foregroundStyle(Color.inkDim)
            Text(name)
                .font(FreesideFont.monoValue)
                .foregroundStyle(Color.ink)
            if !held {
                Text(RoutingPolicyView.notHeld)
                    .font(FreesideFont.readerContext)
                    .foregroundStyle(Color.waxText)
            }
        }
        .accessibilityElement(children: .combine)
    }

    private func lineupLine(_ role: RoutingPolicyDraft.Role) -> some View {
        Text(RoutingPolicyView.lineupText(model.lineupSelection(for: role)))
            .font(FreesideFont.monoValue)
            .foregroundStyle(Color.inkDim)
    }
}
