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
                .readerPageTitle("Usage")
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
            VStack(alignment: .leading, spacing: ReaderScale.lineGap) {
                Text("Usage")
                    .font(FreesideFont.readerTitle)
                    .foregroundStyle(Color.ink)
                    .accessibilityAddTraits(.isHeader)
                dimLine("Each window shows its last measurement. A reset alone doesn’t confirm more allowance.")
            }
            TimelineView(.periodic(from: .now, by: 60)) { context in
                let now = pinnedNow ?? context.date
                VStack(alignment: .leading, spacing: ReaderScale.sectionGap) {
                    if let failure = model.generalFailure {
                        Notice(tone: .wax, keyword: "Failed", sentence: failure)
                            .accessibilityElement(children: .combine)
                    }
                    if let pending = model.pending, !model.pools.contains(where: { $0.pool.id == pending.pool }) {
                        pendingNotice(pending)
                    }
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
        .readerTreatment()
    }

    @ViewBuilder private func pendingNotice(_ pending: PendingUsageCommand) -> some View {
        if pending.receipt == nil {
            let notice: (keyword: String, sentence: String) =
                if model.failure != nil {
                    (
                        "Still Saved",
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
    }

    @ViewBuilder private func settledNotice(for pool: String) -> some View {
        if model.pending == nil, case .reassign_collector(let record)? = model.settled?.record, record.pool == pool {
            Notice(
                tone: .neutral, keyword: "Recorded",
                sentence: "\(record.collector) collects for \(record.pool) now."
            )
            .accessibilityElement(children: .combine)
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

    static func sharedMeasurement(_ pool: Components.Schemas.UsagePoolUsage, now: Date) -> Date? {
        let instants = Set(pool.windows.map(\.observed_at))
        guard instants.count == 1, let instant = instants.first,
            pool.windows.allSatisfy({ !UsageDisplay.isStale($0, now: now) }),
            UsageDisplay.windows(pool).allSatisfy({ window in
                !UsageDisplay.isExhausted(window: window, marks: pool.recorded_exhausted_marks, now: now)
                    || pool.windows.first { $0.window == window }?.status == .exhausted
            })
        else { return nil }
        return instant
    }

    private func providerGroup(
        _ provider: String, pools: [Components.Schemas.UsagePoolUsage], now: Date
    ) -> some View {
        VStack(alignment: .leading, spacing: ReaderScale.groupGap) {
            ReaderHeading(title: provider)
            ForEach(pools, id: \.id) { pool in
                poolBlock(pool, now: now)
            }
        }
    }

    private func poolBlock(_ pool: Components.Schemas.UsagePoolUsage, now: Date) -> some View {
        let windows = UsageDisplay.windows(pool)
        let slotWaiters = UsageDisplay.slotWaitersLine(count: model.slotWaiters(on: pool.id))
        let shared = Self.sharedMeasurement(pool, now: now)
        return VStack(alignment: .leading, spacing: 14) {
            head(pool, measured: shared, now: now)
            if let pending = model.pending, pending.pool == pool.id {
                pendingNotice(pending)
            }
            settledNotice(for: pool.id)
            if let feedback = model.feedback(for: pool) {
                dimLine(feedback)
            }
            if let guidance = UsageDisplay.guidance(pool) {
                dimLine(guidance)
            }
            ForEach(Array(windows.enumerated()), id: \.element) { index, window in
                if index > 0 { ReaderRule() }
                windowBlock(window, in: pool, showsMeasurement: shared == nil, now: now)
            }
            if let slotWaiters {
                slotWaitersRow(slotWaiters, pool: pool.id)
            }
            foot(pool, now: now)
        }
        .padding(ReaderScale.blockPadding)
        .readerBlock()
    }

    private func head(_ pool: Components.Schemas.UsagePoolUsage, measured: Date?, now: Date) -> some View {
        let line = UsageDisplay.attemptLine(pool, now: now, locale: locale, timeZone: timeZone)
        return ViewThatFits(in: .horizontal) {
            HStack(alignment: .firstTextBaseline, spacing: 12) {
                poolIdentity(pool)
                Spacer(minLength: 8)
                headFacts(line, measured: measured, now: now, alignment: .trailing)
                    .fixedSize()
            }
            VStack(alignment: .leading, spacing: ReaderScale.lineGap) {
                poolIdentity(pool)
                headFacts(line, measured: measured, now: now, alignment: .leading)
                    .fixedSize(horizontal: false, vertical: true)
            }
        }
        .frame(maxWidth: .infinity, alignment: .leading)
        .accessibilityElement(children: .combine)
        .accessibilityAddTraits(.isHeader)
    }

    private func headFacts(
        _ line: UsageDisplay.AttemptLine, measured: Date?, now: Date, alignment: HorizontalAlignment
    ) -> some View {
        VStack(alignment: alignment, spacing: 2) {
            if let measured {
                Text("Measured \(time(measured, now: now))")
                    .font(FreesideFont.readerContext)
                    .foregroundStyle(Color.inkDim)
                    .exactInstant(measured)
            }
            attemptText(line)
        }
    }

    private func poolIdentity(_ pool: Components.Schemas.UsagePoolUsage) -> some View {
        HStack(alignment: .firstTextBaseline, spacing: 8) {
            Text(pool.id)
                .font(FreesideFont.readerQuestion)
                .foregroundStyle(Color.ink)
            if let plan = pool.plan {
                Text(plan)
                    .font(FreesideFont.readerContext)
                    .foregroundStyle(Color.inkDim)
            }
        }
    }

    @ViewBuilder private func attemptText(_ line: UsageDisplay.AttemptLine) -> some View {
        let text = Text(line.text)
            .font(FreesideFont.readerContext)
            .foregroundStyle(line.isWax ? Color.waxText : Color.inkDim)
        if let instant = line.instant {
            text.exactInstant(instant)
        } else {
            text
        }
    }

    private func windowBlock(
        _ window: String, in pool: Components.Schemas.UsagePoolUsage, showsMeasurement: Bool, now: Date
    ) -> some View {
        let capacity = UsageDisplay.capacity(window: window, in: pool, now: now)
        let reading = pool.windows.first { $0.window == window }
        let stale = reading.map { UsageDisplay.isStale($0, now: now) } ?? false
        let exhausted = UsageDisplay.isExhausted(window: window, marks: pool.recorded_exhausted_marks, now: now)
        return UsageWindowBlock(
            capacity: capacity,
            observation: showsMeasurement
                ? reading.map {
                    let label = UsageDisplay.measurementLabel($0, stale: stale, exhausted: exhausted)
                    return ("\(label) \(time($0.observed_at, now: now))", $0.observed_at)
                } : nil,
            historical: stale && !exhausted,
            resetLine: capacity.resetsAt.map {
                $0 <= now
                    ? "Reset time passed · \(time($0, now: now))"
                    : UsageDisplay.resetLine(to: $0, now: now, locale: locale, timeZone: timeZone)
            })
    }

    private func slotWaitersRow(_ line: String, pool: String) -> some View {
        let link = Button {
            openSlotWaiters(pool)
        } label: {
            ReaderLink(title: Text(line))
                .multilineTextAlignment(.leading)
                .fixedSize(horizontal: false, vertical: true)
                .readerTapTarget()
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
    }

    @ViewBuilder private func foot(_ pool: Components.Schemas.UsagePoolUsage, now: Date) -> some View {
        if !pool.enrollments.isEmpty {
            VStack(alignment: .leading, spacing: 12) {
                ReaderRule()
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
                if openCollectors.contains(pool.id) {
                    VStack(alignment: .leading, spacing: 0) {
                        ForEach(Array(pool.enrollments.enumerated()), id: \.element.enrollment_id) {
                            index, enrollment in
                            if index > 0 { ReaderRule() }
                            enrollmentRow(enrollment, pool: pool, now: now)
                                .padding(.vertical, 10)
                        }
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
                .takesTapsAheadOfSelectableText()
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
                .buttonStyle(FreesideActionButtonStyle(tone: .tertiary, expands: false))
                .disabled(!model.canSend)
                .takesTapsAheadOfSelectableText()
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
            .font(FreesideFont.readerContext)
            .foregroundStyle(Color.inkDim)
            .fixedSize(horizontal: false, vertical: true)
    }

    static func describe(_ pending: PendingUsageCommand) -> String {
        switch pending.command.payload {
        case .refresh_usage(let payload): "the refresh of \(payload.pool)"
        case .set_pool_limit(let payload): "changing limits for \(payload.pool)"
        case .reassign_collector(let payload): "making \(payload.enrollment_id) the collector for \(payload.pool)"
        case .decision, .stop_task, .complete_task, .delete_task, .submit_task, .change_task_line, .set_routing_policy,
            .move_parked_task, .set_workflow_policy, .send_writer_message, .control_automation:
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

private struct UsageWindowBlock: View {
    let capacity: UsageDisplay.WindowCapacity
    let observation: (text: String, instant: Date)?
    let historical: Bool
    let resetLine: String?

    var body: some View {
        VStack(alignment: .leading, spacing: 6) {
            ViewThatFits(in: .horizontal) {
                HStack(alignment: .firstTextBaseline, spacing: 12) {
                    name
                    Spacer(minLength: 0)
                    value
                }
                VStack(alignment: .leading, spacing: 3) {
                    name
                    value
                }
            }
            if let left = capacity.left {
                CapacityMeter(left: left, level: capacity.level)
                    .opacity(historical ? 0.4 : 1)
            }
            if let resetLine {
                line(resetLine, instant: capacity.resetsAt)
            }
            if let observation {
                line(observation.text, instant: observation.instant)
            }
        }
        .frame(maxWidth: .infinity, alignment: .leading)
        .accessibilityElement(children: .ignore)
        .accessibilityAddTraits(.isStaticText)
        .accessibilityLabel("\(capacity.name) allowance remaining")
        .accessibilityValue(
            ([capacity.value] + [resetLine, observation?.text].compactMap(\.self)).joined(separator: ". "))
    }

    private var name: some View {
        Text(capacity.name)
            .font(capacity.nameIsWindowID ? FreesideFont.monoValue : FreesideFont.readerBody)
            .foregroundStyle(Color.ink)
    }

    private var value: some View {
        Text(capacity.value)
            .font(FreesideFont.readerHeading)
            .foregroundStyle(historical ? Color.inkDim : valueColor)
            .monospacedDigit()
    }

    @ViewBuilder private func line(_ text: String, instant: Date?) -> some View {
        let drawn = Text(text)
            .font(FreesideFont.readerContext)
            .foregroundStyle(Color.inkDim)
            .fixedSize(horizontal: false, vertical: true)
        if let instant {
            drawn.exactInstant(instant)
        } else {
            drawn
        }
    }

    private var valueColor: Color {
        switch capacity.level {
        case .low, .usedUp: .waxText
        case .noReading: .inkDim
        case .fine: .ink
        }
    }
}

extension View {
    fileprivate func takesTapsAheadOfSelectableText() -> some View { zIndex(1) }
}
