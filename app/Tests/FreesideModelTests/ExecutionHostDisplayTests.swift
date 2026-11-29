import FreesideAPI
import Testing

@testable import FreesideModel

@Suite struct ExecutionHostDisplayTests {
    private typealias Condition = Components.Schemas.ExecutionHostCondition

    /// Each condition has its own words and the reach the contract gives it
    /// (`ExecutionHostCondition`); one this app doesn't know states no reach.
    @Test func everyConditionHasItsOwnWordsAndItsReach() {
        let words = Condition.allCases.map(ExecutionHostDisplay.label)
        #expect(Set(words).count == Condition.allCases.count)
        #expect(words.allSatisfy { !$0.isEmpty && !$0.contains("_") })
        #expect(ExecutionHostDisplay.label(.lost) == "Declared lost")
        #expect(ExecutionHostDisplay.label(.unknown) == "A reason this app doesn't recognize")

        let reaches = Dictionary(grouping: Condition.allCases, by: ExecutionHostDisplay.reach)
        #expect(
            reaches[.everyLaunch]
                == [.no_desktop_session, .unreachable, .proof_not_current, .other_build, .lost])
        #expect(
            reaches[.someLaunches]
                == [.cordoned_count_full, .memory_pressure, .no_desktop_control, .no_simulator])
        #expect(reaches[nil] == [.unknown])
        #expect(ExecutionHostDisplay.reachLabel(.lost) == "closes it to every launch")
        #expect(ExecutionHostDisplay.reachLabel(.no_simulator) == "closes it to some launches")
        #expect(ExecutionHostDisplay.reachLabel(.unknown) == nil)
    }

    @Test func aHostsStateIsItsWidestReach() {
        #expect(ExecutionHostDisplay.state([]) == .open)
        #expect(ExecutionHostDisplay.state([.no_simulator]) == .closed(.someLaunches))
        #expect(ExecutionHostDisplay.state([.no_simulator, .unknown]) == .closed(.someLaunches))
        #expect(ExecutionHostDisplay.state([.other_build, .memory_pressure]) == .closed(.everyLaunch))
        // Never open: the daemon closed it for some reason.
        #expect(ExecutionHostDisplay.state([.unknown]) == .unrecognized)
        #expect(ExecutionHostDisplay.State.open.label == "Open")
        #expect(ExecutionHostDisplay.State.closed(.everyLaunch).label == "Closed to every launch")
        #expect(ExecutionHostDisplay.State.closed(.someLaunches).label == "Closed to some launches")
        #expect(ExecutionHostDisplay.State.unrecognized.label == "May be closed")
    }

    @Test func aHostReadsAsItsNameAndAccount() {
        let names = ExecutionHostNames(ExecutionHostFixtures.hosts())
        #expect(ExecutionHostDisplay.name("daemon", in: names) == "Daemon's host")
        #expect(ExecutionHostDisplay.name("daemon", in: .init()) == "Daemon's host")
        #expect(ExecutionHostDisplay.name(ExecutionHostFixtures.studioID, in: names) == "studio")
        #expect(ExecutionHostDisplay.name("h-removed", in: names) == "h-removed")

        #expect(
            ExecutionHostDisplay.runAccount(.init(daemon_owner: true)) == "Runs as the daemon owner's account")
        #expect(ExecutionHostDisplay.runAccount(.init(name: "runner", daemon_owner: false)) == "Runs as runner")
        #expect(
            ExecutionHostDisplay.runAccount(.init(name: "ops", daemon_owner: true))
                == "Runs as ops, the daemon owner's account")
    }

    /// The daemon's own host is named only once another host is known; any
    /// other host always is.
    @Test func anAttemptNamesTheDaemonsHostOnlyAmongSeveral() {
        let several = ExecutionHostNames(ExecutionHostFixtures.hosts())
        for names in [ExecutionHostNames(), ExecutionHostNames([MockServer.daemonHost])] {
            #expect(ExecutionHostDisplay.attemptHost("daemon", in: names) == nil)
            #expect(ExecutionHostDisplay.attemptHost("h-other", in: names) == "h-other")
            #expect(ExecutionHostDisplay.attemptHost(nil, in: names) == nil)
        }
        #expect(ExecutionHostDisplay.attemptHost("daemon", in: several) == "Daemon's host")
        #expect(ExecutionHostDisplay.attemptHost(ExecutionHostFixtures.studioID, in: several) == "studio")
        #expect(ExecutionHostDisplay.attemptHost(nil, in: several) == nil)
    }
}
