import Foundation
import FreesideAPI

package struct AgentTranscriptPresentation: Sendable, Equatable {
    package struct Call: Identifiable, Sendable, Equatable {
        package enum Kind: Sendable, Equatable {
            case read, edit, run, search, other
        }

        package let id: Int
        package let kind: Kind
        package let verb: String
        package let identifier: String?
        package fileprivate(set) var output: Output?
        package fileprivate(set) var failed = false
        package fileprivate(set) var exitCode: Int?
    }

    package struct Output: Sendable, Equatable {
        package let text: String
        package let lineCount: Int
        package let tail: String?

        package static let longOutputLineCount = 8
        package static let tailLineLimit = 4

        package init(_ text: String) {
            self.text = text
            let lines = text.split(separator: "\n", omittingEmptySubsequences: false)
            lineCount = lines.count
            tail =
                lines.count > Self.longOutputLineCount
                ? lines.suffix(Self.tailLineLimit).joined(separator: "\n") : nil
        }
    }

    package struct Reasoning: Identifiable, Sendable, Equatable {
        package let id: Int
        package let text: String

        package var preview: String {
            text.split(separator: "\n").lazy
                .map { $0.trimmingCharacters(in: .whitespaces) }
                .first { !$0.isEmpty } ?? ""
        }
    }

    package struct Work: Identifiable, Sendable, Equatable {
        package enum Step: Identifiable, Sendable, Equatable {
            case call(Call)
            case reasoning(Reasoning)

            package var id: Int {
                switch self {
                case .call(let call): call.id
                case .reasoning(let reasoning): reasoning.id
                }
            }
        }

        package let steps: [Step]

        package var id: Int { steps[0].id }

        package var calls: [Call] {
            steps.compactMap { step in
                if case .call(let call) = step { return call }
                return nil
            }
        }

        package var summary: String? {
            let calls = calls
            guard calls.count > 1 else { return nil }
            func distinct(_ kind: Call.Kind) -> Int {
                Set(calls.filter { $0.kind == kind }.map { $0.identifier ?? "" }).count
            }
            func count(_ kind: Call.Kind) -> Int { calls.filter { $0.kind == kind }.count }
            func phrase(_ number: Int, _ verb: String, _ noun: String) -> String? {
                guard number > 0 else { return nil }
                return "\(verb) \(number) \(noun)\(number == 1 ? "" : "s")"
            }
            let others = count(.other)
            let parts = [
                phrase(distinct(.read), "read", "file"),
                phrase(distinct(.edit), "edited", "file"),
                phrase(count(.run), "ran", "command"),
                phrase(count(.search), "searched", "pattern"),
                others > 0 ? "\(others) other action\(others == 1 ? "" : "s")" : nil,
            ].compactMap { $0 }
            let sentence = parts.joined(separator: ", ")
            return sentence.prefix(1).uppercased() + sentence.dropFirst()
        }
    }

    package enum Entry: Identifiable, Sendable, Equatable {
        case message(id: Int, text: String)
        case reasoning(Reasoning)
        case work(Work)
        case prompt(id: Int, text: String)
        case toolCall(ToolCall)
        case turnEnding(TurnEnding)
        case note(id: Int, Note)

        package var id: Int {
            switch self {
            case .message(let id, _), .prompt(let id, _), .note(let id, _): id
            case .reasoning(let reasoning): reasoning.id
            case .work(let work): work.id
            case .toolCall(let call): call.id
            case .turnEnding(let ending): ending.id
            }
        }
    }

    package struct Result: Sendable, Equatable {
        package let message: String?
        package let answer: String?
        package let isError: Bool
        package let subtype: String?
    }

    package struct Line: Identifiable, Sendable, Equatable {
        package let id: Int
        package let text: String
    }

    package struct Lines: RandomAccessCollection, Sendable {
        private let bytes: [UInt8]
        private let ranges: [Range<Int>]

        fileprivate init(bytes: [UInt8], ranges: [Range<Int>]) {
            self.bytes = bytes
            self.ranges = ranges
        }

        package var startIndex: Int { ranges.startIndex }
        package var endIndex: Int { ranges.endIndex }

        package subscript(position: Int) -> String {
            String(decoding: bytes[ranges[position]], as: UTF8.self)
        }
    }

    package struct Parser: Sendable, Equatable {
        package let format: Format
        private var builder: Builder
        private var completedLineRanges: [Range<Int>] = []
        private var unreadable: [Line] = []
        private var unfinished: [UInt8] = []
        private var consumedCount = 0

        package init(format: Format = .claude) {
            self.format = format
            builder = Builder(format: format)
        }

        package mutating func append(_ chunk: some Collection<UInt8>) {
            guard !chunk.isEmpty else { return }
            var cursor = chunk.startIndex
            var offset = consumedCount
            while cursor < chunk.endIndex, let newline = chunk[cursor...].firstIndex(of: 10) {
                let segmentLength = chunk.distance(from: cursor, to: newline)
                let lineStart = offset - unfinished.count
                let lineEnd = offset + segmentLength
                completedLineRanges.append(lineStart..<lineEnd)
                let number = completedLineRanges.count
                if unfinished.isEmpty {
                    if segmentLength > 0 {
                        parseCompletedLine(chunk[cursor..<newline], number: number)
                    }
                } else {
                    unfinished.append(contentsOf: chunk[cursor..<newline])
                    parseCompletedLine(unfinished, number: number)
                    unfinished.removeAll(keepingCapacity: true)
                }
                cursor = chunk.index(after: newline)
                offset = lineEnd + 1
            }
            if cursor < chunk.endIndex {
                let remaining = chunk[cursor...]
                unfinished.append(contentsOf: remaining)
                offset += remaining.count
            }
            consumedCount = offset
        }

        package func presentation(of bytes: [UInt8], streamEnded: Bool) -> AgentTranscriptPresentation {
            precondition(bytes.count == consumedCount)
            var builder = builder
            var unreadable = unreadable
            var ranges = completedLineRanges
            var partial = false
            if !unfinished.isEmpty {
                let start = consumedCount - unfinished.count
                ranges.append(start..<consumedCount)
                let number = ranges.count
                if !format.readsEvents {
                    partial = !streamEnded
                } else if let object = (try? JSONSerialization.jsonObject(with: Data(unfinished))) as? [String: Any] {
                    if !builder.apply(object) {
                        unreadable.append(Line(id: number, text: String(decoding: unfinished, as: UTF8.self)))
                    }
                } else if !streamEnded {
                    partial = true
                } else {
                    unreadable.append(Line(id: number, text: String(decoding: unfinished, as: UTF8.self)))
                }
            } else if ranges.isEmpty {
                ranges.append(0..<0)
            }
            let entries: [Entry]
            var result: Result?
            var underWay: Call?
            var contextUse: ContextUse?
            if format == .acp {
                (entries, contextUse) = builder.acp.finish(streamEnded: streamEnded)
            } else {
                (entries, result, underWay) = builder.finish(streamEnded: streamEnded)
            }
            return AgentTranscriptPresentation(
                entries: entries, underWay: underWay, result: result, contextUse: contextUse,
                reportsTurns: format == .acp, unreadable: unreadable, bytes: bytes, lineRanges: ranges,
                endsWithPartialLine: partial)
        }

        private mutating func parseCompletedLine(_ line: some Collection<UInt8>, number: Int) {
            guard format.readsEvents else { return }
            let object = (try? JSONSerialization.jsonObject(with: Data(line))) as? [String: Any]
            guard let object, builder.apply(object) else {
                unreadable.append(Line(id: number, text: String(decoding: line, as: UTF8.self)))
                return
            }
        }
    }

    package let entries: [Entry]
    package let underWay: Call?
    package let result: Result?
    package let contextUse: ContextUse?
    package let reportsTurns: Bool
    package let unreadable: [Line]
    package let endsWithPartialLine: Bool
    private let bytes: [UInt8]
    private let lineRanges: [Range<Int>]

    package var lines: Lines { Lines(bytes: bytes, ranges: lineRanges) }
    package var byteCount: Int { bytes.count }

    package var failedEnding: String {
        if reportsTurns {
            let showsEnding = entries.contains { entry in
                if case .turnEnding = entry { return true }
                return false
            }
            return showsEnding
                ? "The invocation failed. Each turn above shows its own ending."
                : "The invocation failed, and its transcript shows no turn."
        }
        guard let result else { return "The run ended without a final message." }
        if !result.isError { return "The agent sent a final message, but the invocation failed." }
        if result.subtype == "error_max_turns" { return "The agent stopped at its turn limit." }
        return "The agent's final record reports an error."
    }

    package enum Format: Sendable, Equatable {
        case claude, codex, antigravity, acp, raw

        package init(_ tag: Components.Schemas.InvocationTranscriptFormat) {
            switch tag {
            case .claude_stream_json: self = .claude
            case .codex_jsonl: self = .codex
            case .antigravity_stream_json: self = .antigravity
            case .acp: self = .acp
            case .unknown: self = .raw
            }
        }

        package var readsEvents: Bool { self != .raw }
    }

    static let workspacePrefix = "/workspace"

    private static let bookkeepingTypes: Set<String> = [
        "system", "control_request", "control_response", "rate_limit_event",
    ]

    package init(bytes: [UInt8], streamEnded: Bool, format: Format = .claude) {
        var parser = Parser(format: format)
        parser.append(bytes)
        self = parser.presentation(of: bytes, streamEnded: streamEnded)
    }

    private init(
        entries: [Entry], underWay: Call?, result: Result?, contextUse: ContextUse?, reportsTurns: Bool,
        unreadable: [Line], bytes: [UInt8], lineRanges: [Range<Int>], endsWithPartialLine: Bool
    ) {
        self.entries = entries
        self.underWay = underWay
        self.result = result
        self.contextUse = contextUse
        self.reportsTurns = reportsTurns
        self.unreadable = unreadable
        self.bytes = bytes
        self.lineRanges = lineRanges
        self.endsWithPartialLine = endsWithPartialLine
    }

    private struct Builder: Sendable, Equatable {
        enum Item: Sendable, Equatable {
            case message(id: Int, text: String)
            case reasoning(Reasoning)
            case call(index: Int)
        }

        let format: Format
        var acp = ACPTranscriptReader()
        var items: [Item] = []
        var calls: [Call] = []
        var callIndexByToolUseID: [String: Int] = [:]
        var itemPositionByEventKey: [String: Int] = [:]
        var answered: Set<Int> = []
        var structuredInputs: [Int: String] = [:]
        var result: Result?
        var nextID = 0

        init(format: Format) { self.format = format }

        mutating func apply(_ object: [String: Any]) -> Bool {
            switch format {
            case .claude: applyClaude(object)
            case .codex: applyCodex(object)
            case .antigravity: applyAntigravity(object)
            case .acp: acp.apply(object)
            case .raw: false
            }
        }

        private mutating func applyClaude(_ object: [String: Any]) -> Bool {
            guard let type = object["type"] as? String else { return false }
            if AgentTranscriptPresentation.bookkeepingTypes.contains(type) { return true }
            if object["parent_tool_use_id"] is String { return true }
            switch type {
            case "assistant": return applyAssistant(object)
            case "user": return applyUser(object)
            case "result":
                guard let isError = object["is_error"] as? Bool else { return false }
                let answer = Self.formattedJSON(object["structured_output"])
                result = Result(
                    message: Self.message(object["result"] as? String, besideAnswer: answer), answer: answer,
                    isError: isError, subtype: object["subtype"] as? String)
                return true
            default: return false
            }
        }

        private mutating func applyCodex(_ object: [String: Any]) -> Bool {
            switch object["type"] as? String {
            case "thread.started", "turn.started", "turn.completed":
                return true
            case "turn.failed":
                let reason = (object["error"] as? [String: Any])?["message"] as? String
                items.append(.message(id: newID(), text: "Turn failed" + (reason.map { ": \($0)" } ?? "")))
                return true
            case "item.started", "item.updated", "item.completed":
                guard let item = object["item"] as? [String: Any], let key = item["id"] as? String else { return false }
                switch item["type"] as? String {
                case "agent_message":
                    guard let text = item["text"] as? String else { return false }
                    if !Self.isBlank(text) {
                        showMessage(ReviewEvidencePresentation.messageReading(text).text, key: key)
                    }
                case "reasoning":
                    guard let text = item["text"] as? String else { return false }
                    if !Self.isBlank(text) { showReasoning(text, key: key) }
                case "command_execution":
                    guard let command = item["command"] as? String else { return false }
                    let status = item["status"] as? String
                    let exitCode = item["exit_code"] as? Int
                    var call = Call(id: existingID(key) ?? newID(), kind: .run, verb: "Ran", identifier: command)
                    let finished = exitCode != nil || (status != nil && status != "in_progress")
                    if finished {
                        call.output = Self.output(item["aggregated_output"] as? String)
                        call.exitCode = exitCode
                        call.failed = status == "failed" || exitCode.map { $0 != 0 } ?? false
                    }
                    showCall(call, answered: finished, key: key)
                case "error":
                    guard let message = item["message"] as? String else { return false }
                    showMessage(message, key: key)
                default:
                    return false
                }
                return true
            default:
                return false
            }
        }

        private mutating func applyAntigravity(_ object: [String: Any]) -> Bool {
            switch object["event"] as? String {
            case "init":
                return true
            case "step_update":
                guard let step = object["step_update"] as? [String: Any], let index = step["step_index"] as? Int,
                    let state = step["state"] as? String
                else { return false }
                let key = String(index)
                switch step["step_type"] as? String {
                case "user_input":
                    return true
                case "tool":
                    let info = step["tool_info"] as? [String: Any]
                    let id = existingID(key) ?? newID()
                    var call =
                        if let command = (info?["parameters"] as? [String: Any])?["CommandLine"] as? String {
                            Call(id: id, kind: .run, verb: "Ran", identifier: command)
                        } else {
                            Call(id: id, kind: .other, verb: step["tool_name"] as? String ?? "Tool", identifier: nil)
                        }
                    let finished = state != "ACTIVE"
                    if finished {
                        call.output = Self.output(info?["output"] as? String)
                        call.failed = state != "DONE"
                    }
                    showCall(call, answered: finished, key: key)
                    return true
                case "agent_response":
                    if let text = step["text_delta"] as? String, !Self.isBlank(text) {
                        showMessage(ReviewEvidencePresentation.messageReading(text).text, key: key)
                    }
                    return true
                case "finish":
                    if state != "DONE" { showMessage("Turn ended: \(state)", key: key) }
                    return true
                default:
                    return false
                }
            case "result":
                guard let payload = object["result"] as? [String: Any] else { return false }
                let answer = Self.formattedJSON(payload["structured_output"])
                result = Result(
                    message: Self.message(payload["response"] as? String, besideAnswer: answer), answer: answer,
                    isError: payload["status"] as? String != "SUCCESS", subtype: nil)
                return true
            default:
                return false
            }
        }

        private mutating func newID() -> Int {
            defer { nextID += 1 }
            return nextID
        }

        private func existingID(_ key: String) -> Int? {
            guard let position = itemPositionByEventKey[key] else { return nil }
            switch items[position] {
            case .message(let id, _): return id
            case .reasoning(let reasoning): return reasoning.id
            case .call(let index): return calls[index].id
            }
        }

        private mutating func place(_ item: Item, key: String) {
            if let position = itemPositionByEventKey[key] {
                items[position] = item
            } else {
                itemPositionByEventKey[key] = items.count
                items.append(item)
            }
        }

        private mutating func showMessage(_ text: String, key: String) {
            place(.message(id: existingID(key) ?? newID(), text: text), key: key)
        }

        private mutating func showReasoning(_ text: String, key: String) {
            place(.reasoning(Reasoning(id: existingID(key) ?? newID(), text: text)), key: key)
        }

        private mutating func showCall(_ call: Call, answered isAnswered: Bool, key: String) {
            let index: Int
            if let position = itemPositionByEventKey[key], case .call(let existing) = items[position] {
                index = existing
                calls[index] = call
            } else {
                index = calls.count
                calls.append(call)
            }
            if isAnswered { answered.insert(index) } else { answered.remove(index) }
            place(.call(index: index), key: key)
        }

        private static func isBlank(_ text: String) -> Bool {
            text.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
        }

        private static func output(_ text: String?) -> Output? {
            guard let text, !text.isEmpty else { return nil }
            return Output(text)
        }

        private static func message(_ text: String?, besideAnswer answer: String?) -> String? {
            guard let answer, let text,
                formattedJSON(try? JSONSerialization.jsonObject(with: Data(text.utf8), options: .fragmentsAllowed))
                    == answer
            else { return text }
            return nil
        }

        private mutating func applyAssistant(_ object: [String: Any]) -> Bool {
            guard let message = object["message"] as? [String: Any],
                let content = message["content"] as? [[String: Any]]
            else { return false }
            var newItems: [Item] = []
            var newCalls: [(toolUseID: String, call: Call)] = []
            var newStructuredInputs: [Int: String] = [:]
            var id = nextID
            for block in content {
                defer { id += 1 }
                switch block["type"] as? String {
                case "text":
                    guard let text = block["text"] as? String else { return false }
                    if !text.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty {
                        newItems.append(.message(id: id, text: text))
                    }
                case "thinking":
                    guard let text = block["thinking"] as? String else { return false }
                    if !text.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty {
                        newItems.append(.reasoning(Reasoning(id: id, text: text)))
                    }
                case "redacted_thinking":
                    continue
                case "tool_use":
                    guard let toolUseID = block["id"] as? String, let name = block["name"] as? String
                    else { return false }
                    let input = block["input"] as? [String: Any] ?? [:]
                    let index = calls.count + newCalls.count
                    if name == "StructuredOutput" {
                        newStructuredInputs[index] = Self.formattedJSON(block["input"])
                    }
                    newItems.append(.call(index: index))
                    newCalls.append((toolUseID, Self.call(name: name, input: input, id: id)))
                default:
                    return false
                }
            }
            for (toolUseID, call) in newCalls {
                callIndexByToolUseID[toolUseID] = calls.count
                calls.append(call)
            }
            items.append(contentsOf: newItems)
            structuredInputs.merge(newStructuredInputs) { _, new in new }
            nextID = id
            return true
        }

        private mutating func applyUser(_ object: [String: Any]) -> Bool {
            guard let message = object["message"] as? [String: Any] else { return false }
            if message["content"] is String { return true }
            guard let content = message["content"] as? [[String: Any]] else { return false }
            var results: [(index: Int, output: String, failed: Bool)] = []
            for block in content {
                switch block["type"] as? String {
                case "tool_result":
                    guard let toolUseID = block["tool_use_id"] as? String,
                        let index = callIndexByToolUseID[toolUseID]
                    else { return false }
                    results.append(
                        (index, Self.resultText(block["content"]), block["is_error"] as? Bool ?? false))
                case "text", "image":
                    continue
                default:
                    return false
                }
            }
            for (index, output, failed) in results {
                answered.insert(index)
                calls[index].output = output.isEmpty ? nil : Output(output)
                calls[index].failed = failed
                if failed, calls[index].kind == .run { calls[index].exitCode = Self.exitCode(output) }
            }
            return true
        }

        func finish(streamEnded: Bool) -> ([Entry], Result?, Call?) {
            var items = items
            var underWay: Call?
            if !streamEnded, case .call(let index)? = items.last, !answered.contains(index) {
                items.removeLast()
                underWay = Self.underWay(calls[index])
            }
            if let answer = result?.answer {
                items.removeAll { item in
                    if case .call(let index) = item { structuredInputs[index] == answer } else { false }
                }
            }
            if let final = result?.message?.trimmingCharacters(in: .whitespacesAndNewlines),
                case .message(_, let last)? = items.last,
                last.trimmingCharacters(in: .whitespacesAndNewlines) == final
            {
                items.removeLast()
            }
            var entries: [Entry] = []
            var run: [Work.Step] = []
            func flush() {
                let firstCall = run.firstIndex { if case .call = $0 { true } else { false } }
                let lastCall = run.lastIndex { if case .call = $0 { true } else { false } }
                for (offset, step) in run.enumerated() {
                    guard case .reasoning(let reasoning) = step else { continue }
                    if let firstCall, offset > firstCall { break }
                    entries.append(.reasoning(reasoning))
                }
                if let firstCall, let lastCall {
                    entries.append(.work(Work(steps: Array(run[firstCall...lastCall]))))
                    for case .reasoning(let reasoning) in run[(lastCall + 1)...] {
                        entries.append(.reasoning(reasoning))
                    }
                }
                run = []
            }
            for item in items {
                switch item {
                case .message(let id, let text):
                    flush()
                    entries.append(.message(id: id, text: text))
                case .reasoning(let reasoning):
                    run.append(.reasoning(reasoning))
                case .call(let index):
                    run.append(.call(calls[index]))
                }
            }
            flush()
            return (entries, result, underWay)
        }

        private static func underWay(_ call: Call) -> Call {
            let verb =
                switch call.kind {
                case .run: "Running"
                case .read: "Reading"
                case .edit: "Editing"
                case .search: "Searching"
                case .other: call.verb
                }
            return Call(id: call.id, kind: call.kind, verb: verb, identifier: call.identifier)
        }

        private static func call(name: String, input: [String: Any], id: Int) -> Call {
            func string(_ key: String) -> String? { input[key] as? String }
            switch name {
            case "Bash":
                return Call(id: id, kind: .run, verb: "Ran", identifier: string("command"))
            case "Read":
                return Call(id: id, kind: .read, verb: "Read", identifier: relative(string("file_path")))
            case "Edit", "MultiEdit", "Write":
                return Call(id: id, kind: .edit, verb: "Edited", identifier: relative(string("file_path")))
            case "NotebookEdit":
                return Call(id: id, kind: .edit, verb: "Edited", identifier: relative(string("notebook_path")))
            case "Grep", "Glob":
                return Call(id: id, kind: .search, verb: "Searched", identifier: string("pattern"))
            default:
                return Call(id: id, kind: .other, verb: name, identifier: nil)
            }
        }

        private static func relative(_ path: String?) -> String? {
            guard let path else { return nil }
            if path == workspacePrefix { return "." }
            if path.hasPrefix(workspacePrefix + "/") { return String(path.dropFirst(workspacePrefix.count + 1)) }
            return path
        }

        private static func resultText(_ content: Any?) -> String {
            if let text = content as? String { return text }
            guard let blocks = content as? [[String: Any]] else { return "" }
            return blocks.compactMap { block in
                switch block["type"] as? String {
                case "text": block["text"] as? String
                case "image": "[Image]"
                default: nil
                }
            }.joined(separator: "\n")
        }

        private static func formattedJSON(_ value: Any?) -> String? {
            guard let value, !(value is NSNull),
                let data = try? JSONSerialization.data(
                    withJSONObject: value,
                    options: [.prettyPrinted, .sortedKeys, .withoutEscapingSlashes, .fragmentsAllowed])
            else { return nil }
            return String(decoding: data, as: UTF8.self).replacingOccurrences(
                of: #"([\[{])\n\s*([\]}])"#, with: "$1$2", options: .regularExpression)
        }

        private static func exitCode(_ output: String) -> Int? {
            let prefix = "Exit code "
            guard output.hasPrefix(prefix) else { return nil }
            return Int(output.dropFirst(prefix.count).prefix { $0 == "-" || $0.isNumber })
        }
    }
}
