#if os(macOS)
    import AppKit
    import SwiftUI

    struct TaskPromptEditor: NSViewRepresentable {
        @Binding var text: String
        let history: [String]?
        let browse: TaskPromptBrowseState
        var fieldLabel = "Work to do"
        var textFont: NSFont?
        var onSubmit: (() -> Bool)?
        var contentHeight: Binding<CGFloat>?
        var onAttach: ((ComposerAttachmentIntake.Pasted) -> Void)?
        var isFocused: Binding<Bool>?
        @Environment(\.isEnabled) private var isEnabled

        static var font: NSFont {
            _ = FreesideFont.registration
            return NSFont(name: "FreesideSerif-Regular", size: FreesideFont.statementSize)
                ?? .systemFont(ofSize: FreesideFont.statementSize)
        }

        static func height(lines: Int, font: NSFont = TaskPromptEditor.font) -> CGFloat {
            CGFloat(lines) * NSLayoutManager().defaultLineHeight(for: font)
        }

        func makeNSView(context: Context) -> NSScrollView {
            let scroll = NSScrollView()
            scroll.drawsBackground = false
            scroll.hasVerticalScroller = true
            let editor = PromptTextView(frame: .zero)
            editor.isRichText = false
            editor.allowsUndo = true
            editor.drawsBackground = false
            editor.isVerticallyResizable = true
            editor.isHorizontallyResizable = false
            editor.autoresizingMask = [.width]
            editor.textContainer?.widthTracksTextView = true
            editor.textContainer?.containerSize = NSSize(width: 0, height: CGFloat.greatestFiniteMagnitude)
            editor.textContainerInset = .zero
            scroll.documentView = editor
            updateNSView(scroll, context: context)
            return scroll
        }

        func updateNSView(_ scroll: NSScrollView, context: Context) {
            guard let editor = scroll.documentView as? PromptTextView else { return }
            editor.onEdit = { text = $0 }
            editor.browse = browse
            editor.history = history ?? []
            editor.onSubmit = onSubmit
            editor.onAttach = onAttach
            editor.onFocusChange = isFocused.map { binding in
                { focused in DispatchQueue.main.async { binding.wrappedValue = focused } }
            }
            editor.setAccessibilityLabel(fieldLabel)
            editor.setAccessibilityHelp(
                (onSubmit == nil ? "" : "Return submits and Shift-Return starts a new line. ")
                    + (history == nil
                        ? "" : "Press Up on the first line to recall recent prompts. Down restores your draft."))
            editor.onContentHeightChange = contentHeight.map { binding in
                { height in DispatchQueue.main.async { binding.wrappedValue = height } }
            }
            editor.isEditable = isEnabled
            editor.isSelectable = isEnabled
            editor.font = textFont ?? Self.font
            editor.textColor = NSColor(Color.ink)
            editor.insertionPointColor = NSColor(Color.ink)
            if editor.string != text {
                editor.undoManager?.removeAllActions()
                editor.string = text
                editor.browse.edited()
            }
            editor.reportContentHeight()
        }
    }

    final class PromptTextView: NSTextView {
        var history: [String] = []
        var browse = TaskPromptBrowseState()
        var onEdit: ((String) -> Void)?
        var onSubmit: (() -> Bool)?
        var onContentHeightChange: ((CGFloat) -> Void)?
        var onAttach: ((ComposerAttachmentIntake.Pasted) -> Void)?
        var onFocusChange: ((Bool) -> Void)?
        private var isRecalling = false
        private var reportedHeight: CGFloat?

        override func didChangeText() {
            super.didChangeText()
            if !isRecalling { browse.edited() }
            onEdit?(string)
            reportContentHeight()
        }

        override func becomeFirstResponder() -> Bool {
            let became = super.becomeFirstResponder()
            if became { onFocusChange?(true) }
            return became
        }

        override func resignFirstResponder() -> Bool {
            let resigned = super.resignFirstResponder()
            if resigned { onFocusChange?(false) }
            return resigned
        }

        override func setFrameSize(_ newSize: NSSize) {
            super.setFrameSize(newSize)
            reportContentHeight()
        }

        func reportContentHeight() {
            guard let onContentHeightChange, let layoutManager, let textContainer else { return }
            layoutManager.ensureLayout(for: textContainer)
            let height = ceil(layoutManager.usedRect(for: textContainer).height + 2 * textContainerInset.height)
            guard height != reportedHeight else { return }
            reportedHeight = height
            onContentHeightChange(height)
        }

        override func keyDown(with event: NSEvent) {
            let modifiers = event.modifierFlags.intersection([.shift, .control, .option, .command])
            if onSubmit != nil, event.keyCode == 36 || event.keyCode == 76, modifiers.isEmpty, !hasMarkedText() {
                _ = onSubmit?()
                return
            }
            guard isEditable, modifiers.isEmpty, selectedRange().length == 0, !hasMarkedText(),
                event.keyCode == 126 || event.keyCode == 125
            else {
                super.keyDown(with: event)
                return
            }
            let replacement: String?
            if event.keyCode == 126, browse.isBrowsing || isOnFirstVisualLine {
                replacement = browse.up(from: string, history: history)
            } else if event.keyCode == 125 {
                replacement = browse.down()
            } else {
                replacement = nil
            }
            guard let replacement else {
                super.keyDown(with: event)
                return
            }
            breakUndoCoalescing()
            isRecalling = true
            insertText(replacement, replacementRange: NSRange(location: 0, length: (string as NSString).length))
            isRecalling = false
            breakUndoCoalescing()
            setSelectedRange(NSRange(location: 0, length: 0))
            scrollRangeToVisible(selectedRange())
            NSAccessibility.post(element: self, notification: .valueChanged)
        }

        override func accessibilityCustomActions() -> [NSAccessibilityCustomAction]? {
            guard onSubmit != nil else { return super.accessibilityCustomActions() }
            return [
                NSAccessibilityCustomAction(name: "Submit") { [weak self] in
                    self?.onSubmit?() ?? false
                }
            ]
        }

        static func attachment(
            from pasteboard: some PasteboardContents, textWins: Bool = true
        ) -> ComposerAttachmentIntake.Pasted? {
            let urls =
                pasteboard.readObjects(forClasses: [NSURL.self], options: [.urlReadingFileURLsOnly: true])
                as? [URL] ?? []
            if !urls.isEmpty { return .files(urls) }
            if textWins, pasteboard.string(forType: .string) != nil { return nil }
            for type in [NSPasteboard.PasteboardType.png, .tiff] {
                if let data = pasteboard.data(forType: type) { return .image(data) }
            }
            return nil
        }

        override func paste(_ sender: Any?) {
            if let onAttach, isEditable, let pasted = Self.attachment(from: NSPasteboard.general) {
                onAttach(pasted)
            } else {
                super.paste(sender)
            }
        }

        override var readablePasteboardTypes: [NSPasteboard.PasteboardType] {
            onAttach == nil ? super.readablePasteboardTypes : super.readablePasteboardTypes + [.fileURL, .png, .tiff]
        }

        override var acceptableDragTypes: [NSPasteboard.PasteboardType] {
            onAttach == nil ? super.acceptableDragTypes : super.acceptableDragTypes + [.fileURL, .png, .tiff]
        }

        override func draggingEntered(_ sender: any NSDraggingInfo) -> NSDragOperation {
            onAttach != nil && isEditable && Self.attachment(from: sender.draggingPasteboard, textWins: false) != nil
                ? .copy : super.draggingEntered(sender)
        }

        override func draggingUpdated(_ sender: any NSDraggingInfo) -> NSDragOperation {
            onAttach != nil && isEditable && Self.attachment(from: sender.draggingPasteboard, textWins: false) != nil
                ? .copy : super.draggingUpdated(sender)
        }

        override func performDragOperation(_ sender: any NSDraggingInfo) -> Bool {
            guard let onAttach, isEditable,
                let pasted = Self.attachment(from: sender.draggingPasteboard, textWins: false)
            else {
                return super.performDragOperation(sender)
            }
            onAttach(pasted)
            return true
        }

        var isOnFirstVisualLine: Bool {
            guard !string.isEmpty else { return true }
            guard let layoutManager, let textContainer else { return false }
            layoutManager.ensureLayout(for: textContainer)
            let location = selectedRange().location
            if location == (string as NSString).length, string.hasSuffix("\n") { return false }
            let character = min(location, (string as NSString).length - 1)
            let glyph = layoutManager.glyphIndexForCharacter(at: character)
            var first = NSRange()
            _ = layoutManager.lineFragmentRect(forGlyphAt: 0, effectiveRange: &first)
            return NSLocationInRange(glyph, first)
        }
    }

    protocol PasteboardContents {
        func readObjects(forClasses: [AnyClass], options: [NSPasteboard.ReadingOptionKey: Any]?) -> [Any]?
        func string(forType: NSPasteboard.PasteboardType) -> String?
        func data(forType: NSPasteboard.PasteboardType) -> Data?
    }

    extension NSPasteboard: PasteboardContents {}
#endif
