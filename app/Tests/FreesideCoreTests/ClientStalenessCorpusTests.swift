import Foundation
import FreesideAPI
import Testing

@testable import FreesideCore

@Suite struct ClientStalenessCorpusTests {
    @Test func aNewerTimelineResponseDecaysAPreviouslyLiveObservation() {
        let observedAt = Date(timeIntervalSinceReferenceDate: 1_000)
        let observation = Components.Schemas.InvocationObservation(
            invocation_id: "invocation-1",
            run_id: "run-1",
            status: .running,
            live: true,
            observed_at: observedAt
        )

        let firstResponse = InvocationPresentation(observation, asOf: observedAt.addingTimeInterval(5))
        #expect(firstResponse.label == "Running")
        #expect(firstResponse.symbol == "wave.3.right.circle.fill")

        let laterResponse = InvocationPresentation(observation, asOf: observedAt.addingTimeInterval(45))
        #expect(laterResponse.label == "Observation Gap")
        #expect(laterResponse.symbol == "exclamationmark.triangle")
    }
}
