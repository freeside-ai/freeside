import SwiftUI

extension EnvironmentValues {
    @Entry var readerTreatment = false
    @Entry var decisionReader = false
}

enum ReaderScale {
    static let columnCap: CGFloat = 720
    static let sectionGap: CGFloat = 22
    static let groupGap: CGFloat = 12
    static let lineGap: CGFloat = 6
    static let factLabel: CGFloat = 112
    static let blockRadius: CGFloat = 10
    static let blockPadding = EdgeInsets(top: 14, leading: 16, bottom: 14, trailing: 16)
}

extension View {
    func readerTreatment(_ isOn: Bool = true) -> some View {
        environment(\.readerTreatment, isOn)
    }

    func decisionReader() -> some View {
        readerTreatment()
            .environment(\.decisionReader, true)
    }

    func readerBlock() -> some View {
        frame(maxWidth: .infinity, alignment: .leading)
            .background(Color.ground2)
            .clipShape(RoundedRectangle(cornerRadius: ReaderScale.blockRadius))
    }

    func readerTapTarget() -> some View {
        padding(12)
            .contentShape(Rectangle())
            .padding(-12)
    }

    @ViewBuilder
    func spokenChoice(_ label: String?) -> some View {
        if let label {
            accessibilityElement(children: .ignore)
                .accessibilityAddTraits(.isStaticText)
                .accessibilityLabel(label)
        } else {
            accessibilityElement(children: .combine)
        }
    }

    @ViewBuilder
    func spokenButton(_ label: String?) -> some View {
        if let label {
            accessibilityLabel(label)
        } else {
            self
        }
    }
}

struct ReaderRule: View {
    var body: some View {
        Color.rule
            .frame(height: 1)
            .accessibilityHidden(true)
    }
}

struct ReaderFact<Value: View>: View {
    let label: String
    @ViewBuilder let value: Value
    @Environment(\.dynamicTypeSize) private var dynamicTypeSize

    var body: some View {
        let layout =
            dynamicTypeSize.isAccessibilitySize
            ? AnyLayout(VStackLayout(alignment: .leading, spacing: 3))
            : AnyLayout(HStackLayout(alignment: .firstTextBaseline, spacing: 12))
        layout {
            Text(label)
                .font(FreesideFont.readerContext)
                .foregroundStyle(Color.inkDim)
                .fixedSize(horizontal: false, vertical: true)
                .frame(width: dynamicTypeSize.isAccessibilitySize ? nil : ReaderScale.factLabel, alignment: .leading)
            value
                .multilineTextAlignment(.leading)
                .fixedSize(horizontal: false, vertical: true)
                .frame(maxWidth: .infinity, alignment: .leading)
        }
        .frame(maxWidth: .infinity, alignment: .leading)
    }
}

struct ReaderHeading: View {
    let title: String

    var body: some View {
        Text(title)
            .font(FreesideFont.readerHeading)
            .foregroundStyle(Color.inkDim)
            .accessibilityAddTraits(.isHeader)
    }
}

struct ReaderStatus: View {
    let label: String
    let color: Color
    var glyph: String?

    var body: some View {
        Text((glyph.map { "\($0) " } ?? "") + label)
            .font(FreesideFont.readerHeading)
            .foregroundStyle(color)
            .fixedSize(horizontal: false, vertical: true)
            .accessibilityElement(children: .ignore)
            .accessibilityAddTraits(.isStaticText)
            .accessibilityLabel(label)
    }
}

struct ReaderSectionHeading: View {
    let title: String

    var body: some View {
        Text(title)
            .font(FreesideFont.readerQuestion)
            .foregroundStyle(Color.ink)
            .fixedSize(horizontal: false, vertical: true)
            .accessibilityAddTraits(.isHeader)
    }
}

struct ReaderDisclosureMark: View {
    let isExpanded: Bool

    var body: some View {
        Image(systemName: "chevron.down")
            .font(FreesideFont.disclosureGlyph)
            .foregroundStyle(Color.inkDim)
            .rotationEffect(.degrees(isExpanded ? 180 : 0))
            .accessibilityHidden(true)
    }
}

struct ReaderDisclosureToggle: View {
    let title: String
    var spokenTitle: String?
    @Binding var isExpanded: Bool

    var body: some View {
        Button {
            isExpanded.toggle()
        } label: {
            HStack(alignment: .firstTextBaseline, spacing: 6) {
                Text(title)
                    .font(FreesideFont.readerContext)
                    .foregroundStyle(Color.inkDim)
                ReaderDisclosureMark(isExpanded: isExpanded)
            }
            .readerTapTarget()
        }
        .buttonStyle(.plain)
        .freesideFocusRing(cornerRadius: 4)
        .accessibilityLabel(spokenTitle ?? title)
        .accessibilityValue(isExpanded ? "Expanded" : "Collapsed")
    }
}

struct ReaderLink: View {
    let title: Text
    var color: Color = .ink

    var body: some View {
        HStack(alignment: .firstTextBaseline, spacing: 6) {
            title
                .foregroundStyle(color)
            Text("\u{203A}")
                .foregroundStyle(Color.inkDim)
                .accessibilityHidden(true)
        }
        .font(FreesideFont.readerHeading)
    }
}

struct ReaderMenuLabel: View {
    let title: String

    var body: some View {
        Text("\(title) \(Text(Image(systemName: "chevron.down")).font(FreesideFont.disclosureGlyph))")
    }
}

enum ChoiceKey: Equatable {
    case none
    case number(Int)
    case writing
}

private struct ChoiceKeyMark: View {
    let key: ChoiceKey
    @ScaledMetric private var side: CGFloat

    init(key: ChoiceKey) {
        self.key = key
        _side = ScaledMetric(wrappedValue: screenshotMetricBase(22, relativeTo: .callout), relativeTo: .callout)
    }

    var body: some View {
        if key != .none {
            glyph
                .font(FreesideFont.readerHeading)
                .foregroundStyle(Color.inkDim)
                .frame(minWidth: side, minHeight: side)
                .background(Color.ground3, in: RoundedRectangle(cornerRadius: 5))
                .accessibilityHidden(true)
        }
    }

    @ViewBuilder private var glyph: some View {
        switch key {
        case .none: EmptyView()
        case .number(let number): Text(String(number))
        case .writing: Image(systemName: "pencil")
        }
    }
}

struct QuietChoiceRow<Label: View>: View {
    let key: ChoiceKey
    let isSelected: Bool
    var showsMark = true
    let wash: Color
    let label: Label

    var body: some View {
        HStack(alignment: .firstTextBaseline, spacing: 12) {
            ChoiceKeyMark(key: key)
            label
                .frame(maxWidth: .infinity, alignment: .leading)
            if showsMark {
                Image(systemName: isSelected ? "checkmark.circle.fill" : "circle")
                    .font(FreesideFont.readerChoice)
                    .foregroundStyle(isSelected ? Color.ink : Color.ruleStrong)
                    .accessibilityHidden(true)
            }
        }
        .padding(.horizontal, 16)
        .padding(.vertical, 12)
        .background(wash)
        .contentShape(Rectangle())
    }
}

struct QuietChoiceStyle: ButtonStyle {
    let key: ChoiceKey
    let isSelected: Bool
    let isHovered: Bool

    func makeBody(configuration: Configuration) -> some View {
        QuietChoiceRow(
            key: key, isSelected: isSelected,
            wash: configuration.isPressed ? .accentWashSoft : isHovered ? .hover : .clear,
            label: configuration.label)
    }
}

private struct DecisionProse: ViewModifier {
    let font: Font
    @Environment(\.decisionReader) private var decisionReader

    func body(content: Content) -> some View {
        content.font(decisionReader ? FreesideFont.readerBody : font)
    }
}

extension View {
    func decisionProse(otherwise font: Font) -> some View {
        modifier(DecisionProse(font: font))
    }
}
