import FreesideAPI
import SwiftUI

struct TaskNameLabel: View {
    let name: Components.Schemas.DisplayName
    var font: Font = FreesideFont.itemTitle
    var monoFont: Font = FreesideFont.monoCallout
    var color: Color = .ink
    var lineLimit: Int? = 2
    var truncation: Text.TruncationMode = .middle
    var drawsAgentMark = true
    @Environment(\.readerTreatment) private var readerTreatment

    var body: some View {
        var text = Text(name.text)
            .font(name.source == .identifier ? monoFont : font)
            .foregroundStyle(color)
        if name.source == .agent, drawsAgentMark {
            text =
                text
                + Text(agentMark)
                .font(readerTreatment ? FreesideFont.readerContext : FreesideFont.keyword)
                .tracking(readerTreatment ? 0 : FreesideFont.keywordTracking)
                .foregroundStyle(Color.inkDim)
        }
        return
            text
            .lineLimit(lineLimit)
            .truncationMode(truncation)
            .accessibilityElement(children: .ignore)
            .accessibilityAddTraits(.isStaticText)
            .accessibilityLabel(name.source == .agent ? name.text + agentMark : name.text)
    }

    private var agentMark: String { readerTreatment ? "  Agent" : "  AGENT" }
}
