import CoreGraphics
import Foundation
import FreesideAPI
import FreesideModel
import ImageIO
import UniformTypeIdentifiers

enum ComposerAttachmentIntake {
    enum Item: Equatable, Sendable {
        case attachment(name: String, claimedMediaType: String?, bytes: Data)
        case folder(name: String, files: [FolderFile], skippedLinks: [String])
        case repositoryPath(String)
        case refused(String)
    }

    enum Pasted: Equatable {
        case files([URL])
        case image(Data)
    }

    enum ImageOrigin: Sendable {
        case pasted
        case photo

        var baseName: String {
            switch self {
            case .pasted: "Pasted image"
            case .photo: "Photo"
            }
        }
    }

    static func file(
        at url: URL, repository: String?, held: TaskAttachmentDraft.Usage, takesFolders: Bool = true
    ) -> Item {
        let accessing = url.startAccessingSecurityScopedResource()
        defer { if accessing { url.stopAccessingSecurityScopedResource() } }
        let name = url.lastPathComponent
        let values = try? url.resourceValues(forKeys: [
            .isDirectoryKey, .isPackageKey, .fileSizeKey, .contentTypeKey,
        ])
        if values?.isPackage == true {
            return .refused("\(name) is a package, such as an app or a document bundle, and can't be attached.")
        }
        if values?.isDirectory == true {
            guard takesFolders else { return .refused(noFoldersSentence(name)) }
            #if os(macOS)
                return ComposerFolderIntake.item(at: url, repository: repository, held: held)
            #else
                return .refused("\(name) is a folder. Folders attach on the Mac.")
            #endif
        }
        if let size = values?.fileSize,
            let refusal = TaskAttachmentDraft.oversizedFileRefusal(name: name, sizeBytes: size)
        {
            return .refused(refusal)
        }
        guard let bytes = try? Data(contentsOf: url) else {
            return .refused("\(name) couldn't be read.")
        }
        return .attachment(name: name, claimedMediaType: claim(for: url, values?.contentType), bytes: bytes)
    }

    static func files(
        at urls: [URL], repository: String?, held: TaskAttachmentDraft.Usage, takesFolders: Bool = true
    ) -> [Item] {
        var held = held
        return urls.map { url in
            let item = file(at: url, repository: repository, held: held, takesFolders: takesFolders)
            held = taking(item, held)
            return item
        }
    }

    static func taking(_ item: Item, _ held: TaskAttachmentDraft.Usage) -> TaskAttachmentDraft.Usage {
        switch item {
        case .attachment(_, _, let bytes):
            TaskAttachmentDraft.Usage(count: held.count + 1, bytes: held.bytes + bytes.count)
        case .folder(_, let files, _):
            TaskAttachmentDraft.Usage(
                count: held.count + files.count, bytes: held.bytes + files.reduce(0) { $0 + $1.bytes.count })
        case .repositoryPath, .refused:
            held
        }
    }

    static func noFoldersSentence(_ name: String) -> String {
        "\(name) is a folder. A message attaches files, not folders."
    }

    static func skippedLinksSentence(folder: String, links: [String]) -> String? {
        guard let first = links.first else { return nil }
        let count = links.count == 1 ? "1 symbolic link wasn't" : "\(links.count) symbolic links weren't"
        return "\(folder): \(count) attached, such as \(first)."
    }

    static func claim(for url: URL, _ contentType: UTType?) -> String? {
        guard let type = contentType ?? UTType(filenameExtension: url.pathExtension) else { return nil }
        return type.preferredMIMEType ?? (type.conforms(to: .text) ? "text/plain" : nil)
    }

    static func image(_ bytes: Data, origin: ImageOrigin) -> Item {
        var bytes = bytes
        var mediaType = TaskAttachmentLimits.sniff(bytes)
        if mediaType == .application_sol_octet_hyphen_stream {
            let target: UTType = origin == .photo ? .jpeg : .png
            guard let encoded = reencode(bytes, as: target) else {
                return .refused("The \(origin == .photo ? "photo" : "pasted image") couldn't be read as an image.")
            }
            bytes = encoded
            mediaType = TaskAttachmentLimits.sniff(bytes)
        }
        let ext: String
        switch mediaType {
        case .image_sol_png: ext = "png"
        case .image_sol_jpeg: ext = "jpg"
        case .image_sol_gif: ext = "gif"
        case .image_sol_webp: ext = "webp"
        case .application_sol_octet_hyphen_stream: ext = "bin"
        case .unknown: ext = "bin"
        }
        return .attachment(name: "\(origin.baseName).\(ext)", claimedMediaType: mediaType.rawValue, bytes: bytes)
    }

    static func reencode(_ bytes: Data, as type: UTType) -> Data? {
        guard let source = CGImageSourceCreateWithData(bytes as CFData, nil),
            CGImageSourceGetCount(source) > 0
        else { return nil }
        let output = NSMutableData()
        guard
            let destination = CGImageDestinationCreateWithData(
                output as CFMutableData, type.identifier as CFString, 1, nil)
        else { return nil }
        var options: [CFString: Any] = [kCGImageMetadataShouldExcludeGPS: true]
        if type == .jpeg { options[kCGImageDestinationLossyCompressionQuality] = 0.9 }
        CGImageDestinationAddImageFromSource(destination, source, 0, options as CFDictionary)
        guard CGImageDestinationFinalize(destination) else { return nil }
        return output as Data
    }

    static func items(
        from providers: [NSItemProvider], origin: ImageOrigin, repository: String?, held: TaskAttachmentDraft.Usage,
        takesFolders: Bool = true
    ) async -> [Item] {
        var items: [Item] = []
        var held = held
        for provider in providers {
            let hasImage = provider.hasItemConformingToTypeIdentifier(UTType.image.identifier)
            if provider.hasItemConformingToTypeIdentifier(UTType.fileURL.identifier),
                let url = await fileURL(from: provider), !hasImage || isReadable(url)
            {
                let item = file(at: url, repository: repository, held: held, takesFolders: takesFolders)
                held = taking(item, held)
                items.append(item)
            } else if hasImage {
                if let data = await data(from: provider, type: .image) {
                    items.append(image(data, origin: origin))
                } else {
                    items.append(.refused("The \(origin == .photo ? "photo" : "image") couldn't be read."))
                }
            }
        }
        return items
    }

    private static func isReadable(_ url: URL) -> Bool {
        let accessing = url.startAccessingSecurityScopedResource()
        defer { if accessing { url.stopAccessingSecurityScopedResource() } }
        return FileManager.default.isReadableFile(atPath: url.path)
    }

    private static func fileURL(from provider: NSItemProvider) async -> URL? {
        await withCheckedContinuation { continuation in
            _ = provider.loadObject(ofClass: URL.self) { url, _ in
                continuation.resume(returning: url?.isFileURL == true ? url : nil)
            }
        }
    }

    private static func data(from provider: NSItemProvider, type: UTType) async -> Data? {
        await withCheckedContinuation { continuation in
            _ = provider.loadDataRepresentation(forTypeIdentifier: type.identifier) { data, _ in
                continuation.resume(returning: data)
            }
        }
    }

    static func thumbnail(_ bytes: Data, maxPixels: Int = 96) -> CGImage? {
        guard let source = CGImageSourceCreateWithData(bytes as CFData, nil) else { return nil }
        let options: [CFString: Any] = [
            kCGImageSourceCreateThumbnailFromImageAlways: true,
            kCGImageSourceCreateThumbnailWithTransform: true,
            kCGImageSourceThumbnailMaxPixelSize: maxPixels,
        ]
        return CGImageSourceCreateThumbnailAtIndex(source, 0, options as CFDictionary)
    }
}
