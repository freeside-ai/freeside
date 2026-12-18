import FreesideAPI

enum CommandRefusal {
    static func message(
        _ refusal: Operations.submitCommand.Output.BadRequest, otherwise fallback: String
    ) -> String {
        guard let rejection = try? refusal.body.json, rejection.reason == .unknown_command_kind else {
            return fallback
        }
        return unservedKind
    }

    static func decisionMessage(
        _ refusal: Operations.submitCommand.Output.BadRequest, otherwise fallback: String
    ) -> String {
        guard let rejection = try? refusal.body.json else { return fallback }
        if rejection.reason == .unknown_command_kind { return unservedKind }
        let message = rejection.message.trimmingCharacters(in: .whitespacesAndNewlines)
        return message.isEmpty ? fallback : message
    }

    static func retryMessage(
        _ refusal: Operations.submitCommand.Output.BadRequest, otherwise fallback: String
    ) -> String {
        guard let rejection = try? refusal.body.json else { return fallback }
        if rejection.reason == .unknown_command_kind { return "\(unservedReason)." }
        let message = rejection.message.trimmingCharacters(in: .whitespacesAndNewlines.union(.init(charactersIn: ".")))
        return message.isEmpty ? fallback : "The daemon refused the retry: \(message)."
    }

    private static let unservedReason =
        "This daemon doesn't support this command yet. Update the daemon to use it"
    static let unservedKind = "\(unservedReason); nothing was changed."
}
