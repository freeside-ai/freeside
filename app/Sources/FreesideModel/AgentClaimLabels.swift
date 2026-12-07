package enum AgentClaimLabels {
    package static let summary = "freeside.summary"
    package static let reviewGuide = "freeside.review-guide"
    package static let agentTranscript = "agent-transcript"
    static let addressals = "Addressals"
    package static let specification = "Specification"

    package static func isApprovalMaterial(_ label: String) -> Bool {
        label == addressals || label == specification
    }
}
