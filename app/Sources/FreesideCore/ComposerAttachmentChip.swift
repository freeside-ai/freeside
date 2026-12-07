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
                .font(FreesideFont.trailingSummary)
                .foregroundStyle(Color.ink)
                .lineLimit(1)
                .truncationMode(.middle)
            Text(Self.size(attachment.sizeBytes))
                .font(FreesideFont.trailingSummary)
                .foregroundStyle(Color.inkDim)
                .lineLimit(1)
                .fixedSize()
            Button(action: onRemove) {
                Image(systemName: "xmark")
                    .font(.system(size: 9, weight: .semibold))
                    .foregroundStyle(Color.inkDim)
                    .frame(width: 14, height: 14)
                    .contentShape(Rectangle())
            }
            .buttonStyle(.plain)
            .accessibilityLabel("Remove \(attachment.name)")
        }
        .padding(.vertical, 3)
        .padding(.leading, 4)
        .padding(.trailing, 8)
        .composerPill(isActive: false)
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
                .font(FreesideFont.trailingSummary)
                .foregroundStyle(Color.ink)
                .lineLimit(1)
                .truncationMode(.middle)
                .layoutPriority(1)
            Text(facts)
                .font(FreesideFont.trailingSummary)
                .foregroundStyle(Color.inkDim)
                .lineLimit(1)
            Button(action: onRemove) {
                Image(systemName: "xmark")
                    .font(.system(size: 9, weight: .semibold))
                    .foregroundStyle(Color.inkDim)
                    .frame(width: 14, height: 14)
                    .contentShape(Rectangle())
            }
            .buttonStyle(.plain)
            .accessibilityLabel("Remove \(name)")
        }
        .padding(.vertical, 3)
        .padding(.leading, 4)
        .padding(.trailing, 8)
        .composerPill(isActive: false)
        .accessibilityElement(children: .contain)
        .accessibilityLabel("Folder \(name), \(facts)")
    }
}
