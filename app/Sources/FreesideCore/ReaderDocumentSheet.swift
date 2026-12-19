import SwiftUI

struct ReaderDocumentHeader: View {
    let title: String
    var context: String? = nil

    var body: some View {
        VStack(alignment: .leading, spacing: 4) {
            Text(title)
                .font(FreesideFont.readerTitle)
                .foregroundStyle(Color.ink)
                .fixedSize(horizontal: false, vertical: true)
                .accessibilityAddTraits(.isHeader)
            if let context {
                Text(context)
                    .font(FreesideFont.readerContext)
                    .foregroundStyle(Color.inkDim)
                    .fixedSize(horizontal: false, vertical: true)
            }
        }
        .frame(maxWidth: .infinity, alignment: .leading)
        .textSelection(.enabled)
    }
}

struct ReaderDocumentSheet<Content: View>: View {
    enum Reading {
        case scrolling
        case filling
        case still
    }

    let title: String
    var context: String? = nil
    var reading = Reading.scrolling
    @ViewBuilder let content: Content
    @Environment(\.dismiss) private var dismiss

    var body: some View {
        switch reading {
        case .scrolling:
            framed(SpecApprovalReaderViewport(inset: ReaderSheetScale.inset) { content })
                .modifier(ReaderDocumentPresentation())
        case .filling:
            framed(content.frame(maxWidth: .infinity, maxHeight: .infinity))
                .modifier(ReaderDocumentPresentation())
        case .still:
            framed(
                content
                    .padding(ReaderSheetScale.inset)
                    .frame(maxWidth: .infinity, alignment: .topLeading))
        }
    }

    private var header: some View {
        ReaderDocumentHeader(title: title, context: context)
            .padding(.horizontal, ReaderSheetScale.inset)
            .padding(.top, ReaderSheetScale.inset)
            .padding(.bottom, 14)
    }

    private func framed(_ reading: some View) -> some View {
        VStack(spacing: 0) {
            if self.reading == .still {
                header
            } else {
                ViewThatFits(in: .vertical) {
                    header.fixedSize(horizontal: false, vertical: true)
                    ScrollView(.vertical) { header }
                }
            }
            ReaderRule()
            reading
            ReaderRule()
            FreesideSheetActionRow.done { dismiss() }
        }
        .background(Color.ground)
        .readerTreatment()
    }
}

private struct ReaderDocumentPresentation: ViewModifier {
    @Environment(\.sheetPresenterSize) private var presenterSize

    func body(content: Content) -> some View {
        #if os(macOS)
            content
                .frame(
                    width: ReaderSheetScale.width(
                        ReaderSheetScale.writingWidth, presenterWidth: presenterSize?.width)
                )
                .frame(minHeight: 420, idealHeight: 640)
        #else
            content.freesideSheetPresentation()
        #endif
    }
}
