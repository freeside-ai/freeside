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

    var body: some View {
        SettingsSection(keyword: "Pool Limits") {
            Text(
                "Launches include executions and reviews. Each inference site has its own allowance for concurrent judgment calls."
            )
            .foregroundStyle(Color.inkDim)
            if let target, !model.pools.contains(where: { $0.pool.id == target }) {
                Text("Pool \(target) is unavailable.").id(target)
            } else if model.pools.isEmpty {
                Text("No usage pools recorded.")
            }
            if let failure = model.failure {
                Notice(tone: .wax, keyword: "Failed", sentence: failure)
            }
            ForEach(model.pools, id: \.pool.id) { snapshot in
                PoolLimitRow(
                    model: model, pool: snapshot.pool, selected: snapshot.pool.id == target,
                    rendersInteractiveControls: rendersInteractiveControls, draft: initialDraft
                )
                .id(snapshot.pool.id)
            }
        }
        .font(FreesideFont.cardBody)
        .fixedSize(horizontal: false, vertical: true)
    }
}

struct PoolLimitRow: View {
    let model: AccountUsageModel
    let pool: Components.Schemas.UsagePoolUsage
    let selected: Bool
    let rendersInteractiveControls: Bool
    @State var draft = PoolLimitDraft()

    private var pending: Components.Schemas.SetPoolLimitPayload? {
        guard case .set_pool_limit(let payload) = model.pending?.command.payload, payload.pool == pool.id else {
            return nil
        }
        return payload
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 10) {
            if selected { KeywordLabel(text: "Selected Pool") }
            Text(pool.id).font(FreesideFont.mono(.body)).textSelection(.enabled)
            Text(
                pool.provider + " · "
                    + (pool.auth_identity_ids.isEmpty
                        ? "No identities" : pool.auth_identity_ids.joined(separator: ", "))
            )
            .foregroundStyle(Color.inkDim)
            VStack(alignment: .leading, spacing: 4) {
                Text("Parallel launches · Current: \(LaunchLimit.label(pool.max_parallel_executions))")
                if rendersInteractiveControls {
                    Toggle("Set to Unlimited", isOn: $draft.unlimited)
                        .disabled(pending != nil)
                } else {
                    Label("Set to Unlimited", systemImage: draft.unlimited ? "checkmark.square.fill" : "square")
                }
                if !draft.unlimited {
                    field("Parallel launches", text: $draft.launches)
                }
            }
            VStack(alignment: .leading, spacing: 4) {
                Text("Judgment calls per site · Current: \(String(pool.max_calls_per_site))")
                field("Judgment calls per site", text: $draft.calls)
            }
            if let pending {
                Text(model.sending ? "Saving…" : model.pending?.receipt == nil ? "Unconfirmed" : "Waiting for sync…")
                if let launches = pending.max_parallel_executions {
                    Text("Requested launches: \(LaunchLimit.label(launches))")
                }
                if let calls = pending.max_calls_per_site { Text("Requested calls per site: \(calls)") }
                if !model.sending, model.pending?.receipt == nil {
                    Button("Retry") { Task { await model.retry() } }
                }
            } else {
                if draft != PoolLimitDraft(), draft.payload(for: pool.id) == nil {
                    Text(
                        "Enter a positive whole number or leave the field blank. To clear the launch cap, select Set to Unlimited."
                    )
                }
                Button("Save Limits") {
                    guard let payload = draft.payload(for: pool.id) else { return }
                    Task { await model.setLimits(payload) }
                }
                .disabled(!model.canSend || draft.payload(for: pool.id) == nil)
                if let reason = model.unavailableReason {
                    Text(reason).foregroundStyle(Color.inkDim)
                } else if model.pending != nil || model.sending {
                    Text("Another usage command is pending.").foregroundStyle(Color.inkDim)
                }
            }
        }
        .onChange(of: model.settled) { _, result in
            if case .set_pool_limit(let record) = result?.record, record.pool == pool.id {
                draft = PoolLimitDraft()
            }
        }
        .padding(14)
        .frame(maxWidth: .infinity, alignment: .leading)
        .overlay(RoundedRectangle(cornerRadius: 8).stroke(selected ? Color.accentText : Color.itemBorder))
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
                    .foregroundStyle(text.wrappedValue.isEmpty ? Color.inkDim : Color.ink)
            }
        }
        .frame(maxWidth: .infinity, alignment: .leading)
        .padding(8)
        .overlay(RoundedRectangle(cornerRadius: 5).stroke(Color.itemBorder))
    }
}
