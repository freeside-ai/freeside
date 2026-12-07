import SwiftUI

#if os(macOS)
    import AppKit
#elseif os(iOS)
    import UIKit
#endif

enum Clipboard {
    static func copy(_ string: String) {
        #if os(macOS)
            NSPasteboard.general.clearContents()
            NSPasteboard.general.setString(string, forType: .string)
        #elseif os(iOS)
            UIPasteboard.general.string = string
        #endif
    }
}

extension View {
    func copyMenu<MenuItems: View>(@ViewBuilder _ menuItems: () -> MenuItems) -> some View {
        textSelection(.disabled).contextMenu(menuItems: menuItems)
    }
}

struct TechnicalDetailRow: View {
    let row: AttentionDisplay.BindingRow
    var rendersInteractiveControls = true
    var owner: String? = nil

    var body: some View {
        HStack(alignment: .firstTextBaseline, spacing: 10) {
            FactRow(label: row.label, value: row.value, valueColor: .inkDim)
                .textSelection(.enabled)
                .frame(maxWidth: .infinity, alignment: .leading)
            if rendersInteractiveControls {
                CopyValueButton(
                    value: row.value,
                    spokenLabel: "Copy \(row.label)\(owner.map { ", \($0)" } ?? "")")
            }
        }
    }
}

struct CopyValueButton: View {
    let value: String
    let spokenLabel: String

    var body: some View {
        Button {
            Clipboard.copy(value)
        } label: {
            Image(systemName: "doc.on.doc")
                .font(FreesideFont.keyword)
                .foregroundStyle(Color.accentText)
        }
        .buttonStyle(.plain)
        .accessibilityLabel(spokenLabel)
    }
}

struct IdentifierGroup: Equatable {
    let owner: String
    let rows: [AttentionDisplay.BindingRow]
}

struct TechnicalDetailsSection: View {
    private let groups: [(owner: String?, rows: [AttentionDisplay.BindingRow])]
    var summary: String? = nil
    var rendersInteractiveControls = true
    private let isExpanded: Binding<Bool>?
    private let rowIndent: CGFloat
    @State private var expanded: Bool

    init(
        rows: [AttentionDisplay.BindingRow],
        summary: String? = nil,
        rendersInteractiveControls: Bool = true,
        startsExpanded: Bool = false,
        isExpanded: Binding<Bool>? = nil,
        rowIndent: CGFloat = 0
    ) {
        groups = [(nil, rows)]
        self.summary = summary
        self.rendersInteractiveControls = rendersInteractiveControls
        self.isExpanded = isExpanded
        self.rowIndent = rowIndent
        _expanded = State(initialValue: startsExpanded)
    }

    init(groups: [IdentifierGroup], summary: String? = nil, isExpanded: Binding<Bool>) {
        self.groups = groups.map { ($0.owner, $0.rows) }
        self.summary = summary
        self.isExpanded = isExpanded
        rowIndent = 0
        _expanded = State(initialValue: false)
    }

    var body: some View {
        if groups.contains(where: { !$0.rows.isEmpty }) {
            SentenceDisclosure(label: "Identifiers", summary: summary, isExpanded: isExpanded ?? $expanded) {
                VStack(alignment: .leading, spacing: 14) {
                    ForEach(Array(groups.enumerated()), id: \.offset) { _, group in
                        VStack(alignment: .leading, spacing: 6) {
                            if let owner = group.owner {
                                KeywordLabel(text: owner)
                                    .accessibilityAddTraits(.isHeader)
                            }
                            FactGroup(spacing: 6) {
                                ForEach(Array(group.rows.enumerated()), id: \.offset) { _, row in
                                    TechnicalDetailRow(
                                        row: row, rendersInteractiveControls: rendersInteractiveControls,
                                        owner: group.owner)
                                }
                            }
                        }
                    }
                }
                .padding(.leading, rowIndent)
                .frame(maxWidth: .infinity, alignment: .leading)
            }
        }
    }
}
