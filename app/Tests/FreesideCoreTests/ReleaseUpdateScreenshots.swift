#if os(macOS)
    import Foundation

    @testable import FreesideCore

    enum ReleaseUpdateScreenshots {
        static func states() throws -> [(name: String, state: ReleaseUpdateState)] {
            func state(
                _ phase: ReleaseUpdateState.Phase, problem: String? = nil, isConfirmingForce: Bool = false,
                hasUnliftedDrain: Bool = false
            ) -> ReleaseUpdateState {
                ReleaseUpdateState(
                    installed: ReleaseFixtures.installed(), channel: .stable, phase: phase, problem: problem,
                    isConfirmingForce: isConfirmingForce, hasUnliftedDrain: hasUnliftedDrain)
            }
            var draining = ReleaseOperationStatus(
                target: .init(channel: .stable, sequence: 8, version: "0.3.0"), phase: .draining, stuck: true,
                keptLaunches: 2,
                blockers: [
                    .init(kind: "execution_launch", id: "run-41c2"), .init(kind: "review_launch", id: "review-7d90"),
                    .init(kind: "publication", id: "publication-12"),
                ])
            let waiting = state(.updating(draining))
            let forcing = state(.updating(draining), isConfirmingForce: true)
            draining.phase = .finished
            draining.outcome = .failed
            draining.recoveryPending = true
            draining.message = "The new daemon didn't start, and the previous database could not be put back yet."
            return [
                ("offered", state(.offered(try ReleaseFixtures.offer()))),
                ("left-drain", state(.offered(try ReleaseFixtures.offer()), hasUnliftedDrain: true)),
                ("refused", state(.idle, problem: ReleaseFeedError.unverifiedFeed.errorDescription)),
                ("downloading", state(.preparing(try ReleaseFixtures.offer(), .downloading(0.42)))),
                ("waiting", waiting),
                ("force", forcing),
                ("recovery", state(.ended(draining))),
            ]
        }
    }
#endif
