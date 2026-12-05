import Foundation

extension ReviewEvidencePresentation {
    fileprivate init(
        conclusion: Conclusion, entries: [Entry], explanation: String?, terminalState: String?, exitStatus: Int?
    ) {
        self.conclusion = conclusion
        self.entries = entries
        self.explanation = explanation
        self.terminalState = terminalState
        self.exitStatus = exitStatus
    }

    static func antigravity(events: [UInt8], result: [UInt8]?, exitStatus: Int?) -> Self {
        var entries: [Entry] = []
        var stepIndices: [Int: Int] = [:]
        var explanation: String?
        var terminalState: String?
        let decoder = JSONDecoder()
        for (lineNumber, bytes) in events.split(separator: 10, omittingEmptySubsequences: false).enumerated() {
            guard !bytes.isEmpty else { continue }
            let text = String(decoding: bytes, as: UTF8.self)
            let invalid = String(bytes: bytes, encoding: .utf8) == nil
            let line =
                invalid || !hasUniqueObjectKeys(Array(bytes))
                ? nil : try? decoder.decode(AntigravityLine.self, from: Data(bytes))
            var entry = Entry(id: lineNumber, kind: .diagnostic, text: text, invalidUTF8: invalid)
            var stepIndex: Int?
            switch line?.event {
            case "init":
                if let session = line?.session {
                    let parts =
                        ["Review session started"]
                        + [session.model.map { "Model \($0)" }, session.permissionMode.map { "Mode \($0)" }]
                        .compactMap { $0 }
                    entry = Entry(id: lineNumber, kind: .lifecycle, text: parts.joined(separator: " · "))
                }
            case "step_update":
                if let step = line?.stepUpdate {
                    switch step.stepType {
                    case "user_input":
                        entry = Entry(id: lineNumber, kind: .lifecycle, text: "Prompt delivered")
                    case "tool":
                        entry = Entry(
                            id: lineNumber, kind: .command, text: step.toolInfo?.output ?? "",
                            command: step.toolInfo?.parameters?.commandLine ?? step.toolName ?? "Unnamed tool",
                            status: step.state)
                    case "agent_response":
                        if let delta = step.textDelta, !delta.isEmpty {
                            let reading = messageReading(delta)
                            entry = Entry(id: lineNumber, kind: .message, text: reading.text)
                            explanation = reading.explanation
                        } else {
                            let tokens = step.usage?.totalTokens.map { " · \($0) tokens" } ?? ""
                            entry = Entry(id: lineNumber, kind: .lifecycle, text: "Model step" + tokens)
                        }
                    case "finish":
                        let state = step.state == "DONE" ? "Turn finished" : "Turn ended: \(step.state)"
                        terminalState = state
                        entry = Entry(id: lineNumber, kind: .lifecycle, text: state)
                    default: break
                    }
                    if !entry.isDiagnostic { stepIndex = step.stepIndex }
                }
            case "result":
                if let payload = antigravityResultPayload(Array(bytes)) {
                    entry = Entry(id: lineNumber, kind: .lifecycle, text: antigravityResultSummary(payload))
                }
            default: break
            }
            if let stepIndex, let index = stepIndices[stepIndex] {
                if !(entries[index].kind == .message && entry.kind == .lifecycle) { entries[index] = entry }
            } else {
                if let stepIndex { stepIndices[stepIndex] = entries.count }
                entries.append(entry)
            }
        }
        return .init(
            conclusion: antigravityConclusion(from: result), entries: entries, explanation: explanation,
            terminalState: terminalState, exitStatus: exitStatus)
    }

    static func antigravityConclusion(from bytes: [UInt8]?) -> Conclusion {
        guard let bytes, !bytes.isEmpty else { return .absent }
        guard let payload = antigravityResultPayload(bytes) else { return .unreadable }
        guard payload["status"] as? String == "SUCCESS", let answer = payload["structured_output"],
            !(answer is NSNull)
        else { return .failed(payload["response"] as? String) }
        guard JSONSerialization.isValidJSONObject(answer),
            let data = try? JSONSerialization.data(withJSONObject: answer)
        else { return .unreadable }
        return conclusion(from: Array(data))
    }

    private static func antigravityResultPayload(_ bytes: [UInt8]) -> [String: Any]? {
        guard String(bytes: bytes, encoding: .utf8) != nil, hasUniqueObjectKeys(bytes),
            let object = try? JSONSerialization.jsonObject(with: Data(bytes)) as? [String: Any],
            object["event"] as? String == "result"
        else { return nil }
        return object["result"] as? [String: Any]
    }

    private static func antigravityResultSummary(_ payload: [String: Any]) -> String {
        let status = (payload["status"] as? String).map { "Result: \($0)" } ?? "Result"
        let findings =
            ((payload["structured_output"] as? [String: Any])?["findings"] as? [Any]).map { "\($0.count) findings" }
            ?? "no structured answer"
        let usage = payload["usage"] as? [String: Any] ?? [:]
        let tokens = [("input_tokens", "input"), ("output_tokens", "output"), ("total_tokens", "total")]
            .compactMap { key, label in (usage[key] as? Int).map { "\($0) \(label)" } }
        return ([status, findings] + (tokens.isEmpty ? [] : [tokens.joined(separator: ", ") + " tokens"]))
            .joined(separator: " · ")
    }

    private struct AntigravityLine: Decodable {
        let event: String
        var session: Session?
        var stepUpdate: Step?

        enum CodingKeys: String, CodingKey {
            case event
            case session = "init"
            case stepUpdate = "step_update"
        }

        struct Session: Decodable {
            var model: String?
            var permissionMode: String?

            enum CodingKeys: String, CodingKey {
                case model
                case permissionMode = "permission_mode"
            }
        }

        struct Step: Decodable {
            let stepIndex: Int
            let stepType: String
            let state: String
            var textDelta: String?
            var usage: Usage?
            var toolName: String?
            var toolInfo: ToolInfo?

            enum CodingKeys: String, CodingKey {
                case state, usage
                case stepIndex = "step_index"
                case stepType = "step_type"
                case textDelta = "text_delta"
                case toolName = "tool_name"
                case toolInfo = "tool_info"
            }
        }

        struct Usage: Decodable {
            var totalTokens: Int?

            enum CodingKeys: String, CodingKey { case totalTokens = "total_tokens" }
        }

        struct ToolInfo: Decodable {
            var parameters: Parameters?
            var output: String?
        }

        struct Parameters: Decodable {
            var commandLine: String?

            enum CodingKeys: String, CodingKey { case commandLine = "CommandLine" }
        }
    }
}
