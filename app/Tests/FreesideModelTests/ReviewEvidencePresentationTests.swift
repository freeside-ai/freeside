import Foundation
import FreesideAPI
import Testing

@testable import FreesideModel

@Suite struct ReviewEvidencePresentationTests {
    private func read(_ events: String = "", result: String? = #"{"findings":[]}"#) -> ReviewEvidencePresentation {
        .init(events: Array(events.utf8), result: result.map { Array($0.utf8) }, exitStatus: 0, provider: nil)
    }

    @Test func cleanResultIsOnlyAReviewerClaim() {
        let value = read()
        #expect(value.conclusion == .noFindings)
        #expect(value.explanation == nil)
        #expect(value.terminalState == nil)
        #expect(value.entries.isEmpty)
        #expect(value.exitStatus == 0)
    }

    @Test func structuredFinalResultDoesNotInventAnExplanation() {
        let value = read(
            #"{"type":"item.completed","item":{"id":"1","type":"agent_message","text":"{\"findings\":[]}"}}"#)
        #expect(value.conclusion == .noFindings)
        #expect(value.explanation == nil)
        #expect(value.messageCount == 1)
        #expect(value.entries[0].text == "The reviewer reported no findings in this message.")
    }

    @Test func absentAndUnreadableResultsAreNeverClean() {
        #expect(read(result: nil).conclusion == .absent)
        #expect(read(result: "").conclusion == .absent)
        for result in [" ", "not JSON", "{}", "null", #"{"findings":null}"#, #"{"findings":[],"extra":true}"#] {
            #expect(read(result: result).conclusion == .unreadable)
        }
    }

    @Test func duplicateKeysCannotBecomeReadableClaims() {
        for result in [
            #"{"findings":[],"findings":null}"#,
            #"{"findings":[],"find\u0069ngs":[{"severity":"P1","location":{"path":"a","whole_file":true},"explanation":"gap"}]}"#,
            #"{"findings":[{"severity":"P1","severity":"P2","location":{"path":"a","whole_file":true},"explanation":"gap"}]}"#,
            #"{"findings":[{"severity":"P1","location":{"path":"a","whole_file":true,"whole_file":false},"explanation":"gap"}]}"#,
        ] {
            #expect(read(result: result).conclusion == .unreadable)
        }
        let event = #"{"type":"turn.completed","type":"turn.failed"}"#
        let value = read(event)
        #expect(value.terminalState == nil)
        #expect(value.entries.first?.text == event)
        #expect(value.entries.first?.kind == .diagnostic)
        #expect(
            read(
                #"{"type":"item.completed","item":{"type":"agent_message","text":"A quoted \"key\": is prose, {not an object}."}}"#
            ).messageCount == 1)
    }

    @Test func findingsPreserveSeverityLocationAndExplanation() throws {
        let round = RunFixtures.reviewRound(.completed, findings: true, availability: .available)
        let evidence = RunFixtures.reviewEvidence(runID: RunFixtures.activeRunID, round: round)
        let value = ReviewEvidencePresentation(
            events: Array(evidence.events!.data), result: Array(evidence.result!.data),
            exitStatus: evidence.exit_status,
            provider: nil
        )
        guard case .findings(let findings) = value.conclusion else {
            Issue.record("Expected the fixture’s three findings")
            return
        }
        #expect(findings.count == 3)
        #expect(findings[0].severity == "P1")
        #expect(findings[0].location.path == "Sources/Cache.swift")
        #expect(findings[0].location.startLine == 42)
        #expect(findings[0].location.endLine == 45)
        #expect(findings[0].explanation.contains("failed write"))
        #expect(findings[2].location.label == "README.md · Whole file")
        #expect(value.commandCount == 1)
        #expect(value.messageCount == 1)
        #expect(value.explanation?.contains("did not run the tests") == true)
    }

    @Test func unsupportedFindingShapesAreUnreadable() {
        for location in [
            #"{"path":"a","whole_file":false}"#,
            #"{"path":"a","whole_file":1}"#,
            #"{"path":"a","start_line":0,"end_line":1}"#,
            #"{"path":"a","start_line":2,"end_line":1}"#,
            #"{"path":"a","start_line":true,"end_line":1}"#,
            #"{"path":"a","start_line":1}"#,
            #"{"path":"a","whole_file":true,"start_line":1,"end_line":1}"#,
        ] {
            #expect(
                read(result: "{\"findings\":[{\"severity\":\"P1\",\"location\":\(location),\"explanation\":\"gap\"}]}")
                    .conclusion == .unreadable)
        }
        #expect(
            read(
                result:
                    #"{"findings":[{"severity":"high","location":{"path":"a","whole_file":true},"explanation":"gap"}]}"#
            ).conclusion == .unreadable)
    }

    @Test func itemUpdatesCollapseAndKeepCommandDetails() throws {
        let value = read(
            """
            {"type":"item.started","item":{"id":"1","type":"command_execution","command":"git diff","status":"in_progress"}}
            {"type":"item.updated","item":{"id":"1","type":"command_execution","command":"git diff","aggregated_output":"partial"}}
            {"type":"item.completed","item":{"id":"1","type":"command_execution","command":"git diff","aggregated_output":"first\\nsecond","exit_code":1,"status":"completed"}}
            {"type":"item.completed","item":{"id":"2","type":"agent_message","text":"I inspected the diff.\\nI could not run tests."}}
            """)
        #expect(value.entries.count == 2)
        #expect(value.commandCount == 1)
        #expect(value.messageCount == 1)
        let command = try #require(value.entries.first)
        #expect(command.command == "git diff")
        #expect(command.text == "first\nsecond")
        #expect(command.exitCode == 1)
        #expect(command.status == "completed")
        #expect(value.explanation == "I inspected the diff.\nI could not run tests.")
        #expect(value.terminalState == nil)
    }

    @Test func lifecycleAndFailureMessagesStayDistinctFromCommandExit() {
        let value = read(
            """
            {"type":"thread.started","thread_id":"1"}
            {"type":"turn.started"}
            {"type":"turn.completed"}
            {"type":"turn.failed","error":{"message":"Access denied"}}
            """)
        #expect(
            value.entries.map(\.text) == [
                "Review session started", "Turn started", "Turn completed", "Turn failed: Access denied",
            ])
        #expect(value.terminalState == "Turn failed: Access denied")
        #expect(read(#"{"type":"turn.failed"}"#).terminalState == "Turn failed: No failure message retained")
        #expect(read("{\"type\":\"turn.completed\"}\n{\"type\":\"turn.started\"}").terminalState == nil)
    }

    @Test func diagnosticsAndAccessChecksAreNotReviewerActivity() {
        let marker =
            "freeside-review-access-v1 base=\(String(repeating: "a", count: 40)) head=\(String(repeating: "b", count: 40)) cwd=/workspace"
        let lines = [
            "startup diagnostic", #"{"type":"future.event","payload":1}"#,
            #"{"type":"item.completed","item":{"type":"future_item","id":"1"}}"#,
            #"{"type":"item.completed","item":{"type":"agent_message"}}"#, marker,
        ]
        let value = read(lines.joined(separator: "\n"))
        #expect(value.entries.map(\.text) == lines)
        #expect(value.entries.last?.kind == .accessCheck)
        #expect(value.diagnosticCount == 5)
        #expect(value.commandCount == 0)
        #expect(value.messageCount == 0)
    }

    @Test func reviewerNotesAndErrorsKeepTheirOwnLabels() {
        let value = read(
            """
            {"type":"item.completed","item":{"id":"1","type":"reasoning","text":"Checking callers"}}
            {"type":"item.completed","item":{"id":"2","type":"error","message":"Tool unavailable"}}
            """)
        #expect(value.entries.map(\.kind) == [.reasoning, .error])
        #expect(value.explanation == nil)
    }

    @Test func invalidUTF8IsFlaggedPerLineAndInputsAreUnchanged() {
        let events = Array("stderr: ".utf8) + [0xff, 10] + Array(#"{"type":"turn.completed"}"#.utf8)
        let result = Array(#"{"findings":[]}"#.utf8)
        let originalEvents = events
        let originalResult = result
        let value = ReviewEvidencePresentation(events: events, result: result, exitStatus: 0, provider: nil)
        #expect(events == originalEvents)
        #expect(result == originalResult)
        #expect(value.entries[0].invalidUTF8)
        #expect(value.entries[0].text == "stderr: �")
        #expect(!value.entries[1].invalidUTF8)
        #expect(value.terminalState == "Turn completed")
        #expect(
            ReviewEvidencePresentation(events: [], result: [0xff], exitStatus: nil, provider: nil).conclusion
                == .unreadable)
    }

    @Test func failedMockHasDiagnosticsAndNoReadableConclusion() {
        let round = RunFixtures.reviewRound(.failed, availability: .available)
        let evidence = RunFixtures.reviewEvidence(runID: RunFixtures.activeRunID, round: round)
        let value = ReviewEvidencePresentation(
            events: Array(evidence.events!.data), result: Array(evidence.result!.data),
            exitStatus: evidence.exit_status,
            provider: nil
        )
        #expect(value.conclusion == .absent)
        #expect(value.diagnosticCount == 2)
        #expect(value.messageCount == 0)
        #expect(value.explanation == nil)
        #expect(value.terminalState == "Turn failed: The reviewer could not inspect the bound diff.")
    }

    private func agy(_ events: String = "", result: String? = nil) -> ReviewEvidencePresentation {
        .init(events: Array(events.utf8), result: result.map { Array($0.utf8) }, exitStatus: 0, provider: "google")
    }

    private func agyResult(_ payload: String) -> String { #"{"event":"result","result":"# + payload + "}" }

    private let agyLines = [
        #"{"event":"init","init":{"model":"gemini-3-pro","permission_mode":"auto"}}"#,
        #"{"event":"step_update","step_update":{"step_index":0,"step_type":"user_input","state":"DONE"}}"#,
        #"{"event":"step_update","step_update":{"step_index":1,"step_type":"finish","state":"DONE"}}"#,
    ]

    @Test func googleProviderPicksTheAntigravityReader() {
        let value = agy(
            agyLines.joined(separator: "\n"),
            result: agyResult(#"{"status":"SUCCESS","structured_output":{"findings":[]}}"#))
        #expect(value.entries.map(\.kind) == [.lifecycle, .lifecycle, .lifecycle])
        #expect(value.diagnosticCount == 0)
        #expect(value.terminalState == "Turn finished")
        #expect(value.conclusion == .noFindings)
    }

    @Test func otherProvidersKeepTodaysReader() {
        let events = Array(agyLines.joined(separator: "\n").utf8)
        let result = Array(agyResult(#"{"status":"SUCCESS","structured_output":{"findings":[]}}"#).utf8)
        for provider in ["openai", "anthropic", "unknown", nil] {
            let value = ReviewEvidencePresentation(events: events, result: result, exitStatus: 0, provider: provider)
            #expect(value.entries.map(\.text) == agyLines)
            #expect(value.diagnosticCount == agyLines.count)
            #expect(value.terminalState == nil)
            #expect(value.conclusion == .unreadable)
        }
    }

    @Test func antigravityInitShowsModelAndMode() {
        #expect(agy(agyLines[0]).entries.first?.text == "Review session started · Model gemini-3-pro · Mode auto")
        #expect(
            agy(#"{"event":"init","init":{"model":"gemini-3-pro"}}"#).entries.first?.text
                == "Review session started · Model gemini-3-pro")
        #expect(agy(#"{"event":"init","init":{}}"#).entries.first?.text == "Review session started")
    }

    @Test func antigravityToolStepsCollapseByStepIndex() throws {
        let value = agy(
            """
            {"event":"step_update","step_update":{"step_index":2,"step_type":"tool","state":"ACTIVE","tool_name":"run_command","tool_info":{"parameters":{"CommandLine":"git diff"}}}}
            {"event":"step_update","step_update":{"step_index":3,"step_type":"tool","state":"DONE","tool_name":"read_file"}}
            {"event":"step_update","step_update":{"step_index":2,"step_type":"tool","state":"DONE","tool_name":"run_command","tool_info":{"parameters":{"CommandLine":"git diff"},"output":"first\\nsecond"}}}
            {"event":"step_update","step_update":{"step_index":4,"step_type":"tool","state":"DONE"}}
            """)
        #expect(value.commandCount == 3)
        let command = try #require(value.entries.first)
        #expect(command.kind == .command)
        #expect(command.command == "git diff")
        #expect(command.text == "first\nsecond")
        #expect(command.status == "DONE")
        #expect(command.exitCode == nil)
        #expect(value.entries.map(\.command) == ["git diff", "read_file", "Unnamed tool"])
        #expect(value.entries[1].text == "")
    }

    @Test func antigravityTextlessResponsesAreNotMessages() {
        let value = agy(
            """
            {"event":"step_update","step_update":{"step_index":1,"step_type":"agent_response","state":"DONE","usage":{"input_tokens":6120,"total_tokens":6168}}}
            {"event":"step_update","step_update":{"step_index":2,"step_type":"agent_response","state":"DONE","text_delta":""}}
            {"event":"step_update","step_update":{"step_index":3,"step_type":"agent_response","state":"DONE","text_delta":"I inspected the diff."}}
            {"event":"step_update","step_update":{"step_index":4,"step_type":"agent_response","state":"DONE","text_delta":"{\\"findings\\":[]}"}}
            """)
        #expect(value.entries.map(\.kind) == [.lifecycle, .lifecycle, .message, .message])
        #expect(value.entries[0].text == "Model step · 6168 tokens")
        #expect(value.entries[1].text == "Model step")
        #expect(value.entries[2].text == "I inspected the diff.")
        #expect(value.entries[3].text == "The reviewer reported no findings in this message.")
        #expect(value.messageCount == 2)
        #expect(value.explanation == nil)
        let prose =
            #"{"event":"step_update","step_update":{"step_index":3,"step_type":"agent_response","state":"DONE","text_delta":"I inspected the diff."}}"#
        #expect(agy(prose).explanation == "I inspected the diff.")
    }

    @Test func antigravityTextlessUpdateKeepsTheStepsReply() {
        let value = agy(
            """
            {"event":"step_update","step_update":{"step_index":3,"step_type":"agent_response","state":"ACTIVE","text_delta":"I inspected the diff."}}
            {"event":"step_update","step_update":{"step_index":3,"step_type":"agent_response","state":"DONE","usage":{"total_tokens":12}}}
            """)
        #expect(value.entries.map(\.text) == ["I inspected the diff."])
        #expect(value.messageCount == 1)
        #expect(value.explanation == "I inspected the diff.")
    }

    @Test func antigravityResultLineShowsFindingsCountAndUsage() {
        let finding = #"{"severity":"P1","location":{"path":"a","whole_file":true},"explanation":"gap"}"#
        let value = agy(
            [
                agyResult(
                    #"{"status":"SUCCESS","structured_output":{"findings":["# + finding
                        + #"]},"usage":{"input_tokens":10,"output_tokens":2,"thinking_tokens":5,"total_tokens":17}}"#),
                agyResult(#"{"status":"SUCCESS","structured_output":null,"usage":{"total_tokens":4}}"#),
                agyResult(#"{"status":"ERROR"}"#),
                agyResult(#"{"structured_output":{"answer":"none"}}"#),
            ].joined(separator: "\n"))
        #expect(
            value.entries.map(\.text) == [
                "Result: SUCCESS · 1 findings · 10 input, 2 output, 17 total tokens",
                "Result: SUCCESS · no structured answer · 4 total tokens",
                "Result: ERROR · no structured answer",
                "Result · no structured answer",
            ])
        #expect(value.entries.allSatisfy { $0.kind == .lifecycle })
    }

    @Test func antigravityNullOrMissingAnswerIsAFailedReview() {
        #expect(
            agy(result: agyResult(#"{"status":"SUCCESS","response":"Denied.","structured_output":null}"#)).conclusion
                == .failed("Denied."))
        #expect(agy(result: agyResult(#"{"status":"SUCCESS","response":"Denied."}"#)).conclusion == .failed("Denied."))
        #expect(
            agy(result: agyResult(#"{"status":"ERROR","structured_output":{"findings":[]}}"#)).conclusion
                == .failed(nil))
        #expect(agy(result: agyResult(#"{"structured_output":{"findings":[]}}"#)).conclusion == .failed(nil))
    }

    @Test func antigravityAnswerUsesTheFindingsCheck() {
        let finding = #"{"severity":"P2","location":{"path":"a","start_line":3,"end_line":4},"explanation":"gap"}"#
        guard
            case .findings(let findings) = agy(
                result: agyResult(#"{"status":"SUCCESS","structured_output":{"findings":["# + finding + "]}}")
            ).conclusion
        else {
            Issue.record("Expected one finding")
            return
        }
        #expect(findings.map(\.location.label) == ["a · Lines 3–4"])
        #expect(agy(result: nil).conclusion == .absent)
        #expect(agy(result: "").conclusion == .absent)
        for result in [
            agyResult(
                #"{"status":"SUCCESS","structured_output":{"findings":[{"severity":"high","location":{"path":"a","whole_file":true},"explanation":"gap"}]}}"#
            ),
            agyResult(#"{"status":"SUCCESS","structured_output":{"findings":[],"findings":null}}"#),
            agyResult(#"{"status":"SUCCESS","status":"ERROR","structured_output":{"findings":[]}}"#),
            agyResult(#"{"status":"SUCCESS","structured_output":"no findings"}"#),
            agyResult(#"{"status":"SUCCESS","structured_output":{"findings":[],"extra":true}}"#),
            #"{"type":"result","status":"SUCCESS","structured_output":{"findings":[]}}"#,
            #"{"event":"init","result":{"status":"SUCCESS","structured_output":{"findings":[]}}}"#,
            #"{"event":"result","result":"SUCCESS"}"#,
            agyResult(#"{"status":"SUCCESS","structured_output":{"findings":[]}}"#) + "\n" + agyResult("{}"),
            "not JSON",
        ] {
            #expect(agy(result: result).conclusion == .unreadable)
        }
    }

    @Test func antigravityMalformedLinesAreDiagnosticsAndTheRestRenders() {
        let malformed = [
            #"{"event":"step_update","step_update":{"step_index":1,"step_type":"to"#,
            #"{"event":"init","event":"result","init":{}}"#,
            #"{"event":"heartbeat"}"#,
            #"{"event":"step_update","step_update":{"step_index":2,"step_type":"subagent","state":"DONE"}}"#,
            #"{"event":"step_update","step_update":{"step_type":"tool","state":"DONE"}}"#,
            #"{"event":"result","result":null}"#,
            "agy: command auto-denied by settings",
        ]
        let events =
            Array("stderr: ".utf8) + [0xff, 10] + Array((malformed + [agyLines[2]]).joined(separator: "\n").utf8)
        let value = ReviewEvidencePresentation(events: events, result: nil, exitStatus: 0, provider: "google")
        #expect(value.diagnosticCount == malformed.count + 1)
        #expect(value.entries[0].invalidUTF8)
        #expect(value.entries[0].text == "stderr: �")
        #expect(Array(value.entries.dropFirst().prefix(malformed.count).map(\.text)) == malformed)
        #expect(value.entries.last?.kind == .lifecycle)
        #expect(value.terminalState == "Turn finished")
        #expect(value.conclusion == .absent)
    }

    @Test func googleMockRoundsReadAsAntigravity() {
        func read(_ round: Components.Schemas.RunReviewRound) -> ReviewEvidencePresentation {
            let evidence = RunFixtures.reviewEvidence(runID: RunFixtures.activeRunID, round: round)
            return ReviewEvidencePresentation(
                events: Array(evidence.events!.data), result: Array(evidence.result!.data),
                exitStatus: evidence.exit_status, provider: round.provider)
        }
        let findings = read(
            RunFixtures.reviewRound(.completed, findings: true, availability: .available, provider: "google"))
        guard case .findings(let reported) = findings.conclusion else {
            Issue.record("Expected the fixture’s three findings")
            return
        }
        #expect(reported.count == 3)
        #expect(findings.entries.first?.text == "Review session started · Model gemini-3-pro · Mode request-review")
        #expect(findings.commandCount == 1)
        #expect(findings.messageCount == 1)
        #expect(findings.diagnosticCount == 1)
        #expect(findings.terminalState == "Turn finished")
        #expect(findings.explanation?.contains("did not run the tests") == true)
        #expect(findings.entries.last?.text.hasPrefix("Result: SUCCESS · 3 findings · 18240 input") == true)
        let clean = read(RunFixtures.reviewRound(.completed, availability: .available, provider: "google"))
        #expect(clean.conclusion == .noFindings)
        let failed = read(RunFixtures.reviewRound(.failed, availability: .available, provider: "google"))
        #expect(failed.conclusion == .failed("A command the review settings deny was not run."))
        #expect(failed.terminalState == "Turn ended: ERROR")
        #expect(failed.diagnosticCount == 2)
        #expect(failed.messageCount == 0)
    }
}
