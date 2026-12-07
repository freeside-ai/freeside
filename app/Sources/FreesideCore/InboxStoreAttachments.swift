import ObjectiveC

private nonisolated(unsafe) var attachmentLoaderKey: UInt8 = 0

extension InboxStore {
    public var attachments: AttachmentLoader {
        if let loader = objc_getAssociatedObject(self, &attachmentLoaderKey) as? AttachmentLoader {
            return loader
        }
        let loader = AttachmentLoader(client: client)
        objc_setAssociatedObject(self, &attachmentLoaderKey, loader, .OBJC_ASSOCIATION_RETAIN_NONATOMIC)
        return loader
    }
}
