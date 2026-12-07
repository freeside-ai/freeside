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

    static let unservedKind =
        "This daemon doesn't support this command yet. Update the daemon to use it; nothing was changed."
}
