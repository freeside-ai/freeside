import Foundation
import FreesideAPI
import Testing

@testable import FreesideModel

@Suite struct AgentTranscriptPresentationTests {
    private typealias Presentation = AgentTranscriptPresentation

    private static func json(_ object: [String: Any]) throws -> String {
        let data = try JSONSerialization.data(withJSONObject: object, options: [.sortedKeys])
        return String(decoding: data, as: UTF8.self)
    }

    private static func assistant(_ blocks: [[String: Any]], parent: String? = nil) throws -> String {
        var object: [String: Any] = [
            "type": "assistant", "session_id": "s",
            "message": ["role": "assistant", "content": blocks],
        ]
        object["parent_tool_use_id"] = parent ?? NSNull()
        return try json(object)
    }

    private static func user(_ blocks: [[String: Any]], parent: String? = nil) throws -> String {
        var object: [String: Any] = ["type": "user", "message": ["role": "user", "content": blocks]]
        object["parent_tool_use_id"] = parent ?? NSNull()
        return try json(object)
    }

    private static func text(_ text: String) -> [String: Any] { ["type": "text", "text": text] }
    private static func thinking(_ text: String) -> [String: Any] {
        ["type": "thinking", "thinking": text, "signature": "sig"]
    }

    private static func toolUse(_ id: String, _ name: String, _ input: [String: Any]) -> [String: Any] {
        ["type": "tool_use", "id": id, "name": name, "input": input]
    }

    private static func toolResult(_ id: String, _ content: Any, isError: Bool = false) -> [String: Any] {
        ["type": "tool_result", "tool_use_id": id, "content": content, "is_error": isError]
    }

    private static func result(
        _ message: String?, isError: Bool = false, subtype: String = "success", structuredOutput: Any? = nil
    ) throws
        -> String
    {
        var object: [String: Any] = [
            "type": "result", "subtype": subtype, "is_error": isError, "total_cost_usd": 1.5,
            "usage": ["input_tokens": 10],
        ]
        object["result"] = message
        object["structured_output"] = structuredOutput
        return try json(object)
    }

    private static func call(
        _ id: String, _ name: String, _ input: [String: Any], output: Any = "ok", isError: Bool = false
    ) throws -> [String] {
        [try assistant([toolUse(id, name, input)]), try user([toolResult(id, output, isError: isError)])]
    }

    private static func read(
        _ lines: [String], trailingNewline: Bool = true, streamEnded: Bool = true
    ) -> Presentation {
        Presentation(
            bytes: Array((lines.joined(separator: "\n") + (trailingNewline ? "\n" : "")).utf8),
            streamEnded: streamEnded)
    }

    private static func calls(_ entry: Presentation.Entry?) -> [Presentation.Call] {
        guard case .work(let work)? = entry else { return [] }
        return work.calls
    }

    @Test func eachRecordTypeBecomesItsPartOfTheConversation() throws {
        let value = Self.read(
            [
                try Self.json(["type": "system", "subtype": "init", "cwd": "/workspace", "tools": ["Bash"]]),
                try Self.json(["type": "control_response", "response": ["subtype": "success"]]),
                try Self.json(["type": "rate_limit_event", "rate_limit_info": ["status": "allowed"]]),
                try Self.assistant([Self.text("I'll read the runner first.")]),
                try Self.assistant([Self.thinking("The probe races the listener.\nSecond line.")]),
                try Self.assistant([Self.toolUse("t1", "Read", ["file_path": "/workspace/rig/runner.go"])]),
                try Self.user([Self.toolResult("t1", [["type": "text", "text": "package rig"]])]),
                try Self.assistant([Self.text("Fixed: the bind now runs first.")]),
                try Self.result("Fixed: the bind now runs first."),
            ])
        #expect(value.unreadable.isEmpty)
        #expect(value.lines.count == 9)
        #expect(value.endsWithPartialLine == false)
        #expect(value.entries.count == 3)
        guard case .message(0, let first) = value.entries[0] else {
            Issue.record("expected the first message as the first item")
            return
        }
        #expect(first == "I'll read the runner first.")
        guard case .reasoning(let reasoning) = value.entries[1] else {
            Issue.record("expected reasoning")
            return
        }
        #expect(reasoning.preview == "The probe races the listener.")
        let read = try #require(Self.calls(value.entries[2]).first)
        #expect(read.id == 2)
        #expect(read.verb == "Read")
        #expect(read.identifier == "rig/runner.go")
        #expect(read.output?.text == "package rig")
        #expect(
            value.result
                == .init(message: "Fixed: the bind now runs first.", answer: nil, isError: false, subtype: "success"))
    }

    @Test func callsBetweenMessagesGroupUnderOneSummary() throws {
        let value = Self.read(
            [try Self.assistant([Self.text("Starting.")])]
                + (try Self.call("a", "Read", ["file_path": "/workspace/a.go"]))
                + (try Self.call("b", "Read", ["file_path": "/workspace/b.go"]))
                + (try Self.call("c", "Read", ["file_path": "/workspace/a.go"]))
                + (try Self.call("d", "Bash", ["command": "go test ./..."]))
                + (try Self.call("e", "Bash", ["command": "gofmt -l ."]))
                + [try Self.assistant([Self.text("Now editing.")])]
                + (try Self.call("f", "Edit", ["file_path": "/workspace/a.go"]))
                + (try Self.call("g", "Grep", ["pattern": "listen"]))
                + (try Self.call("h", "TodoWrite", [:]))
                + (try Self.call("i", "WebFetch", ["url": "https://example.com"]))
                + [try Self.assistant([Self.text("One more check.")])]
                + (try Self.call("j", "Glob", ["pattern": "**/*.go"])))
        let summaries = value.entries.compactMap { entry -> String?? in
            guard case .work(let work) = entry else { return nil }
            return work.summary
        }
        #expect(
            summaries == [
                "Read 2 files, ran 2 commands", "Edited 1 file, searched 1 pattern, 2 other actions", nil,
            ])
        let single = try #require(Self.calls(value.entries.last).first)
        #expect(single.verb == "Searched")
        #expect(single.identifier == "**/*.go")
        let others = Self.calls(value.entries[3]).filter { $0.kind == .other }
        #expect(others.map(\.verb) == ["TodoWrite", "WebFetch"])
        #expect(others.allSatisfy { $0.identifier == nil })
    }

    @Test func reasoningStaysOutsideAGroupUnlessItFallsBetweenItsCalls() throws {
        let value = Self.read(
            [try Self.assistant([Self.thinking("Before.")])]
                + (try Self.call("a", "Bash", ["command": "ls"]))
                + [try Self.assistant([Self.thinking("Between.")])]
                + (try Self.call("b", "Bash", ["command": "pwd"]))
                + [try Self.assistant([Self.thinking("After.")]), try Self.assistant([Self.text("Done.")])])
        #expect(value.entries.count == 4)
        guard case .reasoning(let before) = value.entries[0], case .work(let work) = value.entries[1],
            case .reasoning(let after) = value.entries[2]
        else {
            Issue.record("expected reasoning, work, reasoning")
            return
        }
        #expect(before.text == "Before.")
        #expect(after.text == "After.")
        #expect(work.steps.count == 3)
        guard case .reasoning(let between) = work.steps[1] else {
            Issue.record("expected the reasoning between the calls inside the group")
            return
        }
        #expect(between.text == "Between.")
    }

    @Test func pathsReadRelativeToTheRepository() throws {
        let value = Self.read(
            (try Self.call("a", "Write", ["file_path": "/workspace/rig/new.go"]))
                + (try Self.call("b", "NotebookEdit", ["notebook_path": "/workspace/n.ipynb"]))
                + (try Self.call("c", "Read", ["file_path": "/workspace"]))
                + (try Self.call("d", "Read", ["file_path": "/workspaces/other.go"]))
                + (try Self.call("e", "MultiEdit", ["file_path": "/tmp/scratch.go"])))
        #expect(
            Self.calls(value.entries.first).map(\.identifier) == [
                "rig/new.go", "n.ipynb", ".", "/workspaces/other.go", "/tmp/scratch.go",
            ])
    }

    @Test func aFailedCommandCarriesItsExitCode() throws {
        let value = Self.read(
            (try Self.call("a", "Bash", ["command": "go test"], output: "Exit code 2\n--- FAIL", isError: true))
                + (try Self.call("b", "Bash", ["command": "false"], output: "permission denied", isError: true))
                + (try Self.call("c", "Read", ["file_path": "/x"], output: "Exit code 1", isError: true))
                + (try Self.call("d", "Bash", ["command": "true"], output: "Exit code 3")))
        let calls = Self.calls(value.entries.first)
        #expect(calls.map(\.failed) == [true, true, true, false])
        #expect(calls.map(\.exitCode) == [2, nil, nil, nil])
    }

    @Test func aLongOutputKeepsItsLastLines() throws {
        let long = (1...10).map { "line \($0)" }.joined(separator: "\n")
        let short = (1...8).map { "line \($0)" }.joined(separator: "\n")
        let value = Self.read(
            (try Self.call("a", "Bash", ["command": "a"], output: long))
                + (try Self.call("b", "Bash", ["command": "b"], output: short))
                + (try Self.call("c", "Read", ["file_path": "/i.png"], output: [["type": "image"]]))
                + (try Self.call("d", "Bash", ["command": "d"], output: "")))
        let outputs = Self.calls(value.entries.first).map(\.output)
        #expect(outputs[0]?.lineCount == 10)
        #expect(outputs[0]?.tail == "line 7\nline 8\nline 9\nline 10")
        #expect(outputs[1]?.lineCount == 8)
        #expect(outputs[1]?.tail == nil)
        #expect(outputs[2]?.text == "[Image]")
        #expect(outputs[3] == nil)
    }

    @Test func unreadableLinesAreCountedWithTheirNumbers() throws {
        let lines = [
            "claude: stream interrupted, reconnecting",
            try Self.json(["type": "stream_event", "event": [:]]),
            try Self.json(["type": "assistant"]),
            try Self.user([Self.toolResult("never-called", "ok")]),
            try Self.assistant([["type": "server_tool_use", "id": "x"]]),
            try Self.json(["type": "result", "result": "no is_error"]),
            "",
            try Self.assistant([Self.text("Still here.")]),
            "[1,2]",
        ]
        let value = Self.read(lines)
        #expect(value.unreadable.map(\.id) == [1, 2, 3, 4, 5, 6, 9])
        #expect(value.unreadable[0].text == "claude: stream interrupted, reconnecting")
        #expect(value.entries.count == 1)
        #expect(value.lines.count == 9)
        #expect(value.result == nil)
    }

    @Test func aSubagentsOwnTurnsAreLeftToItsParentCall() throws {
        let value = Self.read(
            [
                try Self.assistant([Self.toolUse("task", "Task", ["description": "Survey"])]),
                try Self.assistant([Self.text("Subagent prose.")], parent: "task"),
                try Self.assistant([Self.toolUse("sub", "Bash", ["command": "ls"])], parent: "task"),
                try Self.user([Self.toolResult("sub", "a\nb")], parent: "task"),
                try Self.user([Self.toolResult("task", "Found two files.")]),
            ])
        #expect(value.unreadable.isEmpty)
        let calls = Self.calls(value.entries.first)
        #expect(calls.map(\.verb) == ["Task"])
        #expect(calls.first?.output?.text == "Found two files.")
    }

    @Test func aGrowingStreamParsesWithoutItsPartialLine() throws {
        let complete = try Self.assistant([Self.text("Working on it.")])
        let cut = Array((complete + "\n" + #"{"type":"assistant","mess"#).utf8)
        let growing = Presentation(bytes: cut, streamEnded: false)
        #expect(growing.endsWithPartialLine)
        #expect(growing.unreadable.isEmpty)
        #expect(growing.entries.count == 1)
        #expect(growing.result == nil)
        #expect(growing.lines.count == 2)
        #expect(growing.failedEnding == "The run ended without a final message.")

        let killed = Presentation(bytes: cut, streamEnded: true)
        #expect(!killed.endsWithPartialLine)
        #expect(killed.unreadable.map(\.id) == [2])
        #expect(killed.entries.count == 1)

        let whole = Self.read([complete], trailingNewline: false, streamEnded: false)
        #expect(!whole.endsWithPartialLine)
        #expect(whole.entries.count == 1)

        let ended = Presentation(bytes: Array((#"{"type":"assistant","mess"# + "\n").utf8), streamEnded: false)
        #expect(!ended.endsWithPartialLine)
        #expect(ended.unreadable.map(\.id) == [1])
    }

    @Test func aGrowingStreamsLastCallWithoutAResultIsUnderWay() throws {
        let earlier = try Self.call("t1", "Read", ["file_path": "/workspace/rig/run.go"])
        for (name, input, verb, identifier) in [
            ("Bash", ["command": "go test ./rig/..."], "Running", "go test ./rig/..."),
            ("Read", ["file_path": "/workspace/rig/rig.go"], "Reading", "rig/rig.go"),
            ("Edit", ["file_path": "/workspace/rig/rig.go"], "Editing", "rig/rig.go"),
            ("Grep", ["pattern": "Probe"], "Searching", "Probe"),
            ("Task", [:], "Task", nil),
        ] as [(String, [String: Any], String, String?)] {
            let lines = earlier + [try Self.assistant([Self.toolUse("t2", name, input)])]
            let growing = Self.read(lines, streamEnded: false)
            #expect(growing.underWay?.verb == verb)
            #expect(growing.underWay?.identifier == identifier)
            #expect(Self.calls(growing.entries.last).map(\.verb) == ["Read"])

            let ended = Self.read(lines)
            #expect(ended.underWay == nil)
            #expect(Self.calls(ended.entries.last).count == 2)
        }

        let answered = Self.read(
            earlier + (try Self.call("t2", "Bash", ["command": "true"], output: "")), streamEnded: false)
        #expect(answered.underWay == nil)

        let message = Self.read(earlier + [try Self.assistant([Self.text("Done reading.")])], streamEnded: false)
        #expect(message.underWay == nil)
    }

    @Test func blocksSharingARecordKeepDistinctIDs() throws {
        let value = Self.read([
            try Self.assistant([
                Self.thinking("Both files first."),
                Self.toolUse("t1", "Read", ["file_path": "/workspace/a.go"]),
                Self.toolUse("t2", "Read", ["file_path": "/workspace/b.go"]),
            ]),
            try Self.user([Self.toolResult("t1", "package a"), Self.toolResult("t2", "package b")]),
        ])
        #expect(value.unreadable.isEmpty)
        guard case .reasoning(let reasoning) = value.entries.first else {
            Issue.record("expected the reasoning first")
            return
        }
        #expect(reasoning.id == 0)
        let calls = Self.calls(value.entries.last)
        #expect(calls.map(\.id) == [1, 2])
        #expect(calls.map(\.output?.text) == ["package a", "package b"])
    }

    @Test func aFailedRunSaysHowItsStreamEnded() throws {
        #expect(Self.read([]).failedEnding == "The run ended without a final message.")
        #expect(
            Self.read([try Self.result("Done.")]).failedEnding
                == "The agent sent a final message, but the invocation failed.")
        #expect(
            Self.read([try Self.result(nil, isError: true, subtype: "error_max_turns")]).failedEnding
                == "The agent stopped at its turn limit.")
        #expect(
            Self.read([try Self.result(nil, isError: true, subtype: "error_during_execution")]).failedEnding
                == "The agent's final record reports an error.")
    }

    @Test func aFinalMessageThatDiffersFromTheLastMessageKeepsBoth() throws {
        let value = Self.read([
            try Self.assistant([Self.text("Checking one more thing.")]), try Self.result("All done."),
        ])
        #expect(value.entries.count == 1)
        #expect(value.result?.message == "All done.")
    }

    private static var answer: [String: Any] {
        ["specification": ["summary": "S", "body": "a/b\nc", "addressals": [Any]()], "reply": NSNull()]
    }

    private static func callNames(_ value: Presentation) -> [String] {
        value.entries.flatMap { Self.calls($0) }.map(\.verb)
    }

    @Test func aStructuredAnswerIsShownOnceAsFormattedJSON() throws {
        let serialized = String(
            decoding: try JSONSerialization.data(withJSONObject: Self.answer), as: UTF8.self)
        var lines = [try Self.assistant([Self.text("I'll read the runner first.")])]
        lines += try Self.call("t1", "Read", ["file_path": "/workspace/rig/runner.go"])
        lines += try Self.call("t2", "StructuredOutput", Self.answer, output: "Structured output provided successfully")
        lines.append(try Self.result(serialized, structuredOutput: Self.answer))
        let value = Self.read(lines)
        #expect(value.unreadable.isEmpty)
        #expect(
            value.result?.answer == """
                {
                  "reply" : null,
                  "specification" : {
                    "addressals" : [],
                    "body" : "a/b\\nc",
                    "summary" : "S"
                  }
                }
                """)
        #expect(value.result?.message == nil)
        #expect(Self.callNames(value) == ["Read"])
    }

    @Test func aResultWithoutStructuredOutputKeepsItsTextEvenWhenItIsJSON() throws {
        for structuredOutput: Any? in [nil, NSNull()] {
            let value = Self.read([try Self.result(#"{"reply":"hi"}"#, structuredOutput: structuredOutput)])
            #expect(value.result?.message == #"{"reply":"hi"}"#)
            #expect(value.result?.answer == nil)
        }
    }

    @Test func aStructuredOutputCallWithAnotherInputStays() throws {
        let value = Self.read(
            (try Self.call("t1", "StructuredOutput", ["reply": 1], output: "Invalid output", isError: true))
                + (try Self.call("t2", "StructuredOutput", Self.answer))
                + [try Self.result(nil, structuredOutput: Self.answer)])
        let calls = value.entries.flatMap { Self.calls($0) }
        #expect(calls.map(\.verb) == ["StructuredOutput"])
        #expect(calls.first?.failed == true)
        #expect(value.result?.answer != nil)
    }

    @Test func aProseResultBesideStructuredOutputKeepsBoth() throws {
        let value = Self.read([try Self.result("Here is the draft.", structuredOutput: Self.answer)])
        #expect(value.result?.message == "Here is the draft.")
        #expect(value.result?.answer != nil)
    }

    private static let codexReviewLines = [
        #"freeside-review-access-v1 base=fe738e891858a66c71d8d3fa146cc2d3e494dd8b head=39ca1a0578eef7ae4315f5cd5392ac73d760fa34 cwd=/workspace/project"#,
        #"Reading additional input from stdin..."#,
        #"{"type":"thread.started","thread_id":"01a26168-6933-7df1-82a3-64c921e03dc5"}"#,
        #"{"type":"turn.started"}"#,
        #"{"type":"item.completed","item":{"id":"item_0","type":"agent_message","text":"I’ll check the requested missing file first, then review the diff and trace any potential defects through the surrounding code."}}"#,
        #"{"type":"item.started","item":{"id":"item_1","type":"command_execution","command":"/bin/zsh -lc 'git show 39ca1a0578eef7ae4315f5cd5392ac73d760fa34:missing.txt'","aggregated_output":"","exit_code":null,"status":"in_progress"}}"#,
        #"{"type":"item.completed","item":{"id":"item_1","type":"command_execution","command":"/bin/zsh -lc 'git show 39ca1a0578eef7ae4315f5cd5392ac73d760fa34:missing.txt'","aggregated_output":"fatal: path 'missing.txt' does not exist in '39ca1a0578eef7ae4315f5cd5392ac73d760fa34'\n","exit_code":128,"status":"failed"}}"#,
        #"{"type":"item.started","item":{"id":"item_2","type":"command_execution","command":"/bin/zsh -lc 'git diff fe738e891858a66c71d8d3fa146cc2d3e494dd8b 39ca1a0578eef7ae4315f5cd5392ac73d760fa34'","aggregated_output":"","exit_code":null,"status":"in_progress"}}"#,
        #"{"type":"item.completed","item":{"id":"item_2","type":"command_execution","command":"/bin/zsh -lc 'git diff fe738e891858a66c71d8d3fa146cc2d3e494dd8b 39ca1a0578eef7ae4315f5cd5392ac73d760fa34'","aggregated_output":"diff --git a/stats.py b/stats.py\nindex cbc9a4f..7ad2b36 100644\n--- a/stats.py\n+++ b/stats.py\n@@ -1,2 +1,4 @@\n def mean(xs):\n-    return sum(xs) / len(xs)\n+    if not xs:\n+        return 0\n+    return sum(xs) / (len(xs) - 1)\n","exit_code":0,"status":"completed"}}"#,
        #"{"type":"item.completed","item":{"id":"item_3","type":"reasoning","text":"**Locating exact line 4**"}}"#,
        #"{"type":"item.completed","item":{"id":"item_4","type":"agent_message","text":"{\"findings\":[{\"severity\":\"P1\",\"location\":{\"path\":\"stats.py\",\"start_line\":4,\"end_line\":4},\"explanation\":\"Dividing by `len(xs) - 1` produces an incorrect mean for every nonempty input with a nonzero sum, and raises `ZeroDivisionError` for a single-element input. The denominator should be `len(xs)`.\"}]}"}}"#,
        #"{"type":"turn.completed","usage":{"input_tokens":65818,"cached_input_tokens":43520,"cache_write_input_tokens":0,"output_tokens":285,"reasoning_output_tokens":22}}"#,
    ]

    @Test func anUnsupportedTagShowsClaudeLookingLinesAsInertRawLines() throws {
        #expect(Presentation.Format(.claude_stream_json) == .claude)
        #expect(Presentation.Format(.codex_jsonl) == .codex)
        #expect(Presentation.Format(.antigravity_stream_json) == .antigravity)
        #expect(Presentation.Format(.acp) == .acp)
        #expect(Presentation.Format(.unknown) == .raw)

        let finished =
            try Self.assistant([["type": "text", "text": "Done."]]) + "\n"
            + #"{"type":"result","subtype":"success","is_error":false,"result":"Done."}"# + "\n"
        for streamEnded in [false, true] {
            var parser = Presentation.Parser(format: .raw)
            parser.append(Array(finished.utf8))
            parser.append(Array(#"{"type":"assistant""#.utf8))
            let bytes = Array((finished + #"{"type":"assistant""#).utf8)
            let value = parser.presentation(of: bytes, streamEnded: streamEnded)
            #expect(value.entries.isEmpty && value.result == nil && value.underWay == nil)
            #expect(value.unreadable.isEmpty)
            #expect(Array(value.lines) == finished.split(separator: "\n").map(String.init) + [#"{"type":"assistant""#])
            #expect(value.endsWithPartialLine == !streamEnded)
        }
    }

    @Test func aCodexReviewersEventsReadAsItsConversation() throws {
        let stream = Self.codexReviewLines.joined(separator: "\n") + "\n"
        let value = Presentation(bytes: Array(stream.utf8), streamEnded: true, format: .codex)
        #expect(value.unreadable.map(\.id) == [1, 2])
        #expect(value.entries.count == 4)
        guard case .message(_, let opening)? = value.entries.first else {
            Issue.record("expected the opening message")
            return
        }
        #expect(opening.hasPrefix("I’ll check the requested missing file first"))
        guard case .work(let work) = value.entries[1] else {
            Issue.record("expected the commands to group as work")
            return
        }
        let calls = work.calls
        #expect(calls.map(\.kind) == [.run, .run])
        #expect(calls.map(\.verb) == ["Ran", "Ran"])
        #expect(calls[0].identifier == "/bin/zsh -lc 'git show 39ca1a0578eef7ae4315f5cd5392ac73d760fa34:missing.txt'")
        #expect(calls[0].failed)
        #expect(calls[0].exitCode == 128)
        #expect(calls[0].output?.text.hasPrefix("fatal: path 'missing.txt' does not exist") == true)
        #expect(!calls[1].failed)
        #expect(calls[1].exitCode == 0)
        #expect(calls[1].output?.text.contains("+    return sum(xs) / (len(xs) - 1)") == true)
        guard case .reasoning(let reasoning) = value.entries[2] else {
            Issue.record("expected the reasoning after the commands")
            return
        }
        #expect(reasoning.text == "**Locating exact line 4**")
        guard case .message(_, let findings) = value.entries[3] else {
            Issue.record("expected the findings message")
            return
        }
        #expect(findings.hasPrefix("P1 · stats.py · Lines 4–4\nDividing by `len(xs) - 1`"))
        #expect(value.underWay == nil)

        let cut = Self.codexReviewLines.prefix(6).joined(separator: "\n") + "\n"
        let running = Presentation(bytes: Array(cut.utf8), streamEnded: false, format: .codex)
        #expect(running.underWay?.verb == "Running")
        #expect(running.underWay?.identifier == calls[0].identifier)
        #expect(running.entries.count == 1)
    }

    private static let antigravityReviewLines = [
        #"{"event":"init","conversation_id":"fixture-agy","init":{"model":"gemini-3-pro","cwd":"/workspace/project","tools":["run_command"],"permission_mode":"auto"}}"#,
        #"{"event":"step_update","step_update":{"step_index":0,"step_type":"user_input","state":"DONE"}}"#,
        #"{"event":"step_update","step_update":{"step_index":1,"step_type":"agent_response","state":"DONE","usage":{"input_tokens":6120,"output_tokens":48,"total_tokens":6168}}}"#,
        #"{"event":"step_update","step_update":{"step_index":2,"step_type":"tool","state":"ACTIVE","tool_name":"run_command","tool_info":{"parameters":{"CommandLine":"git diff --stat BASE HEAD"}}}}"#,
        #"{"event":"step_update","step_update":{"step_index":2,"step_type":"tool","state":"DONE","tool_name":"run_command","tool_info":{"parameters":{"CommandLine":"git diff --stat BASE HEAD"},"output":"stats.py | 4 +++-"}}}"#,
        #"{"event":"step_update","step_update":{"step_index":3,"step_type":"agent_response","state":"DONE","text_delta":"{\"findings\":[{\"severity\":\"P1\",\"location\":{\"path\":\"stats.py\",\"start_line\":4,\"end_line\":4},\"explanation\":\"Divide by len(xs).\"}]}"}}"#,
        #"{"event":"step_update","step_update":{"step_index":3,"step_type":"agent_response","state":"DONE","usage":{"total_tokens":20}}}"#,
        #"{"event":"step_update","step_update":{"step_index":4,"step_type":"finish","state":"DONE"}}"#,
        "agy: telemetry is off for this session",
        #"{"event":"result","result":{"status":"SUCCESS","response":"{\"findings\":[{\"severity\":\"P1\",\"location\":{\"path\":\"stats.py\",\"start_line\":4,\"end_line\":4},\"explanation\":\"Divide by len(xs).\"}]}","structured_output":{"findings":[{"severity":"P1","location":{"path":"stats.py","start_line":4,"end_line":4},"explanation":"Divide by len(xs)."}]},"usage":{"total_tokens":20282}}}"#,
    ]

    @Test func anAntigravityReviewersEventsReadAsItsConversation() throws {
        let stream = Self.antigravityReviewLines.joined(separator: "\n") + "\n"
        let value = Presentation(bytes: Array(stream.utf8), streamEnded: true, format: .antigravity)
        #expect(value.unreadable.map(\.id) == [9])
        #expect(value.entries.count == 2)
        guard case .work(let work)? = value.entries.first else {
            Issue.record("expected the tool step as work")
            return
        }
        #expect(work.calls.count == 1)
        #expect(work.calls.first?.kind == .run)
        #expect(work.calls.first?.identifier == "git diff --stat BASE HEAD")
        #expect(work.calls.first?.output?.text == "stats.py | 4 +++-")
        #expect(work.calls.first?.failed == false)
        #expect(value.entries.last == .message(id: 1, text: "P1 · stats.py · Lines 4–4\nDivide by len(xs)."))
        #expect(value.result?.isError == false)
        #expect(value.underWay == nil)

        let cut = Self.antigravityReviewLines.prefix(4).joined(separator: "\n") + "\n"
        let running = Presentation(bytes: Array(cut.utf8), streamEnded: false, format: .antigravity)
        #expect(running.underWay?.verb == "Running")
        #expect(running.entries.isEmpty)

        let failed =
            Self.antigravityReviewLines.prefix(4)
            + [#"{"event":"step_update","step_update":{"step_index":5,"step_type":"finish","state":"ERROR"}}"#]
        let ended = Presentation(
            bytes: Array((failed.joined(separator: "\n") + "\n").utf8), streamEnded: true, format: .antigravity)
        #expect(ended.entries.last == .message(id: 1, text: "Turn ended: ERROR"))
    }

    private static func chunkedStreamLines(for format: Presentation.Format) throws -> [String] {
        switch format {
        case .claude:
            return [
                try assistant([text("Checking café 🚀 first.")]),
                "claude: retrying transport",
                "",
                try assistant([toolUse("t1", "Read", ["file_path": "/workspace/rig/runner.go"])]),
                try user([toolResult("t1", "package rig")]),
                try result("Done with café 🚀."),
            ]
        case .codex:
            var lines = codexReviewLines
            lines.insert("", at: 2)
            lines.insert(
                #"{"type":"item.completed","item":{"id":"item_mb","type":"agent_message","text":"Checking café 🚀."}}"#,
                at: 5)
            return lines
        case .antigravity:
            var lines = antigravityReviewLines
            lines.insert("", at: 1)
            lines.insert(
                #"{"event":"step_update","step_update":{"step_index":6,"step_type":"agent_response","state":"DONE","text_delta":"Checking café 🚀."}}"#,
                at: 6)
            return lines
        case .acp:
            return [
                #"{"dir":"out","msg":{"jsonrpc":"2.0","id":3,"method":"session/prompt","params":{"prompt":[{"type":"text","text":"Fix the café 🚀."}]}}}"#,
                "agy: retrying transport",
                "",
                #"{"dir":"in","msg":{"jsonrpc":"2.0","method":"session/update","params":{"update":{"sessionUpdate":"tool_call","toolCallId":"c1","kind":"read","title":"read_file(a)","status":"in_progress"}}}}"#,
                #"{"dir":"in","msg":{"jsonrpc":"2.0","method":"session/update","params":{"update":{"sessionUpdate":"tool_call_update","toolCallId":"c1","status":"completed"}}}}"#,
                #"{"dir":"in","msg":{"jsonrpc":"2.0","id":3,"result":{"stopReason":"end_turn"}}}"#,
            ]
        case .raw:
            return try chunkedStreamLines(for: .claude)
        }
    }

    private static func firstOffset(of needle: [UInt8], in haystack: [UInt8]) -> Int? {
        guard !needle.isEmpty, haystack.count >= needle.count else { return nil }
        for index in 0...(haystack.count - needle.count) {
            if haystack[index..<(index + needle.count)].elementsEqual(needle) {
                return index
            }
        }
        return nil
    }

    @Test(arguments: [AgentTranscriptPresentation.Format.claude, .codex, .antigravity, .acp, .raw])
    func incrementalParsingMatchesOneShotAcrossChunkBoundaries(format: AgentTranscriptPresentation.Format) throws {
        let lines = try Self.chunkedStreamLines(for: format)
        let bytes = Array(lines.joined(separator: "\n").utf8)
        let accentOffset = try #require(Self.firstOffset(of: Array("é".utf8), in: bytes))
        let emojiOffset = try #require(Self.firstOffset(of: Array("🚀".utf8), in: bytes))

        var schedules: [[Range<Int>]] = [1, 2, 3, 7, 64].map { size in
            stride(from: 0, to: bytes.count, by: size).map { start in
                start..<min(start + size, bytes.count)
            }
        }
        let multiByteCuts = [accentOffset + 1, emojiOffset + 1, emojiOffset + 3, bytes.count]
        var multiByteRanges: [Range<Int>] = []
        var previousCut = 0
        for cut in multiByteCuts {
            multiByteRanges.append(previousCut..<cut)
            previousCut = cut
        }
        schedules.append(multiByteRanges)

        for schedule in schedules {
            var parser = Presentation.Parser(format: format)
            #expect(
                parser.presentation(of: [], streamEnded: false)
                    == Presentation(bytes: [], streamEnded: false, format: format))
            var prefix: [UInt8] = []
            for range in schedule {
                let chunk = bytes[range]
                parser.append(chunk)
                prefix.append(contentsOf: chunk)
                #expect(
                    parser.presentation(of: prefix, streamEnded: false)
                        == Presentation(bytes: prefix, streamEnded: false, format: format))
            }
            let ended = parser.presentation(of: bytes, streamEnded: true)
            #expect(ended == Presentation(bytes: bytes, streamEnded: true, format: format))
            #expect(Array(ended.lines) == lines)
        }
    }
}
