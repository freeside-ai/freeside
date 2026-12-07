import FreesideAPI
import Testing

@testable import FreesideModel

@Suite struct CommandRefusalTests {
    private func refusal(
        _ reason: Components.Schemas.CommandRequestRejectionReason?
    ) -> Operations.submitCommand.Output.BadRequest {
        .init(body: .json(.init(message: "refused", reason: reason)))
    }

    @Test func onlyAnUnservedKindReadsAsTheUpdatePrompt() {
        #expect(CommandRefusal.message(refusal(.unknown_command_kind), otherwise: "x") == CommandRefusal.unservedKind)
        #expect(CommandRefusal.message(refusal(nil), otherwise: "x") == "x")
        #expect(CommandRefusal.message(refusal(.unknown), otherwise: "x") == "x")
    }
}
