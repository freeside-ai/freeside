import SwiftUI

struct StandingNotice: View {
    let tone: Notice.Tone
    let title: String
    var brief: String?
    let sentence: String
    var action: Notice.Action?
    var opensPlace = false
    var identifier = ""
    var disclosure: Disclosure?
    @Environment(\.dynamicTypeSize) private var dynamicTypeSize

    struct Disclosure {
        let hiddenCount: Int
        let isExpanded: Bool
        let toggle: () -> Void

        var accessibilityLabel: String {
            if isExpanded { return "Show Less" }
            switch hiddenCount {
            case 0: return "Show Details"
            case 1: return "Show Details and 1 More Notice"
            default: return "Show Details and \(hiddenCount) More Notices"
            }
        }
    }

    private static let narrowestReadableText: CGFloat = 200

    private var isCondensed: Bool { disclosure.map { !$0.isExpanded } ?? false }

    var body: some View {
        Group {
            if let disclosure {
                VStack(alignment: .leading, spacing: 4) {
                    words
                    HStack(alignment: .firstTextBaseline, spacing: 12) {
                        if let action { button(action) }
                        Spacer(minLength: 0)
                        toggle(disclosure)
                    }
                }
            } else if let action {
                if dynamicTypeSize.isAccessibilitySize {
                    stacked(action)
                } else {
                    ViewThatFits(in: .horizontal) {
                        HStack(spacing: 16) {
                            words.frame(
                                minWidth: Self.narrowestReadableText, idealWidth: Self.narrowestReadableText,
                                maxWidth: .infinity, alignment: .leading)
                            button(action).fixedSize()
                        }
                        stacked(action)
                    }
                }
            } else {
                words
            }
        }
        .frame(maxWidth: .infinity, alignment: .leading)
        .padding(.horizontal, 14)
        .padding(.vertical, 11)
        .accessibilityElement(children: .contain)
        .accessibilityIdentifier(identifier)
    }

    private func stacked(_ action: Notice.Action) -> some View {
        VStack(alignment: .leading, spacing: 8) {
            words
            button(action)
        }
    }

    private var words: some View {
        VStack(alignment: .leading, spacing: 2) {
            Text(isCondensed ? brief ?? title : title)
                .font(FreesideFont.readerHeading)
                .foregroundStyle(tone == .neutral ? Color.ink : tone.tint)
            if !isCondensed {
                Text(sentence)
                    .font(FreesideFont.readerContext)
                    .foregroundStyle(Color.inkDim)
            }
        }
        .multilineTextAlignment(.leading)
        .fixedSize(horizontal: false, vertical: true)
        .accessibilityElement(children: .ignore)
        .accessibilityLabel("\(title). \(sentence)")
        .accessibilityAddTraits(.isStaticText)
    }

    private func toggle(_ disclosure: Disclosure) -> some View {
        Button(action: disclosure.toggle) {
            HStack(spacing: 4) {
                if !disclosure.isExpanded, disclosure.hiddenCount > 0 {
                    Text("+\(disclosure.hiddenCount)")
                }
                Image(systemName: disclosure.isExpanded ? "chevron.up" : "chevron.down")
            }
            .font(FreesideFont.readerHeading)
            .foregroundStyle(Color.inkDim)
            .readerTapTarget()
        }
        .buttonStyle(.plain)
        .freesideFocusRing(cornerRadius: 4, outset: 4)
        .fixedSize()
        .accessibilityLabel(disclosure.accessibilityLabel)
    }

    private func button(_ action: Notice.Action) -> some View {
        let ink = action.isEnabled ? Color.ink : .inkFaint
        return Button(action: action.handler) {
            Group {
                if opensPlace {
                    ReaderLink(title: Text(action.label), color: ink)
                } else {
                    Text(action.label)
                        .font(FreesideFont.readerHeading)
                        .foregroundStyle(ink)
                }
            }
            .readerTapTarget()
        }
        .buttonStyle(.plain)
        .freesideFocusRing(cornerRadius: 4, outset: 4)
        .disabled(!action.isEnabled)
        .accessibilityLabel(action.accessibilityLabel ?? action.label)
    }
}
