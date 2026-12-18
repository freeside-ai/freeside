import FreesideAPI
import FreesideModel
import SwiftUI

struct RolePickerView: View {
    typealias Selection = AgentChoiceDisplay.Selection

    let catalog: AgentChoiceDisplay.Catalog?
    let policy: Components.Schemas.RoutingPolicy?
    let pools: [Components.Schemas.UsagePoolSnapshot]
    var liveMode: RolePicker.Mode? = nil
    var unavailableReason: String? = nil
    let onConfirm: (Selection?) -> Void
    let onCancel: () -> Void

    var now: Date? = nil

    var layoutReport: ((RolePickerLayout.Part, CGRect) -> Void)? = nil

    @State private var picker: RolePicker

    init(
        picker: RolePicker, catalog: AgentChoiceDisplay.Catalog?, policy: Components.Schemas.RoutingPolicy?,
        pools: [Components.Schemas.UsagePoolSnapshot], liveMode: RolePicker.Mode? = nil,
        unavailableReason: String? = nil, now: Date? = nil, onConfirm: @escaping (Selection?) -> Void,
        onCancel: @escaping () -> Void
    ) {
        _picker = State(initialValue: picker)
        self.catalog = catalog
        self.policy = policy
        self.pools = pools
        self.liveMode = liveMode
        self.unavailableReason = unavailableReason
        self.now = now
        self.onConfirm = onConfirm
        self.onCancel = onCancel
    }

    private var current: RolePicker {
        var current = picker
        current.absorb(catalog: catalog)
        if let liveMode { current.mode = liveMode }
        return current
    }

    private var title: String { AgentChoiceDisplay.title(for: picker.role) }
    private var isDraft: Bool { picker.mode == .draft }

    var body: some View {
        VStack(spacing: 0) {
            header
            ScrollView { sections(opensMenus: true) }
                .scrollBounceBehavior(.basedOnSize)
                .onGeometryChange(for: CGRect.self) {
                    $0.frame(in: .named(RolePickerLayout.space))
                } action: {
                    layoutReport?(.scroll, $0)
                }
            footer
        }
        .coordinateSpace(.named(RolePickerLayout.space))
        .background(Color.ground)
        .readerTreatment()
        .onChange(of: catalog) { picker.absorb(catalog: catalog) }
    }

    var content: some View {
        VStack(spacing: 0) {
            header
            sections(opensMenus: false)
            footer
        }
        .background(Color.ground)
        .readerTreatment()
    }

    private var header: some View {
        ReaderSheetHeader(
            title: title,
            context: isDraft
                ? "Choose the agent for this task." : "The change applies from this role's next attempt.")
    }

    private func sections(opensMenus: Bool) -> some View {
        TimeFormatEnvironment { locale, timeZone in
            sections(opensMenus: opensMenus, locale: locale, timeZone: timeZone)
        }
    }

    private func sections(opensMenus: Bool, locale: Locale, timeZone: TimeZone) -> some View {
        let current = current
        let now = now ?? Date()
        return VStack(alignment: .leading, spacing: 14) {
            VStack(alignment: .leading, spacing: 8) {
                ReaderHeading(title: "Enrollment")
                ChoiceList(
                    accessibilityLabel: "\(title) enrollment",
                    options: current.enrollmentRows(
                        catalog: catalog, policy: policy, pools: pools, now: now, locale: locale, timeZone: timeZone
                    ).enumerated().map { index, row in
                        .init(
                            value: row.id, label: row.label, consequence: row.detail, key: .number(index + 1),
                            register: .item,
                            isEnabled: row.isEnabled,
                            detail: row.usage.map {
                                AnyView(EnrollmentUsageLine(usage: $0, isEnabled: row.isEnabled))
                            },
                            accessibilityValue: row.usage?.spoken)
                    },
                    selection: Binding(get: { current.chosenRow }, set: { choose($0) }),
                    style: .quiet)
            }
            .onGeometryChange(for: CGRect.self) {
                $0.frame(in: .named(RolePickerLayout.space))
            } action: {
                layoutReport?(.enrollment, $0)
            }
            VStack(spacing: 0) {
                setting("Model", options: current.modelPills(catalog: catalog), opensMenu: opensMenus) {
                    picker.pick(.model($0), catalog: catalog)
                }
                ReaderRule()
                setting("Effort", options: current.effortPills(catalog: catalog), opensMenu: opensMenus) {
                    picker.pick(.effort($0), catalog: catalog)
                }
            }
            if let enrollment = current.shownEnrollment(catalog: catalog),
                let note = AgentChoiceDisplay.discoveryNote(
                    on: enrollment, catalog: catalog, now: now, locale: locale, timeZone: timeZone)
            {
                ReaderSheetNote(text: note)
            }
        }
        .frame(maxWidth: .infinity, alignment: .leading)
        .padding(.horizontal, ReaderSheetScale.inset)
        .padding(.bottom, 16)
    }

    private func choose(_ row: RolePicker.EnrollmentRow.ID) {
        switch row {
        case .lineup: picker.pick(.enrollment(nil), catalog: catalog)
        case .byName: break
        case .enrollment(let id): picker.pick(.enrollment(id), catalog: catalog)
        }
    }

    @ViewBuilder
    private func setting(
        _ name: String, options: [RolePicker.Pill], opensMenu: Bool, pick: @escaping (String) -> Void
    ) -> some View {
        HStack(alignment: .firstTextBaseline, spacing: 12) {
            Text(name)
                .font(FreesideFont.readerChoice)
                .foregroundStyle(Color.ink)
            Spacer(minLength: 0)
            if options.isEmpty {
                Text("Choose an enrollment first")
                    .font(FreesideFont.readerContext)
                    .foregroundStyle(Color.inkDim)
                    .multilineTextAlignment(.trailing)
            } else {
                RolePickerMenu(
                    options: options, opensMenu: opensMenu,
                    accessibilityLabel: "\(title) \(name.lowercased())", pick: pick)
            }
        }
        .padding(.vertical, 8)
    }

    private var footer: some View {
        let current = current
        let confirmation = current.confirmation(catalog: catalog)
        let reason: String? =
            switch confirmation {
            case .ready: unavailableReason
            case .blocked(let reason): reason
            }
        return VStack(alignment: .leading, spacing: 0) {
            Divider()
            VStack(alignment: .leading, spacing: 4) {
                ForEach(current.footer(catalog: catalog, policy: policy), id: \.keyword) { line in
                    ViewThatFits(in: .horizontal) {
                        HStack(alignment: .firstTextBaseline, spacing: 8) {
                            KeywordLabel(text: line.keyword)
                            footerText(line.text)
                        }
                        VStack(alignment: .leading, spacing: 2) {
                            KeywordLabel(text: line.keyword)
                            footerText(line.text)
                        }
                    }
                    .accessibilityElement(children: .combine)
                }
                if let reason {
                    ReaderSheetNote(text: reason)
                }
            }
            .frame(maxWidth: .infinity, alignment: .leading)
            .padding(.horizontal, ReaderSheetScale.inset)
            .padding(.vertical, 12)
            FreesideSheetActionRow(
                submitLabel: isDraft ? "Done" : "Change \(title)",
                isSubmitEnabled: reason == nil,
                placement: .trailing,
                submit: {
                    if case .ready(let selection) = confirmation, unavailableReason == nil { onConfirm(selection) }
                },
                cancel: onCancel)
        }
    }

    private func footerText(_ text: String) -> some View {
        Text(text)
            .font(FreesideFont.readerContext)
            .foregroundStyle(Color.ink)
            .fixedSize(horizontal: false, vertical: true)
    }
}

private struct EnrollmentUsageLine: View {
    let usage: AgentChoiceDisplay.EnrollmentUsage
    let isEnabled: Bool

    var body: some View {
        VStack(alignment: .leading, spacing: 5) {
            switch usage {
            case .window(let capacity, _):
                ViewThatFits(in: .horizontal) {
                    HStack(alignment: .firstTextBaseline, spacing: 12) {
                        name(capacity)
                        Spacer(minLength: 0)
                        value(capacity)
                    }
                    VStack(alignment: .leading, spacing: 3) {
                        name(capacity)
                        value(capacity)
                    }
                }
                if let left = capacity.left {
                    CapacityMeter(left: left, level: capacity.level)
                }
            case .unsupported:
                Text(AgentChoiceDisplay.EnrollmentUsage.unsupportedSentence)
                    .font(FreesideFont.cardBody)
                    .foregroundStyle(isEnabled ? Color.inkDim : Color.inkFaint)
                    .fixedSize(horizontal: false, vertical: true)
            case .attempt:
                EmptyView()
            }
            if let timeLine = usage.timeLine {
                Text(timeLine)
                    .font(FreesideFont.trailingSummary)
                    .foregroundStyle(Color.inkFaint)
                    .fixedSize(horizontal: false, vertical: true)
            }
        }
        .padding(.top, 3)
        .frame(maxWidth: .infinity, alignment: .leading)
        .accessibilityHidden(true)
    }

    private func name(_ capacity: UsageDisplay.WindowCapacity) -> some View {
        Text(capacity.name)
            .font(capacity.nameIsWindowID ? FreesideFont.monoValue : FreesideFont.factLabel)
            .foregroundStyle(isEnabled ? Color.inkDim : Color.inkFaint)
    }

    private func value(_ capacity: UsageDisplay.WindowCapacity) -> some View {
        Text(capacity.value)
            .font(capacity.level == .usedUp ? FreesideFont.strongMonoValue : FreesideFont.monoValue)
            .foregroundStyle(isEnabled ? valueColor(capacity.level) : Color.inkFaint)
    }

    private func valueColor(_ level: UsageDisplay.WindowCapacity.Level) -> Color {
        switch level {
        case .low, .usedUp: .waxText
        case .noReading: .inkDim
        case .fine: .ink
        }
    }
}

private struct RolePickerMenu: View {
    let options: [RolePicker.Pill]
    let opensMenu: Bool
    let accessibilityLabel: String
    let pick: (String) -> Void

    private var chosen: RolePicker.Pill? { options.first(where: \.isChosen) }

    private static var minHeight: CGFloat {
        #if os(iOS)
            44
        #else
            30
        #endif
    }

    var body: some View {
        if opensMenu {
            Menu {
                ForEach(options) { option in
                    Toggle(option.label, isOn: Binding(get: { option.isChosen }, set: { _ in pick(option.id) }))
                        .disabled(!option.isEnabled)
                }
            } label: {
                value
            }
            .menuStyle(.button)
            .buttonStyle(.plain)
            .menuIndicator(.hidden)
            .accessibilityLabel(accessibilityLabel)
            .accessibilityValue(chosen?.label ?? "")
        } else {
            value
        }
    }

    private var value: some View {
        ReaderMenuLabel(title: chosen?.label ?? "Choose")
            .font(FreesideFont.readerContext)
            .foregroundStyle(chosen?.isEnabled == false ? Color.waxText : Color.ink)
            .padding(.horizontal, 12)
            .padding(.vertical, 5)
            .frame(minHeight: Self.minHeight)
            .background(Color.ground2, in: RoundedRectangle(cornerRadius: 8))
            .overlay(RoundedRectangle(cornerRadius: 8).strokeBorder(Color.itemBorder))
            .contentShape(Rectangle())
    }
}

extension View {
    func rolePickerPresentation(
        isPresented: Binding<Bool>, @ViewBuilder picker: @escaping () -> some View
    ) -> some View {
        #if os(macOS)
            popover(isPresented: isPresented, arrowEdge: .bottom) { picker().rolePickerContainer() }
        #else
            sheet(isPresented: isPresented) { picker().rolePickerContainer() }
        #endif
    }

    func rolePickerPresentation<Item: Identifiable>(
        item: Binding<Item?>, @ViewBuilder picker: @escaping (Item) -> some View
    ) -> some View {
        #if os(macOS)
            popover(item: item, arrowEdge: .bottom) { picker($0).rolePickerContainer() }
        #else
            sheet(item: item) { picker($0).rolePickerContainer() }
        #endif
    }

    private func rolePickerContainer() -> some View {
        #if os(macOS)
            frame(width: RolePickerLayout.popoverWidth).frame(maxHeight: RolePickerLayout.popoverMaxHeight)
        #else
            presentationDetents([.large]).freesideSheetPresentation()
        #endif
    }
}

enum RolePickerLayout {
    static let popoverWidth: CGFloat = 420
    static let popoverMaxHeight: CGFloat = 640

    enum Part {
        case enrollment
        case scroll
    }

    static let space = "rolePicker"
}
