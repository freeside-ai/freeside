package enum ShortIdentifier {
    private static let digestPrefix = "sha256:"
    private static let kindPrefixes = ["run-", "campaign-", "task-"]

    package static func short(_ identifier: String) -> String {
        if identifier.hasPrefix(digestPrefix) {
            let hex = identifier.dropFirst(digestPrefix.count)
            return hex.count > 12 ? "\(digestPrefix)\(hex.prefix(12))…" : identifier
        }
        guard identifier.count > 24 else { return identifier }
        for prefix in kindPrefixes where identifier.hasPrefix(prefix) {
            return "\(prefix)\(identifier.dropFirst(prefix.count).prefix(8))…"
        }
        return identifier
    }
}
