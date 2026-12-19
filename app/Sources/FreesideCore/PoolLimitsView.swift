import FreesideAPI
import FreesideModel
import SwiftUI

extension EnvironmentValues {
    @Entry var poolNavigation: NavigationModel? = nil
}

struct PoolLimitsLink: View {
    @Environment(\.poolNavigation) private var navigation
    let pool: String

    var body: some View {
        Button {
            navigation?.openPoolLimits(pool)
        } label: {
            FreesideLink(title: "Edit Pool Limits", face: FreesideFont.noticeAction)
        }
        .buttonStyle(.plain)
        .accessibilityHint("Opens limits for \(pool) in Agents settings.")
    }
}

struct PoolLimitsView: View {
    let model: AccountUsageModel
    let target: String?
    let rendersInteractiveControls: Bool
    var initialDraft = PoolLimitDraft()
    @State private var editingPool: String?

    var body: some View {
        SettingsSection(keyword: "Pool Limits") {
            Text(
                "Launches include executions and reviews. Each inference site has its own allowance for concurrent judgment calls."
            )
            .font(FreesideFont.readerContext)
            .foregroundStyle(Color.inkDim)
            .fixedSize(horizontal: false, vertical: true)
            .padding(.bottom, 6)
            if let target, !model.pools.contains(where: { $0.pool.id == target }) {
                note("Pool \(target) is unavailable.").id(target)
            } else if model.pools.isEmpty {
                note("No usage pools recorded.")
            }
            if let failure = model.failure {
                SettingsNotice(tone: .wax, title: "Change Failed", sentence: failure)
            }
            SettingsGroup(elements: model.pools, id: \.pool.id) { snapshot in
                PoolLimitSummaryRow(
                    model: model, pool: snapshot.pool, selected: snapshot.pool.id == target,
                    edit: { editingPool = snapshot.pool.id }
                )
                .id(snapshot.pool.id)
            }
        }
        .sheet(isPresented: editing) {
            if let editingPool {
                editor(editingPool)
            }
        }
    }

    private var editing: Binding<Bool> {
        Binding(get: { editingPool != nil }, set: { if !$0 { editingPool = nil } })
    }

    private func note(_ text: String) -> some View {
        Text(text)
            .font(FreesideFont.readerContext)
            .foregroundStyle(Color.inkDim)
    }

    private func editor(_ poolID: String) -> some View {
        ScrollView {
            PoolLimitEditor(
                model: model, poolID: poolID, rendersInteractiveControls: rendersInteractiveControls,
                draft: initialDraft, close: { editingPool = nil })
        }
        #if os(macOS)
            .frame(width: 460)
            .frame(minHeight: 420)
        #endif
        .background(Color.ground)
    }
}

enum PoolLimitText {
    static func current(_ pool: Components.Schemas.UsagePoolUsage) -> String {
        "\(launches(pool.max_parallel_executions)) · \(calls(pool.max_calls_per_site))"
    }

    static func launches(_ limit: Int) -> String {
        let label = LaunchLimit.label(limit)
        return Int(label) == nil ? "\(label) launches" : limit == 1 ? "1 launch" : "\(label) launches"
    }

    static func calls(_ count: Int) -> String {
        count == 1 ? "1 call per site" : "\(count) calls per site"
    }

    static func requested(_ payload: Components.Schemas.SetPoolLimitPayload) -> String {
        [payload.max_parallel_executions.map(launches), payload.max_calls_per_site.map(calls)]
            .compactMap(\.self).joined(separator: " · ")
    }

    @MainActor static func status(_ model: AccountUsageModel) -> (title: String, tone: Notice.Tone, sentence: String) {
        if model.sending { return ("Saving", .neutral, "Sending the change…") }
        if model.pending?.receipt == nil {
            return (
                "Change Unconfirmed", .accent,
                "The daemon hasn't answered. Retry sends the same change to recover its result."
            )
        }
        return ("Change Accepted", .neutral, "Waiting for sync to show the change.")
    }

    static let invalid =
        "Enter a positive whole number or leave the field blank. To clear the launch cap, select Set to Unlimited."
}

@MainActor
extension AccountUsageModel {
    func pendingLimits(for pool: String) -> Components.Schemas.SetPoolLimitPayload? {
        guard case .set_pool_limit(let payload) = pending?.command.payload, payload.pool == pool else { return nil }
        return payload
    }
}

struct PoolLimitSummaryRow: View {
    let model: AccountUsageModel
    let pool: Components.Schemas.UsagePoolUsage
    let selected: Bool
    let edit: () -> Void
    @Environment(\.dynamicTypeSize) private var dynamicTypeSize

    var body: some View {
        VStack(alignment: .leading, spacing: 8) {
            let layout =
                dynamicTypeSize.isAccessibilitySize
                ? AnyLayout(VStackLayout(alignment: .leading, spacing: 8))
                : AnyLayout(HStackLayout(alignment: .firstTextBaseline, spacing: 16))
            layout {
                VStack(alignment: .leading, spacing: 3) {
                    Text(pool.id)
                        .font(FreesideFont.monoValue)
                        .foregroundStyle(Color.ink)
                        .textSelection(.enabled)
                    Text(identities)
                        .font(FreesideFont.readerContext)
                        .foregroundStyle(Color.inkDim)
                    Text(PoolLimitText.current(pool))
                        .font(FreesideFont.readerBody)
                        .foregroundStyle(Color.ink)
                }
                .fixedSize(horizontal: false, vertical: true)
                .frame(maxWidth: .infinity, alignment: .leading)
                Button("Edit Limits", action: edit)
                    .buttonStyle(FreesideActionButtonStyle(tone: .secondary, compact: true, expands: false))
                    .accessibilityLabel("Edit limits for \(pool.id)")
            }
            if let pending = model.pendingLimits(for: pool.id) {
                PoolLimitPendingNotice(model: model, requested: pending)
            }
        }
        .modifier(ReaderRowSurface(isSelected: selected))
        .padding(.horizontal, -ReaderRowSurface.padding.width)
        .accessibilityAddTraits(selected ? .isSelected : [])
    }

    private var identities: String {
        pool.provider + " · "
            + (pool.auth_identity_ids.isEmpty ? "No identities" : pool.auth_identity_ids.joined(separator: ", "))
    }
}

struct PoolLimitPendingNotice: View {
    let model: AccountUsageModel
    let requested: Components.Schemas.SetPoolLimitPayload

    var body: some View {
        let status = PoolLimitText.status(model)
        SettingsNotice(
            tone: status.tone, title: status.title,
            sentence: "Requested: \(PoolLimitText.requested(requested)). \(status.sentence)",
            action: !model.sending && model.pending?.receipt == nil
                ? .init(label: "Retry", accessibilityLabel: "Retry sending the pool limit change") {
                    Task { await model.retry() }
                } : nil)
    }
}

struct PoolLimitEditor: View {
    let model: AccountUsageModel
    let poolID: String
    let rendersInteractiveControls: Bool
    @State var draft = PoolLimitDraft()
    var close: () -> Void = {}
    @Environment(\.dynamicTypeSize) private var dynamicTypeSize

    private var pending: Components.Schemas.SetPoolLimitPayload? { model.pendingLimits(for: poolID) }

    private var isInvalid: Bool { draft != PoolLimitDraft() && draft.payload(for: poolID) == nil }

    var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            ReaderSheetHeader(title: "Edit Pool Limits", context: poolID)
            VStack(alignment: .leading, spacing: ReaderScale.groupGap + 4) {
                if let pool = model.pools.first(where: { $0.pool.id == poolID })?.pool {
                    form(pool)
                } else {
                    note("This pool isn't available. You can close the editor or wait for the next sync.")
                    HStack(spacing: 8) {
                        Spacer(minLength: 0)
                        Button("Close", action: close)
                            .buttonStyle(FreesideActionButtonStyle(tone: .secondary, expands: false))
                            .keyboardShortcut(.cancelAction)
                    }
                }
            }
            .padding(.horizontal, ReaderSheetScale.inset)
            .padding(.bottom, 20)
        }
        .readerTreatment()
        .onChange(of: model.settled) { _, result in
            if case .set_pool_limit(let record) = result?.record, record.pool == poolID {
                draft = PoolLimitDraft()
                close()
            }
        }
    }

    @ViewBuilder private func form(_ pool: Components.Schemas.UsagePoolUsage) -> some View {
        if let failure = model.failure {
            SettingsNotice(tone: .wax, title: "Change Failed", sentence: failure)
        }
        SettingsGroup(["launches", "calls"]) { row in
            if row == "launches" {
                SettingsRow(
                    label: "Parallel launches",
                    line: "Current: \(PoolLimitText.launches(pool.max_parallel_executions))"
                ) {
                    VStack(alignment: .trailing, spacing: 8) {
                        unlimitedToggle
                        if !draft.unlimited {
                            field("Parallel launches", text: $draft.launches)
                        }
                    }
                }
            } else {
                SettingsRow(
                    label: "Judgment calls per site",
                    line: "Current: \(PoolLimitText.calls(pool.max_calls_per_site))"
                ) {
                    field("Judgment calls per site", text: $draft.calls)
                }
            }
        }
        Group {
            if pending == nil, isInvalid {
                Text(PoolLimitText.invalid).foregroundStyle(Color.waxText)
            } else {
                Text("A blank field keeps its current value.").foregroundStyle(Color.inkDim)
            }
        }
        .font(FreesideFont.readerContext)
        .fixedSize(horizontal: false, vertical: true)
        if let pending {
            PoolLimitPendingNotice(model: model, requested: pending)
        } else if let reason = model.unavailableReason {
            note(reason)
        } else if model.pending != nil || model.sending {
            note("Another usage command is pending.")
        }
        HStack(spacing: 8) {
            Spacer(minLength: 0)
            Button(pending == nil ? "Cancel" : "Close", action: close)
                .buttonStyle(FreesideActionButtonStyle(tone: .secondary, expands: false))
                .keyboardShortcut(.cancelAction)
            Button("Save Limits") {
                guard let payload = draft.payload(for: poolID) else { return }
                Task { await model.setLimits(payload) }
            }
            .buttonStyle(FreesideActionButtonStyle(tone: .primary, expands: false))
            .disabled(!model.canSend || draft.payload(for: poolID) == nil)
        }
    }

    private func note(_ text: String) -> some View {
        Text(text)
            .font(FreesideFont.readerContext)
            .foregroundStyle(Color.inkDim)
            .fixedSize(horizontal: false, vertical: true)
    }

    @ViewBuilder private var unlimitedToggle: some View {
        if rendersInteractiveControls {
            Toggle("Set to Unlimited", isOn: $draft.unlimited)
                .font(FreesideFont.readerContext)
                .disabled(pending != nil)
        } else {
            HStack(spacing: 8) {
                Text("Set to Unlimited").font(FreesideFont.readerContext).foregroundStyle(Color.ink)
                SettingsToggleStandIn(isOn: draft.unlimited)
            }
        }
    }

    private func field(_ label: String, text: Binding<String>) -> some View {
        Group {
            if rendersInteractiveControls {
                TextField("Keep current limit", text: text)
                    .accessibilityLabel(label)
                    .textFieldStyle(.plain)
                    .disabled(pending != nil)
                    #if os(iOS)
                        .keyboardType(.numberPad)
                    #endif
            } else {
                Text(text.wrappedValue.isEmpty ? "Keep current limit" : text.wrappedValue)
                    .foregroundStyle(text.wrappedValue.isEmpty ? Color.inkFaint : Color.ink)
            }
        }
        .font(FreesideFont.monoValue)
        .frame(minWidth: 150, maxWidth: dynamicTypeSize.isAccessibilitySize ? .infinity : 150, alignment: .leading)
        .padding(.horizontal, 8)
        .padding(.vertical, 6)
        .background(Color.ground2, in: RoundedRectangle(cornerRadius: 6))
        .overlay(
            RoundedRectangle(cornerRadius: 6)
                .strokeBorder(isInvalid && pending == nil ? Color.waxText : Color.secondaryBorder, lineWidth: 1))
    }
}
