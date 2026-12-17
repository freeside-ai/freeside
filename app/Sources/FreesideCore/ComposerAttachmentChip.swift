import CoreGraphics
import FreesideModel
import SwiftUI

struct ComposerAttachmentChip: View {
    let attachment: DraftAttachment
    let thumbnail: CGImage?
    let onRemove: () -> Void

    static func size(_ bytes: Int) -> String {
        ByteCountFormatter.string(fromByteCount: Int64(bytes), countStyle: .file)
    }

    var body: some View {
        HStack(spacing: 6) {
            Group {
                if let thumbnail {
                    Image(decorative: thumbnail, scale: 1)
                        .resizable()
                        .scaledToFill()
                        .frame(width: 18, height: 18)
                        .clipShape(RoundedRectangle(cornerRadius: 3))
                } else {
                    Image(systemName: "doc")
                        .font(.system(size: 11))
                        .foregroundStyle(Color.inkDim)
                        .frame(width: 18, height: 18)
                }
            }
            .accessibilityHidden(true)
            Text(attachment.name)
                .font(FreesideFont.readerContext)
                .foregroundStyle(Color.ink)
                .lineLimit(1)
                .truncationMode(.middle)
            Text(Self.size(attachment.sizeBytes))
                .font(FreesideFont.readerContext)
                .foregroundStyle(Color.inkDim)
                .lineLimit(1)
                .fixedSize()
            ComposerRemoveButton(name: attachment.name, action: onRemove)
        }
        .padding(.leading, 8)
        .background(Color.ground3, in: RoundedRectangle(cornerRadius: 8))
        .accessibilityElement(children: .contain)
        .accessibilityLabel("\(attachment.name), \(Self.size(attachment.sizeBytes))")
    }
}

struct ComposerFolderChip: View {
    let name: String
    let fileCount: Int
    let totalBytes: Int
    let onRemove: () -> Void

    private var facts: String {
        "\(fileCount.formatted()) \(fileCount == 1 ? "file" : "files") · \(ComposerAttachmentChip.size(totalBytes))"
    }

    var body: some View {
        HStack(spacing: 6) {
            Image(systemName: "folder")
                .font(.system(size: 11))
                .foregroundStyle(Color.inkDim)
                .frame(width: 18, height: 18)
                .accessibilityHidden(true)
            Text(name)
                .font(FreesideFont.readerContext)
                .foregroundStyle(Color.ink)
                .lineLimit(1)
                .truncationMode(.middle)
                .layoutPriority(1)
            Text(facts)
                .font(FreesideFont.readerContext)
                .foregroundStyle(Color.inkDim)
                .lineLimit(1)
            ComposerRemoveButton(name: name, action: onRemove)
        }
        .padding(.leading, 8)
        .background(Color.ground3, in: RoundedRectangle(cornerRadius: 8))
        .accessibilityElement(children: .contain)
        .accessibilityLabel("Folder \(name), \(facts)")
    }
}

private struct ComposerRemoveButton: View {
    let name: String
    let action: () -> Void

    private static var side: CGFloat {
        #if os(iOS)
            44
        #else
            28
        #endif
    }

    var body: some View {
        Button(action: action) {
            Image(systemName: "xmark")
                .font(.system(size: 10, weight: .semibold))
                .foregroundStyle(Color.inkDim)
                .frame(width: Self.side, height: Self.side)
                .contentShape(Rectangle())
        }
        .buttonStyle(.plain)
        .freesideFocusRing(cornerRadius: 6, outset: 0)
        .accessibilityLabel("Remove \(name)")
    }
}
