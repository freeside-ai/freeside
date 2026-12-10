package enum ShortIdentifier {
    private static let digestPrefix = "sha256:"
    private static let kindPrefixes = ["run-", "campaign-", "task-"]
    private static let maxDigestCharacters = 12

    package static func short(_ identifier: String) -> String {
        if identifier.hasPrefix(digestPrefix) {
            let hex = identifier.dropFirst(digestPrefix.count)
            return hex.count > maxDigestCharacters ? "\(digestPrefix)\(hex.prefix(maxDigestCharacters))…" : identifier
        }
        guard identifier.count > 24 else { return identifier }
        for prefix in kindPrefixes where identifier.hasPrefix(prefix) {
            return "\(prefix)\(identifier.dropFirst(prefix.count).prefix(8))…"
        }
        return identifier
    }
}
