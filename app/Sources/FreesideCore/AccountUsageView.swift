import FreesideAPI
import SwiftUI

struct UsagePage: View {
    let model: AccountUsageModel
    var client: SettingsClient = .current
    var openSlotWaiters: (String) -> Void = { _ in }

    var body: some View {
        AccountUsageView(model: model, client: client, openSlotWaiters: openSlotWaiters)
            .padding(SettingsPaneInsets.grammar(client))
            .frame(maxWidth: .infinity, alignment: .topLeading)
            #if os(iOS)
                .navigationTitle("Usage")
            #endif
    }
}

struct AccountUsageView: View {
    @Environment(\.locale) private var locale
    @Environment(\.timeZone) private var timeZone
    @Environment(\.pinnedNow) private var pinnedNow
    let model: AccountUsageModel
    let client: SettingsClient
    var openSlotWaiters: (String) -> Void = { _ in }
    @State private var openCollectors: Set<String> = []

    var body: some View {
        VStack(alignment: .leading, spacing: SettingsPaneInsets.sectionSpacing(client)) {
            SettingsPaneHead(
                title: "Usage",
                line:
                    "Each window shows its last measurement. A reset alone doesn’t confirm more allowance."
            )
            TimelineView(.periodic(from: .now, by: 60)) { context in
                let now = pinnedNow ?? context.date
                VStack(alignment: .leading, spacing: 16) {
                    notices
                    if let reason = model.unavailableReason {
                        dimLine(reason)
                    }
                    if model.pools.isEmpty {
                        dimLine("The daemon declares no usage pools.")
                    }
                    ForEach(Self.providerGroups(model.pools), id: \.provider) { group in
                        providerGroup(group.provider, pools: group.pools, now: now)
                    }
                }
            }
        }
    }

    @ViewBuilder private var notices: some View {
        if let failure = model.generalFailure {
            Notice(tone: .wax, keyword: "Failed", sentence: failure)
                .accessibilityElement(children: .combine)
        }
        if let pending = model.pending {
            if pending.receipt == nil {
                let notice: (keyword: String, sentence: String) =
                    if model.failure != nil {
                        (
                            "Still saved",
                            "This device still has \(Self.describe(pending)) pending. Retry sends the same command."
                        )
                    } else if model.sending {
                        ("Sending", "Sending \(Self.describe(pending)) to the daemon…")
                    } else {
                        (
                            "Unconfirmed",
                            "The daemon hasn't answered \(Self.describe(pending)). Retry sends the same command to recover its result."
                        )
                    }
                Notice(
                    tone: .accent, keyword: notice.keyword, sentence: notice.sentence,
                    action: .init(
                        label: "Retry", accessibilityLabel: "Retry sending \(Self.describe(pending))",
                        isEnabled: !model.sending
                    ) { Task { await model.retry() } })
            } else {
                Notice(
                    tone: .neutral, keyword: "Accepted",
                    sentence: "The daemon accepted \(Self.describe(pending)). Waiting for sync to show it."
                )
                .accessibilityElement(children: .combine)
            }
        } else if let settled = model.settled {
            switch settled.record {
            case .reassign_collector(let record):
                Notice(
                    tone: .neutral, keyword: "Recorded",
                    sentence: "\(record.collector) collects for \(record.pool) now."
                )
                .accessibilityElement(children: .combine)
            default:
                EmptyView()
            }
        }
    }

    static func providerGroups(
        _ pools: [Components.Schemas.UsagePoolSnapshot]
    ) -> [(provider: String, pools: [Components.Schemas.UsagePoolUsage])] {
        var groups: [(provider: String, pools: [Components.Schemas.UsagePoolUsage])] = []
        for pool in pools.map(\.pool) {
            if let index = groups.firstIndex(where: { $0.provider == pool.provider }) {
                groups[index].pools.append(pool)
            } else {
                groups.append((pool.provider, [pool]))
            }
        }
        return groups
    }

    private func providerGroup(
        _ provider: String, pools: [Components.Schemas.UsagePoolUsage], now: Date
    ) -> some View {
        VStack(alignment: .leading, spacing: FreesideLadder.current.moduleGap) {
            KeywordLabel(text: provider)
                .accessibilityAddTraits(.isHeader)
            VStack(alignment: .leading, spacing: 10) {
                ForEach(pools, id: \.id) { pool in
                    poolCard(pool, now: now)
                }
            }
        }
    }

    private func poolCard(_ pool: Components.Schemas.UsagePoolUsage, now: Date) -> some View {
        let windows = UsageDisplay.windows(pool)
        let slotWaiters = UsageDisplay.slotWaitersLine(count: model.slotWaiters(on: pool.id))
        return VStack(alignment: .leading, spacing: 0) {
            band(pool, now: now)
            VStack(alignment: .leading, spacing: 14) {
                if let feedback = model.feedback(for: pool) {
                    dimLine(feedback)
                }
                if let guidance = UsageDisplay.guidance(pool) {
                    dimLine(guidance)
                }
                ForEach(windows, id: \.self) { window in
                    let capacity = UsageDisplay.capacity(window: window, in: pool, now: now)
                    let reading = pool.windows.first { $0.window == window }
                    let stale = reading.map { UsageDisplay.isStale($0, now: now) } ?? false
                    let exhausted = UsageDisplay.isExhausted(
                        window: window, marks: pool.recorded_exhausted_marks, now: now)
                    CapacityBlock(
                        capacity: capacity,
                        observation: reading.map {
                            let label = UsageDisplay.measurementLabel($0, stale: stale, exhausted: exhausted)
                            return ("\(label) \(time($0.observed_at, now: now))", $0.observed_at)
                        },
                        historical: stale && !exhausted,
                        resetLine: capacity.resetsAt.map {
                            $0 <= now
                                ? "Reset time passed · \(time($0, now: now))"
                                : UsageDisplay.resetLine(to: $0, now: now, locale: locale, timeZone: timeZone)
                        })
                }
                if let slotWaiters {
                    slotWaitersRow(slotWaiters, pool: pool.id)
                }
                foot(pool, now: now)
            }
            .padding(.top, 14)
            .padding(.horizontal, 18)
            .padding(.bottom, 16)
        }
        .frame(maxWidth: .infinity, alignment: .leading)
        .clipShape(RoundedRectangle(cornerRadius: 8))
        .overlay(RoundedRectangle(cornerRadius: 8).strokeBorder(Color.itemBorder, lineWidth: 1))
    }

    private func band(_ pool: Components.Schemas.UsagePoolUsage, now: Date) -> some View {
        let line = UsageDisplay.attemptLine(pool, now: now, locale: locale, timeZone: timeZone)
        return ViewThatFits(in: .horizontal) {
            HStack(alignment: .firstTextBaseline, spacing: 12) {
                poolIdentity(pool)
                Spacer(minLength: 0)
                attemptText(line)
            }
            VStack(alignment: .leading, spacing: 3) {
                poolIdentity(pool)
                attemptText(line)
            }
        }
        .frame(maxWidth: .infinity, alignment: .leading)
        .padding(.top, 9)
        .padding(.horizontal, 18)
        .padding(.bottom, 10)
        .background(Color.ground3)
        .overlay(alignment: .bottom) { Color.rule.frame(height: 1) }
        .accessibilityElement(children: .combine)
    }

    private func poolIdentity(_ pool: Components.Schemas.UsagePoolUsage) -> some View {
        HStack(alignment: .firstTextBaseline, spacing: 8) {
            Text(pool.id)
                .font(FreesideFont.statement)
                .foregroundStyle(Color.ink)
            if let plan = pool.plan {
                Text(plan)
                    .font(FreesideFont.trailingSummary)
                    .foregroundStyle(Color.inkDim)
            }
        }
    }

    @ViewBuilder private func attemptText(_ line: UsageDisplay.AttemptLine) -> some View {
        let text = Text(line.text)
            .font(FreesideFont.attachmentFact)
            .foregroundStyle(line.isWax ? Color.waxText : Color.inkFaint)
        if let instant = line.instant {
            text.exactInstant(instant)
        } else {
            text
        }
    }

    private func slotWaitersRow(_ line: String, pool: String) -> some View {
        let link = Button {
            openSlotWaiters(pool)
        } label: {
            FreesideLink(title: line, face: FreesideFont.noticeAction)
                .multilineTextAlignment(.leading)
                .fixedSize(horizontal: false, vertical: true)
        }
        .buttonStyle(.plain)
        .freesideFocusRing(cornerRadius: 4)
        .accessibilityLabel("\(line) on \(pool)")
        .takesTapsAheadOfSelectableText()
        let reason = dimLine("Every slot of this pool is in use.")
        return ViewThatFits(in: .horizontal) {
            HStack(alignment: .firstTextBaseline, spacing: 9) {
                link
                reason
            }
            VStack(alignment: .leading, spacing: 3) {
                link
                reason
            }
        }
        .frame(maxWidth: .infinity, alignment: .leading)
        .padding(.top, 12)
        .overlay(alignment: .top) { Color.rule.frame(height: 1) }
    }

    @ViewBuilder private func foot(_ pool: Components.Schemas.UsagePoolUsage, now: Date) -> some View {
        VStack(alignment: .leading, spacing: FreesideLadder.current.moduleGap) {
            if !pool.enrollments.isEmpty {
                ViewThatFits(in: .horizontal) {
                    HStack(alignment: .center, spacing: 12) {
                        collectorsToggle(pool)
                        refreshButton(pool)
                    }
                    VStack(alignment: .leading, spacing: FreesideLadder.current.moduleGap) {
                        collectorsToggle(pool)
                        refreshButton(pool)
                    }
                }
            }
            if openCollectors.contains(pool.id) {
                VStack(alignment: .leading, spacing: 10) {
                    ForEach(pool.enrollments, id: \.enrollment_id) { enrollment in
                        enrollmentRow(enrollment, pool: pool, now: now)
                    }
                }
            }
        }
    }

    private func collectorsToggle(_ pool: Components.Schemas.UsagePoolUsage) -> some View {
        let count = Self.enrollmentCount(pool.enrollments.count)
        return SentenceDisclosure(
            label: "Collectors", summary: count, spokenLabel: "Collectors for \(pool.id), \(count)",
            isExpanded: collectorsBinding(pool.id)
        ) {
            EmptyView()
        }
    }

    @ViewBuilder private func refreshButton(_ pool: Components.Schemas.UsagePoolUsage) -> some View {
        if UsageDisplay.collector(pool) != nil {
            Button("Refresh") { Task { await model.refresh(pool: pool.id) } }
                .buttonStyle(FreesideActionButtonStyle(tone: .secondary, expands: false))
                .disabled(!model.canSend)
                .accessibilityLabel("Refresh usage for \(pool.id)")
        }
    }

    static func enrollmentCount(_ count: Int) -> String {
        count == 1 ? "1 enrollment" : "\(count) enrollments"
    }

    private func collectorsBinding(_ pool: String) -> Binding<Bool> {
        Binding(
            get: { openCollectors.contains(pool) },
            set: { isOpen in
                if isOpen { openCollectors.insert(pool) } else { openCollectors.remove(pool) }
            })
    }

    private func enrollmentRow(
        _ enrollment: Components.Schemas.UsagePoolEnrollment, pool: Components.Schemas.UsagePoolUsage, now: Date
    ) -> some View {
        let isCollector = enrollment.enrollment_id == pool.collector
        return VStack(alignment: .leading, spacing: 4) {
            VStack(alignment: .leading, spacing: 3) {
                HStack(alignment: .firstTextBaseline, spacing: 8) {
                    Text(enrollment.enrollment_id)
                        .font(FreesideFont.monoValue)
                        .foregroundStyle(Color.ink)
                    if isCollector { KeywordLabel(text: "Collects", color: .accentText) }
                }
                monoLine("\(enrollment.auth_identity_id) · \(enrollment.harness_client.rawValue)")
                if let availability = enrollment.availability?.value1 {
                    monoLine(
                        "\(Self.availabilityText(availability.answer)) · observed \(time(availability.observed_at, now: now))"
                    )
                    .exactInstant(availability.observed_at)
                } else {
                    monoLine("No answer recorded")
                }
            }
            .accessibilityElement(children: .combine)
            if !isCollector {
                Button("Make Collector") {
                    Task { await model.reassign(pool: pool.id, to: enrollment.enrollment_id) }
                }
                .buttonStyle(FreesideActionButtonStyle(tone: .tertiary))
                .disabled(!model.canSend)
                .accessibilityLabel("Make \(enrollment.enrollment_id) the collector for \(pool.id)")
            }
        }
    }

    private func time(_ date: Date, now: Date) -> String {
        FreesideFormat.shortTime(date, now: now, locale: locale, timeZone: timeZone)
    }

    private func monoLine(_ text: String) -> some View {
        Text(text)
            .font(FreesideFont.monoValue)
            .foregroundStyle(Color.inkDim)
            .fixedSize(horizontal: false, vertical: true)
    }

    private func dimLine(_ text: String) -> some View {
        Text(text)
            .font(FreesideFont.cardBody)
            .foregroundStyle(Color.inkDim)
            .fixedSize(horizontal: false, vertical: true)
    }

    static func describe(_ pending: PendingUsageCommand) -> String {
        switch pending.command.payload {
        case .refresh_usage(let payload): "the refresh of \(payload.pool)"
        case .set_pool_limit(let payload): "changing limits for \(payload.pool)"
        case .reassign_collector(let payload): "making \(payload.enrollment_id) the collector for \(payload.pool)"
        case .decision, .stop_task, .complete_task, .delete_task, .submit_task, .change_task_line, .set_routing_policy,
            .move_parked_task, .set_workflow_policy, .send_writer_message:
            "the usage command"
        }
    }

    static func availabilityText(_ answer: Components.Schemas.AvailabilityAnswer) -> String {
        switch answer {
        case .supported: "Supported"
        case .unsupported: "Unsupported"
        case .failed: "Check failed"
        case .unknown: "Unknown"
        }
    }
}

extension View {
    fileprivate func takesTapsAheadOfSelectableText() -> some View { zIndex(1) }
}
