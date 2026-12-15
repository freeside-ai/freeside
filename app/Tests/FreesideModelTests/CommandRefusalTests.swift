import FreesideAPI
import Testing

@testable import FreesideModel

@Suite struct CommandRefusalTests {
    private func refusal(
        _ reason: Components.Schemas.CommandRequestRejectionReason?, message: String = "refused"
    ) -> Operations.submitCommand.Output.BadRequest {
        .init(body: .json(.init(message: message, reason: reason)))
    }

    @Test func onlyAnUnservedKindReadsAsTheUpdatePrompt() {
        #expect(CommandRefusal.message(refusal(.unknown_command_kind), otherwise: "x") == CommandRefusal.unservedKind)
        #expect(CommandRefusal.message(refusal(nil), otherwise: "x") == "x")
        #expect(CommandRefusal.message(refusal(.unknown), otherwise: "x") == "x")
    }

    @Test func aDecisionRefusalShowsTheDaemonsMessageOrFallsBackWhenBlank() {
        #expect(
            CommandRefusal.decisionMessage(refusal(.unknown_command_kind), otherwise: "x")
                == CommandRefusal.unservedKind)
        #expect(CommandRefusal.decisionMessage(refusal(nil, message: " refused\n"), otherwise: "x") == "refused")
        #expect(CommandRefusal.decisionMessage(refusal(.unknown), otherwise: "x") == "refused")
        #expect(CommandRefusal.decisionMessage(refusal(nil, message: "  "), otherwise: "x") == "x")
    }
}
