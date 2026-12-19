import Foundation

extension AgentTranscriptPresentation {
    package struct ProposedEdit: Sendable, Equatable {
        package let path: String
        package let oldText: String?
        package let newText: String
    }

    package struct Permission: Sendable, Equatable {
        package enum Decision: Sendable, Equatable {
            case allowed
            case refused
            case cancelled
            case unclear(option: String)
        }

        package fileprivate(set) var decision: Decision?
        package fileprivate(set) var reason: String?
        package let edits: [ProposedEdit]
        fileprivate let askedKind: String?

        fileprivate var isDenied: Bool { decision == .refused || decision == .cancelled }
    }

    package struct ToolCall: Identifiable, Sendable, Equatable {
        package enum State: Sendable, Equatable {
            case pending
            case awaitingAnswer
            case allowed
            case running
            case done
            case doneWithoutPermission
            case doneDespiteRefusal
            case failed
            case refused
            case cancelled
            case unanswered
            case unreported
            case unrecognized(String)
        }

        package let id: Int
        package let kind: String?
        package let title: String?
        package let paths: [String]
        package let state: State
        package let permissions: [Permission]
        package let reportedEdits: [ProposedEdit]
        package let output: Output?
    }

    package struct TokenUsage: Sendable, Equatable {
        package let input: Int?
        package let output: Int?
        package let cachedRead: Int?
        package let cachedWrite: Int?
        package let thought: Int?
        package let total: Int?
    }

    package struct ContextUse: Sendable, Equatable {
        package let used: Int
        package let size: Int
    }

    package struct TurnEnding: Identifiable, Sendable, Equatable {
        package enum Failure: Sendable, Equatable {
            case agentError(code: Int, message: String)
            case unreadableReply
            case stopReason(String?)
            case unrequestedCancellation
            case refusedCallDone
            case unapprovedCallDone
        }

        package enum Outcome: Sendable, Equatable {
            case ended
            case refused
            case declined
            case superseded
            case cancelled
            case failed(Failure)
            case cancelling
            case unrecorded(cancelRequested: Bool)
        }

        package let id: Int
        package let outcome: Outcome
        package let usage: TokenUsage?
    }

    package enum Note: Sendable, Equatable {
        case requestFailed(method: String, code: Int, message: String)
        case methodNotOffered(String)
        case unmatchedReply
        case unmatchedAnswer(Permission)
    }
}

struct ACPTranscriptReader: Sendable, Equatable {
    typealias Presentation = AgentTranscriptPresentation

    private enum Item: Sendable, Equatable {
        case prompt(id: Int, text: String)
        case message(id: Int, textIndex: Int)
        case thought(id: Int, textIndex: Int)
        case call(index: Int)
        case ending(turn: Int)
        case note(id: Int, Presentation.Note)
    }

    private struct Turn: Sendable, Equatable {
        let endingID: Int
        var outcome: Presentation.TurnEnding.Outcome?
        var usage: Presentation.TokenUsage?
        var refused = false
        var violation: Presentation.TurnEnding.Failure?
        var cancelRequested = false
    }

    private struct Call: Sendable, Equatable {
        static let kindAllowedInsideTheWorkspace = "read"
        static let kindsNeverAsked: Set<String> = ["search", "think"]
        static let unrecognizedKind = "other"

        let id: Int
        let turn: Int?
        var details = CallDetails()
        var kindsReported: Set<String> = []
        var permissions: [Presentation.Permission] = []
        var reportedDone = false
        var reportedDoneWithoutPermission = false

        var isDenied: Bool { permissions.contains(where: \.isDenied) }

        var lacksPermission: Bool {
            let isAllowed = permissions.contains { $0.decision == .allowed && $0.askedKind == details.kind }
            if isAllowed || details.kind == Self.kindAllowedInsideTheWorkspace { return false }
            return kindsReported.isEmpty || !kindsReported.isSubset(of: Self.kindsNeverAsked)
        }

        func state(settled: Bool) -> Presentation.ToolCall.State {
            if reportedDone, isDenied { return .doneDespiteRefusal }
            if let denial = permissions.last(where: \.isDenied) {
                return denial.decision == .cancelled ? .cancelled : .refused
            }
            if reportedDoneWithoutPermission { return .doneWithoutPermission }
            if let last = permissions.last, last.decision == nil { return settled ? .unanswered : .awaitingAnswer }
            switch details.status {
            case "completed": return .done
            case "failed": return .failed
            case "in_progress": return settled ? .unreported : .running
            case "pending", nil:
                if settled { return .unreported }
                return permissions.last?.decision == .allowed ? .allowed : .pending
            case let other?: return .unrecognized(other)
            }
        }
    }

    private struct CallDetails: Sendable, Equatable {
        var kind: String?
        var title: String?
        var status: String?
        var paths: [String] = []
        var edits: [Presentation.ProposedEdit]?
        var text: String?

        func updated(by newer: Self) -> Self {
            Self(
                kind: newer.kind ?? kind, title: newer.title ?? title, status: newer.status ?? status,
                paths: paths + newer.paths.filter { !paths.contains($0) }, edits: newer.edits ?? edits,
                text: newer.text ?? text)
        }
    }

    private enum RequestID: Hashable, Sendable {
        case number(Int)
        case string(String)
    }

    private struct PermissionRequest {
        let callID: String
        let details: CallDetails
        let options: [String: Presentation.Permission.Decision]
    }

    private enum OwnRequest: Sendable, Equatable {
        case prompt(turn: Int)
        case other(method: String)
    }

    private enum AgentRequest: Sendable, Equatable {
        case permission(call: Int, index: Int, options: [String: Presentation.Permission.Decision])
        case other(method: String)
    }

    private enum Response {
        case result([String: Any]?)
        case error(code: Int, message: String)
    }

    private enum Event {
        case prompt(RequestID, String)
        case ownRequest(RequestID, method: String, workspace: String?)
        case cancel
        case answer(RequestID, Response, policy: String?)
        case reply(RequestID, Response)
        case permission(RequestID, PermissionRequest)
        case agentRequest(RequestID, method: String)
        case message(String)
        case thought(String)
        case call(String, CallDetails, announced: Bool)
        case context(Presentation.ContextUse)
        case metadata
    }

    private struct Malformed: Error {}

    private var items: [Item] = []
    private var texts: [String] = []
    private var calls: [Call] = []
    private var callIndexByToolCallID: [String: Int] = [:]
    private var turns: [Turn] = []
    private var ownRequests: [RequestID: OwnRequest] = [:]
    private var agentRequests: [RequestID: AgentRequest] = [:]
    private var workspace: String?
    private var contextUse: Presentation.ContextUse?
    private var nextID = 0

    private var openTurn: Int? { turns.indices.last.flatMap { turns[$0].outcome == nil ? $0 : nil } }

    mutating func apply(_ object: [String: Any]) -> Bool {
        guard let event = try? Self.event(object) else { return false }
        record(event)
        return true
    }

    func finish(streamEnded: Bool) -> (entries: [Presentation.Entry], contextUse: Presentation.ContextUse?) {
        var entries: [Presentation.Entry] = items.compactMap { item in
            switch item {
            case .prompt(let id, let text): return .prompt(id: id, text: text)
            case .message(let id, let index):
                return Self.isBlank(texts[index]) ? nil : .message(id: id, text: texts[index])
            case .thought(let id, let index):
                return Self.isBlank(texts[index]) ? nil : .reasoning(.init(id: id, text: texts[index]))
            case .call(let index): return .toolCall(shown(calls[index], streamEnded: streamEnded))
            case .ending(let turn): return turns[turn].outcome.map { .turnEnding(ending(of: turn, $0)) }
            case .note(let id, let note): return .note(id: id, note)
            }
        }
        if let open = openTurn {
            if streamEnded {
                entries.append(
                    .turnEnding(ending(of: open, .unrecorded(cancelRequested: turns[open].cancelRequested))))
            } else if turns[open].cancelRequested {
                entries.append(.turnEnding(ending(of: open, .cancelling)))
            }
        }
        return (entries, contextUse)
    }

    private func ending(
        of turn: Int, _ outcome: Presentation.TurnEnding.Outcome
    ) -> Presentation.TurnEnding {
        .init(id: turns[turn].endingID, outcome: outcome, usage: turns[turn].usage)
    }

    private func shown(_ call: Call, streamEnded: Bool) -> Presentation.ToolCall {
        let settled = streamEnded || call.turn.map { turns[$0].outcome != nil } ?? false
        let asked = call.permissions.flatMap(\.edits)
        var paths: [String] = []
        for path in call.details.paths where !paths.contains(path) { paths.append(path) }
        return .init(
            id: call.id, kind: call.details.kind, title: call.details.title, paths: paths,
            state: call.state(settled: settled), permissions: call.permissions,
            reportedEdits: (call.details.edits ?? []).filter { !asked.contains($0) },
            output: call.details.text.flatMap { $0.isEmpty ? nil : .init($0) })
    }

    private mutating func newID() -> Int {
        defer { nextID += 1 }
        return nextID
    }

    private mutating func record(_ event: Event) {
        switch event {
        case .prompt(let id, let text):
            if let open = openTurn {
                end(open, turns[open].violation.map { .failed($0) } ?? .superseded)
            }
            items.append(.prompt(id: newID(), text: text))
            turns.append(Turn(endingID: newID()))
            ownRequests[id] = .prompt(turn: turns.count - 1)
        case .ownRequest(let id, let method, let workspace):
            if let workspace { self.workspace = workspace }
            ownRequests[id] = .other(method: method)
        case .cancel:
            if let open = openTurn { turns[open].cancelRequested = true }
        case .answer(let id, let response, let policy):
            recordAnswer(id, response, policy: policy)
        case .reply(let id, let response):
            recordReply(id, response)
        case .permission(let id, let request):
            var details = request.details
            details.status = nil
            details.edits = nil
            let index = update(request.callID, with: details)
            calls[index].permissions.append(
                .init(
                    decision: nil, reason: nil, edits: (request.details.edits ?? []).map(relative),
                    askedKind: calls[index].details.kind))
            agentRequests[id] = .permission(
                call: index, index: calls[index].permissions.count - 1, options: request.options)
        case .agentRequest(let id, let method):
            agentRequests[id] = .other(method: method)
        case .message(let text):
            if case .message(_, let index)? = items.last {
                texts[index] += text
            } else {
                texts.append(text)
                items.append(.message(id: newID(), textIndex: texts.count - 1))
            }
        case .thought(let text):
            if case .thought(_, let index)? = items.last {
                texts[index] += text
            } else {
                texts.append(text)
                items.append(.thought(id: newID(), textIndex: texts.count - 1))
            }
        case .call(let callID, let details, let announced):
            let index = update(callID, with: details)
            if announced, calls[index].kindsReported.isEmpty {
                calls[index].kindsReported.insert(Call.unrecognizedKind)
            }
            guard details.status == "completed" else { return }
            calls[index].reportedDone = true
            if calls[index].lacksPermission { calls[index].reportedDoneWithoutPermission = true }
            guard let open = openTurn else { return }
            if calls[index].isDenied {
                turns[open].violation = .refusedCallDone
            } else if calls[index].lacksPermission, !calls[index].kindsReported.isEmpty {
                turns[open].violation = .unapprovedCallDone
            }
        case .context(let use):
            contextUse = use
        case .metadata:
            return
        }
    }

    private mutating func update(_ callID: String, with details: CallDetails) -> Int {
        let index: Int
        if let known = callIndexByToolCallID[callID] {
            index = known
        } else {
            index = calls.count
            callIndexByToolCallID[callID] = index
            calls.append(Call(id: newID(), turn: openTurn))
            items.append(.call(index: index))
        }
        var relativeDetails = details
        relativeDetails.paths = details.paths.map(relative)
        relativeDetails.edits = details.edits?.map(relative)
        calls[index].details = calls[index].details.updated(by: relativeDetails)
        if let kind = calls[index].details.kind { calls[index].kindsReported.insert(kind) }
        return index
    }

    private mutating func recordAnswer(_ id: RequestID, _ response: Response, policy: String?) {
        let request = agentRequests.removeValue(forKey: id)
        if case .other(let method)? = request {
            if case .error = response { items.append(.note(id: newID(), .methodNotOffered(method))) }
            return
        }
        guard case .result(let result) = response, let outcome = result?["outcome"] as? [String: Any] else {
            items.append(.note(id: newID(), .unmatchedReply))
            return
        }
        var options: [String: Presentation.Permission.Decision] = [:]
        if case .permission(_, _, let offered)? = request { options = offered }
        let decision: Presentation.Permission.Decision
        if outcome["outcome"] as? String == "cancelled" {
            decision = .cancelled
        } else {
            let option = outcome["optionId"] as? String ?? ""
            decision = options[option] ?? .unclear(option: option)
        }
        if decision == .refused || decision == .cancelled, let open = openTurn { turns[open].refused = true }
        if case .permission(let call, let index, _)? = request {
            calls[call].permissions[index].decision = decision
            calls[call].permissions[index].reason = policy
        } else {
            items.append(
                .note(
                    id: newID(),
                    .unmatchedAnswer(.init(decision: decision, reason: policy, edits: [], askedKind: nil))))
        }
    }

    private mutating func recordReply(_ id: RequestID, _ response: Response) {
        switch ownRequests.removeValue(forKey: id) {
        case .prompt(let turn):
            guard turns[turn].outcome == nil else { return }
            end(turn, with: response)
        case .other(let method):
            if case .error(let code, let message) = response {
                items.append(.note(id: newID(), .requestFailed(method: method, code: code, message: message)))
            }
        case nil:
            items.append(.note(id: newID(), .unmatchedReply))
        }
    }

    private mutating func end(_ turn: Int, _ outcome: Presentation.TurnEnding.Outcome) {
        turns[turn].outcome = outcome
        items.append(.ending(turn: turn))
    }

    private mutating func end(_ index: Int, with response: Response) {
        let reason: String?
        switch response {
        case .error(let code, let message):
            end(index, .failed(.agentError(code: code, message: message)))
            return
        case .result(nil):
            end(index, .failed(.unreadableReply))
            return
        case .result(let result?):
            do {
                reason = Self.nonEmpty(try Self.optional(result["stopReason"]))
                turns[index].usage = try Self.usage(result["usage"])
            } catch {
                end(index, .failed(.unreadableReply))
                return
            }
        }
        let turn = turns[index]
        if let violation = turn.violation {
            end(index, .failed(violation))
        } else if reason == "cancelled", turn.cancelRequested {
            end(index, .cancelled)
        } else if turn.refused {
            end(index, .refused)
        } else if reason == "refusal" {
            end(index, .declined)
        } else if reason == "cancelled" {
            end(index, .failed(.unrequestedCancellation))
        } else if reason == "end_turn" {
            end(index, .ended)
        } else {
            end(index, .failed(.stopReason(reason)))
        }
    }

    private func relative(_ edit: Presentation.ProposedEdit) -> Presentation.ProposedEdit {
        .init(path: relative(edit.path), oldText: edit.oldText, newText: edit.newText)
    }

    private func relative(_ path: String) -> String {
        guard let workspace, path.hasPrefix(workspace + "/") else { return path }
        return String(path.dropFirst(workspace.count + 1))
    }

    private static func isBlank(_ text: String) -> Bool {
        text.allSatisfy(\.isWhitespace)
    }
}

extension ACPTranscriptReader {
    private static func event(_ object: [String: Any]) throws -> Event {
        let direction: String = try required(object["dir"])
        let frame: [String: Any] = try required(object["msg"])
        let policy: String? = try optional(object["policy"])
        guard frame["jsonrpc"] as? String == "2.0" else { throw Malformed() }
        let id = try frame["id"].map(requestID)
        let method: String? = try optional(frame["method"])
        let response = try response(frame)
        switch (direction, method, id, response) {
        case ("out", let method?, let id?, nil):
            let params: [String: Any] = try required(frame["params"])
            if method == "session/prompt" {
                let blocks: [[String: Any]] = try required(params["prompt"])
                return .prompt(id, try blocks.map(text).joined(separator: "\n"))
            }
            return .ownRequest(
                id, method: method, workspace: method == "session/new" ? try optional(params["cwd"]) : nil)
        case ("out", "session/cancel", nil, nil):
            return .cancel
        case ("out", nil, let id?, let response?):
            return .answer(id, response, policy: policy)
        case ("in", nil, let id?, let response?):
            return .reply(id, response)
        case ("in", "session/request_permission", let id?, nil):
            return .permission(id, try permission(required(frame["params"])))
        case ("in", let method?, let id?, nil):
            return .agentRequest(id, method: method)
        case ("in", "session/update", nil, nil):
            let params: [String: Any] = try required(frame["params"])
            return try update(required(params["update"]))
        default:
            throw Malformed()
        }
    }

    private static func response(_ frame: [String: Any]) throws -> Response? {
        let error: [String: Any]? = try optional(frame["error"])
        switch (frame["result"], error) {
        case (nil, nil): return nil
        case (_ as NSNull, nil): return .result([:])
        case (let result?, nil): return .result(result as? [String: Any])
        case (nil, let error?):
            return .error(code: try integer(error["code"]), message: try required(error["message"]))
        case (_?, _?): throw Malformed()
        }
    }

    private static func update(_ update: [String: Any]) throws -> Event {
        let type: String = try required(update["sessionUpdate"])
        switch type {
        case "agent_message_chunk": return .message(try text(required(update["content"])))
        case "agent_thought_chunk": return .thought(try text(required(update["content"])))
        case "tool_call", "tool_call_update":
            return .call(try toolCallID(update), try callDetails(update), announced: type == "tool_call")
        case "usage_update":
            return .context(.init(used: try count(update["used"]), size: try count(update["size"])))
        case "user_message_chunk", "session_info_update", "config_option_update", "available_commands_update",
            "current_mode_update":
            return .metadata
        default: throw Malformed()
        }
    }

    private static func permission(_ params: [String: Any]) throws -> PermissionRequest {
        let call: [String: Any] = try required(params["toolCall"])
        let offered: [Any] = try optional(params["options"]) ?? []
        var options: [String: AgentTranscriptPresentation.Permission.Decision] = [:]
        for case let option as [String: Any] in offered {
            guard let id = option["optionId"] as? String else { continue }
            let decision: AgentTranscriptPresentation.Permission.Decision =
                switch option["kind"] as? String {
                case "allow_once", "allow_always": .allowed
                case "reject_once", "reject_always": .refused
                default: .unclear(option: id)
                }
            options[id] = options[id].map { $0 == decision ? decision : .unclear(option: id) } ?? decision
        }
        return PermissionRequest(callID: try toolCallID(call), details: try callDetails(call), options: options)
    }

    private static func toolCallID(_ call: [String: Any]) throws -> String {
        let id: String = try required(call["toolCallId"])
        guard !id.isEmpty else { throw Malformed() }
        return id
    }

    private static func callDetails(_ call: [String: Any]) throws -> CallDetails {
        let kind: String? = try optional(call["kind"])
        let title: String? = try optional(call["title"])
        let name: String? = try optional(call["name"])
        let locations: [Any]? = try optional(call["locations"])
        let content: Any? = try optional(call["content"])
        var edits: [AgentTranscriptPresentation.ProposedEdit] = []
        var parts: [String] = []
        for item in content as? [Any] ?? content.map({ [$0] }) ?? [] {
            let item = item as? [String: Any] ?? [:]
            switch item["type"] as? String {
            case "diff":
                guard let path = item["path"] as? String, let newText = item["newText"] as? String else {
                    parts.append("[unreadable diff]")
                    continue
                }
                edits.append(.init(path: path, oldText: item["oldText"] as? String, newText: newText))
            case "content": parts.append((try? text(required(item["content"]))) ?? "[unreadable content]")
            case let type?: parts.append("[\(type)]")
            case nil: parts.append("[unreadable content]")
            }
        }
        return CallDetails(
            kind: kind.map { $0.isEmpty ? Call.unrecognizedKind : $0 }, title: nonEmpty(title) ?? nonEmpty(name),
            status: nonEmpty(try optional(call["status"])),
            paths: (locations ?? []).compactMap { nonEmpty(($0 as? [String: Any])?["path"] as? String) },
            edits: edits.isEmpty ? nil : edits, text: parts.isEmpty ? nil : parts.joined(separator: "\n"))
    }

    private static func nonEmpty(_ text: String?) -> String? { text.flatMap { $0.isEmpty ? nil : $0 } }

    private static func text(_ block: [String: Any]) throws -> String {
        let type: String = try required(block["type"])
        return type == "text" ? try required(block["text"]) : "[\(type)]"
    }

    private static func usage(_ value: Any?) throws -> AgentTranscriptPresentation.TokenUsage? {
        guard let usage: [String: Any] = try optional(value) else { return nil }
        func tokens(_ key: String) throws -> Int? {
            guard let value = usage[key], !(value is NSNull) else { return nil }
            return try count(value)
        }
        return .init(
            input: try tokens("inputTokens"), output: try tokens("outputTokens"),
            cachedRead: try tokens("cachedReadTokens"), cachedWrite: try tokens("cachedWriteTokens"),
            thought: try tokens("thoughtTokens"), total: try tokens("totalTokens"))
    }

    private static func requestID(_ value: Any) throws -> RequestID {
        if let text = value as? String, !text.isEmpty { return .string(text) }
        return .number(try integer(value))
    }

    private static func count(_ value: Any?) throws -> Int {
        let number = try integer(value)
        guard number >= 0 else { throw Malformed() }
        return number
    }

    private static func integer(_ value: Any?) throws -> Int {
        guard let number = value as? Int else { throw Malformed() }
        return number
    }

    private static func required<Value>(_ value: Any?) throws -> Value {
        guard let value: Value = try optional(value) else { throw Malformed() }
        return value
    }

    private static func optional<Value>(_ value: Any?) throws -> Value? {
        guard let value, !(value is NSNull) else { return nil }
        guard let typed = value as? Value else { throw Malformed() }
        return typed
    }
}
