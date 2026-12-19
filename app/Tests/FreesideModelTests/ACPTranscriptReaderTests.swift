import Foundation
import Testing

@testable import FreesideModel

@Suite struct ACPTranscriptReaderTests {
    private typealias Presentation = AgentTranscriptPresentation

    private static func record(_ direction: String, _ frame: [String: Any], policy: String? = nil) -> String {
        var message = frame
        message["jsonrpc"] = "2.0"
        var object: [String: Any] = ["dir": direction, "msg": message]
        object["policy"] = policy
        let data = (try? JSONSerialization.data(withJSONObject: object, options: [.sortedKeys])) ?? Data()
        return String(decoding: data, as: UTF8.self)
    }

    private static let opening = [
        record("out", ["id": 1, "method": "initialize", "params": ["protocolVersion": 1]]),
        record("in", ["id": 1, "result": ["protocolVersion": 1]]),
        record("out", ["id": 2, "method": "session/new", "params": ["cwd": "/work/tree", "mcpServers": [Any]()]]),
        record("in", ["id": 2, "result": ["sessionId": "sess-1"]]),
        update(["sessionUpdate": "available_commands_update", "availableCommands": [Any]()]),
    ]

    private static func prompt(_ id: Int, _ text: String) -> String {
        record(
            "out",
            [
                "id": id, "method": "session/prompt",
                "params": ["sessionId": "sess-1", "prompt": [["type": "text", "text": text]]],
            ])
    }

    private static func update(_ update: [String: Any]) -> String {
        record("in", ["method": "session/update", "params": ["sessionId": "sess-1", "update": update]])
    }

    private static func say(_ text: String, thought: Bool = false) -> String {
        update([
            "sessionUpdate": thought ? "agent_thought_chunk" : "agent_message_chunk",
            "content": ["type": "text", "text": text],
        ])
    }

    private static func call(
        _ id: String, _ kind: String? = nil, _ status: String? = nil, title: String? = nil, path: String? = nil,
        content: [[String: Any]]? = nil
    ) -> String {
        var fields: [String: Any] = [
            "sessionUpdate": title == nil ? "tool_call_update" : "tool_call", "toolCallId": id,
        ]
        fields["kind"] = kind
        fields["status"] = status
        fields["title"] = title
        fields["locations"] = path.map { [["path": $0]] }
        fields["content"] = content
        return update(fields)
    }

    private static func ask(_ id: Any, _ call: String) -> String {
        let diff = ["type": "diff", "path": "/work/tree/stats.py", "oldText": "old\n", "newText": "new\n"]
        return record(
            "in",
            [
                "id": id, "method": "session/request_permission",
                "params": [
                    "sessionId": "sess-1",
                    "options": [
                        ["optionId": "allow", "name": "Allow", "kind": "allow_once"],
                        ["optionId": "deny", "name": "Deny", "kind": "reject_once"],
                    ],
                    "toolCall": [
                        "toolCallId": call, "kind": "edit", "title": "write_file(stats.py)", "status": "pending",
                        "content": [diff],
                    ] as [String: Any],
                ],
            ])
    }

    private static func answer(_ id: Any, _ option: String?, policy: String) -> String {
        let outcome: [String: Any] =
            option.map { ["outcome": "selected", "optionId": $0] } ?? ["outcome": "cancelled"]
        return record("out", ["id": id, "result": ["outcome": outcome]], policy: policy)
    }

    private static func reply(_ id: Int, _ reason: String, usage: [String: Any]? = nil) -> String {
        var result: [String: Any] = ["stopReason": reason]
        result["usage"] = usage
        return record("in", ["id": id, "result": result])
    }

    private static let cancel = record("out", ["method": "session/cancel", "params": ["sessionId": "sess-1"]])

    private static func read(_ lines: [String], ended: Bool = true) -> Presentation {
        Presentation(bytes: Array((lines.joined(separator: "\n") + "\n").utf8), streamEnded: ended, format: .acp)
    }

    private static func calls(_ value: Presentation) -> [Presentation.ToolCall] {
        value.entries.compactMap { if case .toolCall(let call) = $0 { call } else { nil } }
    }

    private static func endings(_ value: Presentation) -> [Presentation.TurnEnding] {
        value.entries.compactMap { if case .turnEnding(let ending) = $0 { ending } else { nil } }
    }

    @Test func eachPromptShowsOnceInOrderWithItsOwnActivityAndUsage() {
        let value = Self.read(
            Self.opening + [
                Self.prompt(3, "Fix the mean."),
                Self.say("Reading ", thought: true), Self.say("stats.py.", thought: true),
                Self.update(["sessionUpdate": "usage_update", "used": 900, "size": 1_048_576]),
                Self.say("mean() adds "), Self.say("one too many."),
                Self.reply(3, "end_turn", usage: ["inputTokens": 9100, "outputTokens": 210, "totalTokens": 9310]),
                Self.prompt(4, "Now add a test."),
                Self.say("Added."),
                Self.reply(4, "end_turn"),
            ])
        #expect(value.unreadable.isEmpty)
        #expect(value.contextUse == .init(used: 900, size: 1_048_576))
        let expected: [Presentation.Entry] = [
            .prompt(id: 0, text: "Fix the mean."), .reasoning(.init(id: 2, text: "Reading stats.py.")),
            .message(id: 3, text: "mean() adds one too many."),
            .turnEnding(
                .init(
                    id: 1, outcome: .ended,
                    usage: .init(
                        input: 9100, output: 210, cachedRead: nil, cachedWrite: nil, thought: nil, total: 9310))),
            .prompt(id: 4, text: "Now add a test."), .message(id: 6, text: "Added."),
            .turnEnding(.init(id: 5, outcome: .ended, usage: nil)),
        ]
        #expect(value.entries == expected)
    }

    @Test func aRefusedEditStaysRefusedWhenTheAgentEndsItsTurnNormally() throws {
        let value = Self.read(
            Self.opening + [
                Self.prompt(3, "Fix it."),
                Self.call("c1", "edit", "pending", title: "write_file(stats.py)", path: "/work/tree/stats.py"),
                Self.ask(0, "c1"),
                Self.answer(0, "deny", policy: "rejected: the call is not a recognized read"),
                Self.call(
                    "c1", nil, "failed",
                    content: [["type": "content", "content": ["type": "text", "text": "user denied permission"]]]),
                Self.reply(3, "end_turn"),
            ])
        let call = try #require(Self.calls(value).first)
        #expect(Self.calls(value).count == 1)
        #expect(call.state == .refused)
        #expect(call.paths == ["stats.py"])
        #expect(call.output?.text == "user denied permission")
        #expect(call.permissions.map(\.decision) == [.refused])
        #expect(call.permissions.map(\.reason) == ["rejected: the call is not a recognized read"])
        #expect(call.permissions.first?.edits == [.init(path: "stats.py", oldText: "old\n", newText: "new\n")])
        #expect(Self.endings(value).map(\.outcome) == [.refused])
    }

    @Test func aCallReportedDoneAgainstOrWithoutAnAnswerNeverReadsAsDone() {
        let refused = Self.read([
            Self.prompt(3, "Go."), Self.ask("perm", "c1"), Self.answer("perm", "deny", policy: "rejected: no"),
            Self.call("c1", nil, "completed"), Self.reply(3, "end_turn"),
        ])
        #expect(Self.calls(refused).map(\.state) == [.doneDespiteRefusal])
        #expect(Self.endings(refused).map(\.outcome) == [.failed(.refusedCallDone)])

        for kind in ["edit", nil] {
            let unasked = Self.read([
                Self.prompt(3, "Go."), Self.call("c1", kind, "completed", title: "write_file(a)"),
                Self.reply(3, "end_turn"),
            ])
            #expect(Self.calls(unasked).map(\.state) == [.doneWithoutPermission])
            #expect(Self.endings(unasked).map(\.outcome) == [.failed(.unapprovedCallDone)])
        }

        for (first, last, state) in [
            (nil, "read", Presentation.ToolCall.State.done), ("read", "search", .doneWithoutPermission),
            ("search", "", .doneWithoutPermission),
        ] {
            let relabelled = Self.read([
                Self.prompt(3, "Go."), Self.call("c1", first, title: "read_file(a)"),
                Self.call("c1", last, "completed"),
            ])
            #expect(Self.calls(relabelled).map(\.state) == [state])
        }

        let changed = Self.read([
            Self.prompt(3, "Go."), Self.call("c1", "read", title: "read_file(a)"), Self.ask(0, "c1"),
            Self.answer(0, "allow", policy: "allowed: yes"), Self.call("c1", "think", "completed"),
            Self.call("c1", nil, "failed"), Self.reply(3, "end_turn"),
        ])
        #expect(Self.calls(changed).map(\.state) == [.doneWithoutPermission])
        #expect(Self.endings(changed).map(\.outcome) == [.failed(.unapprovedCallDone)])

        let allowed = Self.read([
            Self.prompt(3, "Go."), Self.ask(0, "c1"), Self.answer(0, "allow", policy: "allowed: yes"),
            Self.call("c1", nil, "completed"), Self.call("c2", "read", "completed", title: "read_file(a)"),
            Self.reply(3, "end_turn"),
        ])
        #expect(Self.calls(allowed).map(\.state) == [.done, .done])
        #expect(Self.endings(allowed).map(\.outcome) == [.ended])
    }

    @Test func aRefusalStaysWithItsCallWhenTheRequestOffersNoUsableOption() {
        for options in [nil, [["kind": "allow_once"]]] as [[[String: Any]]?] {
            var params: [String: Any] = ["sessionId": "sess-1", "toolCall": ["toolCallId": "c1", "kind": "read"]]
            params["options"] = options
            let value = Self.read([
                Self.prompt(3, "Go."),
                Self.record("in", ["id": 0, "method": "session/request_permission", "params": params]),
                Self.answer(0, nil, policy: "cancelled: no once-only option answers it"),
                Self.call("c1", nil, "completed"), Self.reply(3, "end_turn"),
            ])
            #expect(Self.calls(value).map(\.state) == [.doneDespiteRefusal])
            #expect(Self.endings(value).map(\.outcome) == [.failed(.refusedCallDone)])
        }
    }

    @Test func callContentTheReaderCannotShowNeverHidesTheRefusalOrTheStatus() {
        let contents: [Any] = [
            "wrote it", [["type": "content", "content": "hi"]], [["type": "diff", "path": "a"]], [7],
        ]
        for content in contents {
            let details: [String: Any] = [
                "toolCallId": "c1", "kind": "edit", "content": content, "locations": [["line": 1], NSNull()],
            ]
            let ask = Self.record(
                "in",
                [
                    "id": 0, "method": "session/request_permission",
                    "params": [
                        "sessionId": "sess-1", "toolCall": details,
                        "options": [["optionId": "deny", "kind": "reject_once"], NSNull()],
                    ] as [String: Any],
                ])
            let refused = Self.read([
                Self.prompt(3, "Go."), ask, Self.answer(0, "deny", policy: "rejected: no"),
                Self.record("in", ["id": 3, "result": NSNull()]),
            ])
            #expect(Self.calls(refused).map(\.state) == [.refused])
            #expect(Self.endings(refused).map(\.outcome) == [.refused])

            let unasked = Self.read([
                Self.prompt(3, "Go."),
                Self.update(
                    details.merging(["sessionUpdate": "tool_call", "status": "completed"]) { _, new in new }),
                Self.reply(3, "end_turn"),
            ])
            #expect(Self.endings(unasked).map(\.outcome) == [.failed(.unapprovedCallDone)])
        }
    }

    @Test func aLaterUpdateKeepsEveryPathTheCallNamed() {
        let value = Self.read(
            [
                Self.prompt(3, "Go."), Self.call("c1", "read", "in_progress", title: "read_file", path: "/etc/hosts"),
                Self.call("c1", path: "/work/stats.py"),
                Self.update([
                    "sessionUpdate": "tool_call_update", "toolCallId": "c1", "status": "",
                    "locations": [[String: Any]](),
                ]),
            ], ended: false)
        #expect(Self.calls(value).map(\.paths) == [["/etc/hosts", "/work/stats.py"]])
        #expect(Self.calls(value).map(\.state) == [.running])
    }

    @Test func aCallWaitsForItsAnswerLiveAndReadsUnansweredOnceKept() {
        let lines = [Self.prompt(3, "Go."), Self.ask(0, "c1")]
        #expect(Self.calls(Self.read(lines, ended: false)).map(\.state) == [.awaitingAnswer])
        #expect(Self.calls(Self.read(lines)).map(\.state) == [.unanswered])
        let cancelled = lines + [Self.answer(0, nil, policy: "cancelled: the turn was cancelled")]
        #expect(Self.calls(Self.read(cancelled, ended: false)).map(\.state) == [.cancelled])
        let running = [Self.prompt(3, "Go."), Self.call("c1", "read", "in_progress", title: "read_file(a)")]
        #expect(Self.calls(Self.read(running, ended: false)).map(\.state) == [.running])
        #expect(Self.calls(Self.read(running)).map(\.state) == [.unreported])
    }

    @Test func aNewPromptReplacesTheOpenTurnAndItsLateReplyChangesNothing() {
        let value = Self.read([
            Self.prompt(3, "First."), Self.prompt(4, "Second."),
            Self.reply(3, "end_turn", usage: ["totalTokens": 77]),
            Self.reply(4, "end_turn", usage: ["totalTokens": 5]),
        ])
        #expect(Self.endings(value).map(\.outcome) == [.superseded, .ended])
        #expect(Self.endings(value).map { $0.usage?.total } == [nil, 5])
        #expect(value.entries.map(\.id) == [0, 1, 2, 3])
    }

    @Test func aTurnReadsCancelledOnlyAfterARequestTheAgentConfirms() {
        let asked = [Self.prompt(3, "Go."), Self.cancel]
        #expect(Self.endings(Self.read(asked, ended: false)).map(\.outcome) == [.cancelling])
        #expect(Self.endings(Self.read(asked)).map(\.outcome) == [.unrecorded(cancelRequested: true)])
        #expect(Self.endings(Self.read(asked + [Self.reply(3, "cancelled")])).map(\.outcome) == [.cancelled])
        #expect(Self.endings(Self.read(asked + [Self.reply(3, "end_turn")])).map(\.outcome) == [.ended])
        #expect(
            Self.endings(Self.read([Self.prompt(3, "Go."), Self.reply(3, "cancelled")])).map(\.outcome)
                == [.failed(.unrequestedCancellation)])
    }

    @Test func errorsAndMissingEndingsAreNotSuccess() {
        func outcome(_ lines: [String]) -> [Presentation.TurnEnding.Outcome] {
            Self.endings(Self.read([Self.prompt(3, "Go.")] + lines)).map(\.outcome)
        }
        #expect(outcome([]) == [.unrecorded(cancelRequested: false)])
        #expect(
            outcome([Self.record("in", ["id": 3, "error": ["code": -32000, "message": "quota"]])])
                == [.failed(.agentError(code: -32000, message: "quota"))])
        #expect(outcome([Self.reply(3, "max_tokens")]) == [.failed(.stopReason("max_tokens"))])
        #expect(outcome([Self.record("in", ["id": 3, "result": [String: Any]()])]) == [.failed(.stopReason(nil))])
        #expect(outcome([Self.reply(3, "end_turn", usage: ["totalTokens": -1])]) == [.failed(.unreadableReply)])
        #expect(outcome([Self.record("in", ["id": 3, "result": "bad"])]) == [.failed(.unreadableReply)])
        #expect(outcome([Self.reply(3, "refusal")]) == [.declined])
    }

    @Test func anUnreadableRecordIsNumberedAndLaterRecordsStillRender() {
        let lines = [
            Self.prompt(3, "Go."), "{not json",
            Self.update(["sessionUpdate": "agent_message_chunk", "content": ["type": "text"]]),
            Self.update(["sessionUpdate": "from_the_future"]), Self.say("Still here."),
        ]
        let partial = String(Self.say("Not yet").prefix(40))
        let bytes = Array((lines.joined(separator: "\n") + "\n" + partial).utf8)
        let live = Presentation(bytes: bytes, streamEnded: false, format: .acp)
        #expect(live.unreadable.map(\.id) == [2, 3, 4])
        #expect(live.entries == [.prompt(id: 0, text: "Go."), .message(id: 2, text: "Still here.")])
        #expect(live.endsWithPartialLine)
        #expect(Array(live.lines) == lines + [partial])
        let kept = Presentation(bytes: bytes, streamEnded: true, format: .acp)
        #expect(kept.unreadable.map(\.id) == [2, 3, 4, 6])
    }

    @Test func anAnswerOrReplyWithNoShownRequestIsANote() {
        let value = Self.read([
            Self.answer(0, "deny", policy: "rejected: no"), Self.reply(9, "end_turn"),
            Self.record("in", ["id": "fs-1", "method": "fs/read_text_file", "params": [String: Any]()]),
            Self.record("out", ["id": "fs-1", "error": ["code": -32601, "message": "no"]]),
        ])
        #expect(value.unreadable.isEmpty)
        let notes = value.entries.compactMap { entry -> Presentation.Note? in
            if case .note(_, let note) = entry { return note }
            return nil
        }
        #expect(notes.count == 3)
        guard case .unmatchedAnswer(let answer)? = notes.first else {
            Issue.record("expected the answer as a note")
            return
        }
        #expect(answer.decision == .unclear(option: "deny"))
        #expect(answer.reason == "rejected: no")
        #expect(Array(notes.dropFirst()) == [.unmatchedReply, .methodNotOffered("fs/read_text_file")])
    }
}
