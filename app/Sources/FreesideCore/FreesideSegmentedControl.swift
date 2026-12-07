import SwiftUI

struct FreesideSegmentedControl<Selection: Hashable>: View {
    struct Segment: Identifiable {
        let value: Selection
        let label: String
        var count: Int? = nil
        var id: Selection { value }
    }

    let accessibilityLabel: String
    let segments: [Segment]
    @Binding var selection: Selection
    var screenshotFocused = false
    var screenshotHovered: Selection?
    var screenshotPressed: Selection?

    @Environment(\.isEnabled) private var isEnabled
    @Environment(\.dynamicTypeSize) private var dynamicTypeSize
    @FocusState private var isFocused: Bool
    @State private var hoveredSegment: Selection?

    static func stacks(at size: DynamicTypeSize) -> Bool {
        size >= .xxxLarge
    }

    private var stacked: Bool { Self.stacks(at: dynamicTypeSize) }

    var body: some View {
        Group {
            if stacked {
                VStack(spacing: 2) {
                    ForEach(segments) { segmentButton($0) }
                }
            } else {
                HStack(spacing: 2) {
                    ForEach(segments) { segmentButton($0) }
                }
            }
        }
        .padding(2)
        .background(RoundedRectangle(cornerRadius: 6).fill(Color.ground))
        .overlay(RoundedRectangle(cornerRadius: 6).strokeBorder(Color.rule, lineWidth: 1))
        .focusable()
        .focused($isFocused)
        .focusEffectDisabled()
        .onKeyPress(.leftArrow) { move(by: -1) }
        .onKeyPress(.rightArrow) { move(by: 1) }
        .accessibilityElement(children: .contain)
        .accessibilityLabel(accessibilityLabel)
    }

    private func segmentButton(_ segment: Segment) -> some View {
        let isSelected = segment.value == selection
        return Button {
            selection = segment.value
        } label: {
            HStack(spacing: 0) {
                segmentText(segment)
                    .lineLimit(1)
                    .minimumScaleFactor(0.8)
                if stacked {
                    Spacer(minLength: 0)
                }
            }
        }
        .buttonStyle(
            SegmentStyle(
                isSelected: isSelected,
                isHovered: hoveredSegment == segment.value || screenshotHovered == segment.value,
                isPressed: screenshotPressed == segment.value,
                isFocused: (isFocused || screenshotFocused) && isSelected,
                stacked: stacked)
        )
        .focusable(false)
        .onHover { hovering in
            if hovering {
                hoveredSegment = segment.value
            } else if hoveredSegment == segment.value {
                hoveredSegment = nil
            }
        }
        .accessibilityAddTraits(isSelected ? .isSelected : [])
        .accessibilityLabel(segment.label)
        .accessibilityValue(segment.count.map { "\($0)" } ?? "")
    }

    private func segmentText(_ segment: Segment) -> Text {
        guard let count = segment.count else { return Text(segment.label) }
        let countText = Text(stacked ? "· \(count)" : "\(count)")
            .font(stacked ? FreesideFont.sans(.subheadline, weight: .medium) : FreesideFont.monoCaption)
            .foregroundStyle(isEnabled ? Color.inkDim : Color.inkFaint)
        return Text(segment.label) + Text(" ") + countText
    }

    private func move(by offset: Int) -> KeyPress.Result {
        guard let index = segments.firstIndex(where: { $0.value == selection }) else {
            return .ignored
        }
        let next = index + offset
        guard segments.indices.contains(next) else { return .handled }
        selection = segments[next].value
        return .handled
    }
}

private struct SegmentStyle: ButtonStyle {
    let isSelected: Bool
    let isHovered: Bool
    let isPressed: Bool
    let isFocused: Bool
    let stacked: Bool
    @Environment(\.isEnabled) private var isEnabled

    func makeBody(configuration: Configuration) -> some View {
        configuration.label
            .font(FreesideFont.sans(.subheadline, weight: .medium))
            .foregroundStyle(labelColor)
            .padding(.horizontal, stacked ? 10 : 3)
            .frame(maxWidth: .infinity, minHeight: stacked ? 40 : 28, alignment: stacked ? .leading : .center)
            .background(RoundedRectangle(cornerRadius: 4).fill(fill(isPressed: isPressed || configuration.isPressed)))
            .overlay(
                RoundedRectangle(cornerRadius: 4)
                    .strokeBorder(isFocused ? Color.accentBorder : .clear, lineWidth: 1)
            )
            .contentShape(RoundedRectangle(cornerRadius: 4))
    }

    private var labelColor: Color {
        guard isEnabled else { return .inkFaint }
        return isSelected ? .ink : .inkDim
    }

    private func fill(isPressed: Bool) -> Color {
        if isSelected { return .segmentSelected }
        guard isEnabled else { return .clear }
        if isPressed { return .accentWashSoft }
        return isHovered ? .hover : .clear
    }
}
