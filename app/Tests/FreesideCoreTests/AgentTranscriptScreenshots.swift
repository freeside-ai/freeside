#if os(macOS)
    import Foundation
    import SwiftUI

    import FreesideAPI

    @testable import FreesideCore
    @testable import FreesideModel

    @MainActor enum AgentTranscriptScreenshots {
        enum State: CaseIterable {
            case finished
            case open
            case failed
            case end
            case unreadable
            case raw
            case running
            case structured
            case structuredFailed
            case steering
            case steeringWaiting
            case steeringDraft
            case steeringRetry
            case unsent
            case acpRunning
            case acpFinished
            case acpOpen

            var surface: String {
                switch self {
                case .finished: "agent-transcript-finished"
                case .open: "agent-transcript-open"
                case .failed: "agent-transcript-failed"
                case .end: "agent-transcript-end"
                case .unreadable: "agent-transcript-unreadable"
                case .raw: "agent-transcript-raw"
                case .running: "agent-transcript-running"
                case .structured: "agent-transcript-structured"
                case .structuredFailed: "agent-transcript-structured-failed"
                case .steering: "agent-transcript-steering"
                case .steeringWaiting: "agent-transcript-steering-waiting"
                case .steeringDraft: "agent-transcript-steering-draft"
                case .steeringRetry: "agent-transcript-steering-retry"
                case .unsent: "agent-transcript-unsent"
                case .acpRunning: "agent-transcript-acp-running"
                case .acpFinished: "agent-transcript-acp-finished"
                case .acpOpen: "agent-transcript-acp-open"
                }
            }
        }

        static let digest = "sha256:" + String(repeating: "a1", count: 32)

        static func sheet(_ state: State) -> AnyView {
            switch state {
            case .running, .steering, .steeringWaiting, .steeringDraft, .steeringRetry: return runningSheet(state)
            case .acpRunning, .acpFinished, .acpOpen: return acpSheet(state)
            case .finished, .open, .failed, .end, .unreadable, .raw, .structured, .structuredFailed, .unsent: break
            }
            let structured = state == .structured || state == .structuredFailed
            let failed = state == .failed || state == .structuredFailed
            let bytes = Array((structured ? structuredTranscript() : transcript(state)).utf8)
            let presentation = AgentTranscriptPresentation(bytes: bytes, streamEnded: true)
            let sheet = AgentTranscriptSheet(
                digest: digest, bytes: bytes, mediaType: "application/jsonl",
                title: structured ? "First Draft · Attempt 1" : "Implementation · Attempt 1",
                outcome: failed ? .failed : .finished,
                workingTime: structured ? 3 * 60 : failed ? 9 * 60 : 16 * 60,
                prompt: state == .raw ? nil : structured ? specificationPrompt : prompt,
                unsent: state == .unsent
                    ? UnsentWriterMessage(
                        text: followUp, reason: "The agent stopped before this message was sent.",
                        rendersInteractiveControls: false) : nil,
                folds: AgentTranscriptFoldPreferences(defaults: nil, open: [digest: openFolds(state, presentation)]),
                presentation: presentation, showsRaw: state == .raw, rendersScrollableContent: false,
                screenshotHeight: state == .end || state == .raw ? 560 : nil)
            return AnyView(sheet)
        }

        private static func runningSheet(_ state: State) -> AnyView {
            let bytes = Array(transcript(.running).utf8)
            let now = Date(timeIntervalSince1970: 1_795_000_000)
            var running = AgentTranscriptSheet.Running(
                presentation: AgentTranscriptPresentation(bytes: bytes, streamEnded: false),
                startedAt: now.addingTimeInterval(-(4 * 60 + 12)), now: now)
            if state == .steeringWaiting {
                running.presentation = nil
                running.notice = "Waiting for the agent’s transcript"
            }
            let messages: [Components.Schemas.OperatorMessage]
            switch state {
            case .steering:
                messages = [
                    operatorMessage(1, steer, at: now.addingTimeInterval(-90), state: .delivered),
                    operatorMessage(
                        2, followUp, at: now.addingTimeInterval(-20), state: .refused, refusal: .input_closed),
                ]
            case .steeringWaiting:
                messages = [operatorMessage(1, steer, at: now.addingTimeInterval(-90), state: .delivered)]
            default:
                messages = []
            }
            let draft =
                switch state {
                case .steering, .steeringRetry: followUp
                case .steeringDraft: longDraft
                default: ""
                }
            let notice: String? =
                switch state {
                case .steering: "Not sent. The agent had finished its turn and stopped taking messages."
                case .steeringRetry: "The daemon didn’t answer. Retry sends the same message again."
                default: nil
                }
            let composer =
                state == .running
                ? nil
                : WriterMessageComposer(
                    draft: .constant(draft), canSend: !draft.isEmpty, showsRetry: state == .steeringRetry,
                    canRetry: true, sending: false, notice: notice, send: {}, retry: {},
                    rendersInteractiveControls: false)
            return AnyView(
                AgentTranscriptSheet(
                    digest: digest, bytes: [], mediaType: "application/jsonl", title: "Implementation · Attempt 1",
                    outcome: .running, prompt: prompt, running: running, operatorMessages: messages,
                    composer: composer, folds: AgentTranscriptFoldPreferences(defaults: nil, open: [:]),
                    rendersScrollableContent: false))
        }

        private static func acpSheet(_ state: State) -> AnyView {
            let isRunning = state == .acpRunning
            let bytes = Array(acpTranscript(ended: !isRunning).utf8)
            let now = Date(timeIntervalSince1970: 1_795_000_000)
            let presentation = AgentTranscriptPresentation(bytes: bytes, streamEnded: !isRunning, format: .acp)
            let running = AgentTranscriptSheet.Running(
                presentation: presentation, startedAt: now.addingTimeInterval(-(4 * 60 + 12)), now: now)
            return AnyView(
                AgentTranscriptSheet(
                    digest: digest, bytes: bytes, mediaType: "application/jsonl", title: "Implementation · Attempt 1",
                    outcome: isRunning ? .running : .finished, format: .acp, workingTime: isRunning ? nil : 16 * 60,
                    prompt: prompt, running: isRunning ? running : nil,
                    operatorMessages: [operatorMessage(1, steer, at: now.addingTimeInterval(-90), state: .delivered)],
                    folds: AgentTranscriptFoldPreferences(
                        defaults: nil, open: [digest: openFolds(state, presentation)]),
                    presentation: presentation, rendersScrollableContent: false))
        }

        private static let steer = "Keep the probe’s retry as it is; only move the bind."
        private static let longDraft =
            "Before you finish:\n1. Run go vet on rig/.\n2. Say which tests you skipped, and why the staging database was needed for them."
        private static let followUp = "Also run go vet on rig/ before you finish."

        private static func operatorMessage(
            _ ordinal: Int64, _ text: String, at recordedAt: Date, state: Components.Schemas.OperatorMessageState,
            refusal: Components.Schemas.OperatorMessageRefusal? = nil
        ) -> Components.Schemas.OperatorMessage {
            .init(
                command_id: "cmd-steer-\(ordinal)", sender: "device:mac", run_id: "run-steer",
                invocation_id: "inv-steer-1", text: text, ordinal: ordinal, recorded_at: recordedAt, state: state,
                settled_at: recordedAt.addingTimeInterval(1), refusal: refusal.map { .init(value1: $0) })
        }

        private static func openFolds(_ state: State, _ presentation: AgentTranscriptPresentation) -> Set<String> {
            let works = presentation.entries.compactMap { entry -> AgentTranscriptPresentation.Work? in
                if case .work(let work) = entry { return work }
                return nil
            }
            switch state {
            case .finished, .failed, .raw, .running, .structured, .structuredFailed, .steering, .steeringWaiting,
                .steeringDraft, .steeringRetry, .unsent, .acpRunning, .acpFinished:
                return []
            case .acpOpen:
                return ["worked"]
            case .unreadable:
                return ["unreadable"]
            case .open:
                guard works.count > 1, let failed = works[1].calls.first(where: \.failed) else { return ["worked"] }
                return ["worked", "work-\(works[1].id)", "call-\(failed.id)"]
            case .end:
                guard let last = works.last, let call = last.calls.last else { return ["worked"] }
                return ["worked", "work-\(last.id)", "call-\(call.id)"]
            }
        }

        private static let prompt =
            "Fix the flaky acceptance rig: the probe fires before the fixture server listens. Keep the change to rig/."
        private static let m1 = "I’ll read the rig’s runner and the failing acceptance test first."
        private static let m2 =
            "The rig fails because the probe fires before the fixture server is listening. I’ll move the bind ahead of the probe and add a test for the order."
        private static let m3 =
            "The new test fails as expected before the fix and passes after it. Checking formatting and the rest of the package."
        private static let final =
            "The acceptance rig now starts its fixture server before the first probe, and the three rig tests pass. I did not run the full suite, because it needs the staging database."
        private static let thought =
            "The retry loop hides the race on a fast machine, so the test needs to hold the listener back until the probe has fired once."
        private static let testFailure = """
            Exit code 1
            --- FAIL: TestProbeWaitsForListener (2.01s)
                runner_test.go:88: probe returned before listen:
                    dial tcp 127.0.0.1:41873: connect: connection refused
            FAIL
            FAIL    freeside.example/rig    2.214s
            """

        static func transcript(_ state: State) -> String {
            var lines = [
                record([
                    "type": "system", "subtype": "init", "cwd": "/workspace", "model": "claude-opus-5-5",
                    "tools": ["Task", "Bash", "Edit", "Read", "Write", "Grep", "Glob"],
                ]),
                say(m1),
            ]
            lines += call("t1", "Read", ["file_path": "/workspace/rig/runner.go"], "package rig")
            lines += call("t2", "Read", ["file_path": "/workspace/rig/probe.go"], "package rig")
            lines += call("t3", "Read", ["file_path": "/workspace/rig/runner_test.go"], "package rig")
            lines += call("t4", "Bash", ["command": "go test ./rig/..."], testFailure, isError: true)
            lines += call("t5", "Bash", ["command": "git log --oneline -3 rig/"], "4f1c2e9 Move fixture server")
            lines += [say(m2), think(thought)]
            lines += call("t6", "Edit", ["file_path": "/workspace/rig/runner.go"], "The file has been updated.")
            lines += call("t7", "Edit", ["file_path": "/workspace/rig/runner_test.go"], "The file has been updated.")
            lines += call("t8", "Bash", ["command": "go test ./rig/..."], testFailure, isError: true)
            if state == .failed { return lines.joined(separator: "\n") + "\n" }
            if state == .running {
                lines += call("t9", "Bash", ["command": "gofmt -l rig/"], "")
                lines.append(
                    assistant([
                        "type": "tool_use", "id": "t10", "name": "Bash", "input": ["command": "go test ./rig/..."],
                    ]))
                return lines.joined(separator: "\n") + "\n"
            }
            lines += call("t9", "Bash", ["command": "gofmt -l rig/"], "")
            lines += call("t10", "Bash", ["command": "go test ./rig/..."], "ok  \tfreeside.example/rig\t2.281s")
            lines += call("t11", "Bash", ["command": "git status --short"], " M rig/runner.go\n M rig/runner_test.go")
            lines += [say(m3)]
            if state == .end {
                for round in 1...12 {
                    lines += call("r\(round)a", "Bash", ["command": "go vet ./rig/..."], "")
                    lines += call("r\(round)b", "Grep", ["pattern": "listen"], "rig/runner.go:41")
                    lines += [say("Round \(round) of checks is clean; tightening the probe’s retry next.")]
                }
                let long =
                    (1...2_114).map { "=== RUN   TestCase\($0)" } + [
                        "ok      freeside.example/rig/probe      0.412s",
                        "ok      freeside.example/rig/runner     2.281s",
                        "ok      freeside.example/rig/fixture    0.118s",
                        "PASS",
                    ]
                lines += call("e1", "Bash", ["command": "gofmt -l rig/"], "")
                lines += call("e2", "Bash", ["command": "go test ./... -count=1"], long.joined(separator: "\n"))
            } else {
                lines += call("t12", "Bash", ["command": "go vet ./rig/..."], "")
                lines += call("t13", "Bash", ["command": "go test ./rig/... -run Probe"], "ok")
                lines += call("t14", "Bash", ["command": "go test ./rig/..."], "ok")
                lines += call("t15", "Grep", ["pattern": "probe.Start"], "rig/runner.go:52")
                lines += call("t16", "Glob", ["pattern": "rig/**/*_test.go"], "rig/runner_test.go")
                for (index, tool) in ["TodoWrite", "TodoWrite", "WebFetch", "TodoWrite"].enumerated() {
                    lines += call("o\(index)", tool, [:], "ok")
                }
            }
            if state == .unreadable {
                lines.insert("claude: stream interrupted, reconnecting", at: 12)
                lines.append(record(["type": "stream_event", "event": ["type": "message_delta"]]))
            }
            lines += [
                say(final), record(["type": "result", "subtype": "success", "is_error": false, "result": final]),
            ]
            return lines.joined(separator: "\n") + "\n"
        }

        static func acpTranscript(ended: Bool) -> String {
            let tree = "/Users/Shared/freeside/run-12/tree"
            let diff: [String: Any] = [
                "type": "diff", "path": tree + "/rig/runner.go",
                "oldText": "\tprobe.Start(ctx)\n\tlistener := fixture.Listen()\n",
                "newText": "\tlistener := fixture.Listen()\n\tprobe.Start(ctx)\n",
            ]
            var lines = [
                acp("out", ["id": 2, "method": "session/new", "params": ["cwd": tree]]),
                acp("in", ["id": 2, "result": ["sessionId": "sess-1"]]),
                acpPrompt(4, prompt),
                acpText("agent_thought_chunk", thought),
                acpText("agent_message_chunk", m1),
                acpCall("read-1", "read", "in_progress", "read_file(rig/runner.go)", tree + "/rig/runner.go"),
                acpCall("read-1", nil, "completed", nil, nil),
                acpCall("edit-1", "edit", "pending", "write_file(rig/runner.go)", tree + "/rig/runner.go"),
                acp(
                    "in",
                    [
                        "id": 0, "method": "session/request_permission",
                        "params": [
                            "sessionId": "sess-1",
                            "options": [
                                ["optionId": "allow", "name": "Allow", "kind": "allow_once"],
                                ["optionId": "deny", "name": "Deny", "kind": "reject_once"],
                            ],
                            "toolCall": [
                                "toolCallId": "edit-1", "kind": "edit", "title": "write_file(rig/runner.go)",
                                "status": "pending", "content": [diff],
                            ] as [String: Any],
                        ],
                    ]),
                acp(
                    "out", ["id": 0, "result": ["outcome": ["outcome": "selected", "optionId": "deny"]]],
                    policy: "rejected: the call is not a recognized read"),
                acpCall("edit-1", nil, "failed", nil, nil),
                acp(
                    "in",
                    [
                        "id": 4,
                        "result": [
                            "stopReason": "end_turn",
                            "usage": [
                                "inputTokens": 9_100, "outputTokens": 210, "cachedReadTokens": 0,
                                "cachedWriteTokens": 0, "thoughtTokens": 1_237, "totalTokens": 10_547,
                            ],
                        ],
                    ]),
                acpPrompt(5, steer),
                acpText("agent_message_chunk", "I can’t write to rig/. I’ll check where the bind happens instead."),
                acpCall("read-2", "read", "in_progress", "read_file(rig/probe.go)", tree + "/rig/probe.go"),
                acp(
                    "in",
                    [
                        "method": "session/update",
                        "params": [
                            "sessionId": "sess-1",
                            "update": ["sessionUpdate": "usage_update", "used": 12_204, "size": 1_048_576],
                        ],
                    ]),
            ]
            if ended {
                lines += [
                    acpCall("read-2", nil, "completed", nil, nil),
                    acpText(
                        "agent_message_chunk",
                        "The bind belongs ahead of the probe in rig/runner.go. Freeside refused my edit, so nothing changed."
                    ),
                    acp(
                        "in",
                        [
                            "id": 5,
                            "result": [
                                "stopReason": "end_turn",
                                "usage": ["inputTokens": 11_800, "outputTokens": 96, "totalTokens": 12_204],
                            ],
                        ]),
                ]
            }
            return lines.joined(separator: "\n") + "\n"
        }

        private static func acp(_ direction: String, _ frame: [String: Any], policy: String? = nil) -> String {
            var object: [String: Any] = [
                "dir": direction, "msg": frame.merging(["jsonrpc": "2.0"]) { current, _ in current },
            ]
            object["policy"] = policy
            return record(object)
        }

        private static func acpPrompt(_ id: Int, _ text: String) -> String {
            acp(
                "out",
                [
                    "id": id, "method": "session/prompt",
                    "params": ["sessionId": "sess-1", "prompt": [["type": "text", "text": text]]],
                ])
        }

        private static func acpText(_ type: String, _ text: String) -> String {
            acp(
                "in",
                [
                    "method": "session/update",
                    "params": [
                        "sessionId": "sess-1",
                        "update": ["sessionUpdate": type, "content": ["type": "text", "text": text]],
                    ],
                ])
        }

        private static func acpCall(
            _ id: String, _ kind: String?, _ status: String, _ title: String?, _ path: String?
        ) -> String {
            var update: [String: Any] = [
                "sessionUpdate": title == nil ? "tool_call_update" : "tool_call", "toolCallId": id, "status": status,
            ]
            update["kind"] = kind
            update["title"] = title
            update["locations"] = path.map { [["path": $0]] }
            return acp(
                "in", ["method": "session/update", "params": ["sessionId": "sess-1", "update": update]])
        }

        private static let specificationPrompt =
            "Draft an implementation-ready specification for issue #12: the acceptance rig probes before its fixture server listens."
        private static let answer: [String: Any] = [
            "decisions": [Any](), "fetch_requests": [Any](), "reply": NSNull(),
            "specification": [
                "addressals": [Any](),
                "body":
                    "## Objective\n\nStart the fixture server before the first probe.\n\n## Acceptance\n\n- `TestProbeWaitsForListener` passes.",
                "summary": "Bind the fixture server before the rig probes it.",
                "title": "Fix the acceptance rig's probe race",
            ],
        ]

        static func structuredTranscript() -> String {
            var lines = [
                record(["type": "system", "subtype": "init", "cwd": "/workspace", "model": "claude-opus-5-5"]),
                say("I’ll read the rig’s runner before drafting."),
            ]
            lines += call("s1", "Read", ["file_path": "/workspace/rig/runner.go"], "package rig")
            lines += call("s2", "Grep", ["pattern": "probe.Start"], "rig/runner.go:52")
            lines += call("s3", "StructuredOutput", answer, "Structured output provided successfully")
            lines.append(
                record([
                    "type": "result", "subtype": "success", "is_error": false, "result": record(answer),
                    "structured_output": answer,
                ]))
            return lines.joined(separator: "\n") + "\n"
        }

        private static func record(_ object: [String: Any]) -> String {
            let data = (try? JSONSerialization.data(withJSONObject: object, options: [.sortedKeys])) ?? Data()
            return String(decoding: data, as: UTF8.self)
        }

        private static func assistant(_ block: [String: Any]) -> String {
            record([
                "type": "assistant", "parent_tool_use_id": NSNull(),
                "message": ["role": "assistant", "content": [block]],
            ])
        }

        private static func say(_ text: String) -> String { assistant(["type": "text", "text": text]) }

        private static func think(_ text: String) -> String {
            assistant(["type": "thinking", "thinking": text, "signature": "sig"])
        }

        private static func call(
            _ id: String, _ name: String, _ input: [String: Any], _ output: String, isError: Bool = false
        ) -> [String] {
            [
                assistant(["type": "tool_use", "id": id, "name": name, "input": input]),
                record([
                    "type": "user", "parent_tool_use_id": NSNull(),
                    "message": [
                        "role": "user",
                        "content": [
                            ["type": "tool_result", "tool_use_id": id, "content": output, "is_error": isError]
                        ],
                    ],
                ]),
            ]
        }
    }
#endif
