import FreesideAPI
import SwiftUI

struct TaskNameLabel: View {
    let name: Components.Schemas.DisplayName
    var font: Font = FreesideFont.itemTitle
    var monoFont: Font = FreesideFont.monoCallout
    var color: Color = .ink
    var lineLimit: Int? = 2
    var drawsAgentMark = true

    var body: some View {
        var text = Text(name.text)
            .font(name.source == .identifier ? monoFont : font)
            .foregroundStyle(color)
        if name.source == .agent, drawsAgentMark {
            text =
                text
                + Text(Self.agentMark)
                .font(FreesideFont.keyword)
                .tracking(FreesideFont.keywordTracking)
                .foregroundStyle(Color.inkDim)
        }
        return
            text
            .lineLimit(lineLimit)
            .truncationMode(.middle)
            .accessibilityElement(children: .ignore)
            .accessibilityAddTraits(.isStaticText)
            .accessibilityLabel(name.source == .agent ? name.text + Self.agentMark : name.text)
    }

    private static let agentMark = "  AGENT"
}
