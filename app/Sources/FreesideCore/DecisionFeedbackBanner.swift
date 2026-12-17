import SwiftUI

struct DecisionFeedbackBanner: View {
    let feedback: DecisionFeedbackModel
    let onView: (String) -> Void
    var placement = StandingNoticePlacement.window

    var body: some View {
        if let conclusion = feedback.conclusion {
            HStack(alignment: .firstTextBaseline, spacing: 10) {
                Image(systemName: "checkmark")
                    .foregroundStyle(Color.diffAdd)
                    .accessibilityHidden(true)
                Text("\(conclusion.actionLabel) applied")
                    .foregroundStyle(Color.ink)
                    .fixedSize(horizontal: false, vertical: true)
                    .frame(maxWidth: .infinity, alignment: .leading)
                if conclusion.hasQueryableItem {
                    Button {
                        onView(conclusion.itemID)
                    } label: {
                        ReaderLink(title: Text("View")).readerTapTarget()
                    }
                    .buttonStyle(.plain)
                    .freesideFocusRing(cornerRadius: 4, outset: 4)
                }
            }
            .font(FreesideFont.readerHeading)
            .padding(.horizontal, 14)
            .padding(.vertical, 11)
            .background(Color.neutralWash, in: RoundedRectangle(cornerRadius: ReaderScale.blockRadius))
            .accessibilityElement(children: .contain)
            .standingNoticeInset(placement)
            .readerTreatment()
        }
    }
}
