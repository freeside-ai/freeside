import SwiftUI

#if os(macOS)
    import AppKit
#endif

enum ReaderDocumentScale {
    static let preferredWidth: CGFloat = 720
    static let minimumWidth: CGFloat = 380
    static let parentMargin: CGFloat = 20
    static let inset: CGFloat = 20

    static func width(parentWidth: CGFloat?) -> CGFloat {
        guard let parentWidth else { return preferredWidth }
        return min(preferredWidth, max(minimumWidth, parentWidth - 2 * parentMargin))
    }
}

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
            framed(SpecApprovalReaderViewport(inset: ReaderDocumentScale.inset) { content })
                .modifier(ReaderDocumentPresentation())
        case .filling:
            framed(content.frame(maxWidth: .infinity, maxHeight: .infinity))
                .modifier(ReaderDocumentPresentation())
        case .still:
            framed(
                content
                    .padding(ReaderDocumentScale.inset)
                    .frame(maxWidth: .infinity, alignment: .topLeading))
        }
    }

    private var header: some View {
        ReaderDocumentHeader(title: title, context: context)
            .padding(.horizontal, ReaderDocumentScale.inset)
            .padding(.top, ReaderDocumentScale.inset)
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
    #if os(macOS)
        @State private var parentWidth: CGFloat?
    #endif

    func body(content: Content) -> some View {
        #if os(macOS)
            content
                .frame(width: ReaderDocumentScale.width(parentWidth: parentWidth))
                .frame(minHeight: 420, idealHeight: 640)
                .background { SheetParentWidthReader(width: $parentWidth) }
        #else
            content.freesideSheetPresentation()
        #endif
    }
}

#if os(macOS)
    private struct SheetParentWidthReader: NSViewRepresentable {
        @Binding var width: CGFloat?

        func makeNSView(context: Context) -> SheetParentWidthView {
            let view = SheetParentWidthView()
            view.report = { width = $0 }
            return view
        }

        func updateNSView(_ view: SheetParentWidthView, context: Context) {
            view.report = { width = $0 }
        }
    }

    private final class SheetParentWidthView: NSView {
        var report: ((CGFloat) -> Void)?
        private var observation: NSObjectProtocol?

        override func viewDidMoveToWindow() {
            super.viewDidMoveToWindow()
            observation.map(NotificationCenter.default.removeObserver)
            observation = nil
            guard window != nil else { return }
            observation = NotificationCenter.default.addObserver(
                forName: NSWindow.didResizeNotification, object: nil, queue: .main
            ) { [weak self] note in
                let resized = (note.object as? NSWindow).map(ObjectIdentifier.init)
                MainActor.assumeIsolated {
                    guard let self, let parent = self.window?.sheetParent, resized == ObjectIdentifier(parent)
                    else { return }
                    self.measure()
                }
            }
            measure()
            DispatchQueue.main.async { [weak self] in self?.measure() }
        }

        private func measure() {
            guard let parent = window?.sheetParent else { return }
            report?(parent.contentLayoutRect.width)
        }
    }
#endif
