#if canImport(os)
    import os
#endif

package struct SignpostCategory: Sendable {
    package struct IntervalState: @unchecked Sendable {
        #if canImport(os)
            fileprivate let raw: OSSignpostIntervalState
        #endif
    }

    #if canImport(os)
        private let signposter: OSSignposter
    #endif

    package init(_ name: String) {
        #if canImport(os)
            signposter = OSSignposter(subsystem: FreesideSignposts.subsystem, category: name)
        #endif
    }

    package func begin(_ name: StaticString) -> IntervalState {
        #if canImport(os)
            let id = signposter.makeSignpostID()
            return IntervalState(raw: signposter.beginInterval(name, id: id))
        #else
            return IntervalState()
        #endif
    }

    package func end(_ name: StaticString, _ state: IntervalState) {
        #if canImport(os)
            signposter.endInterval(name, state.raw)
        #endif
    }

    package func interval<T>(_ name: StaticString, _ body: () throws -> T) rethrows -> T {
        let state = begin(name)
        defer { end(name, state) }
        return try body()
    }

    package func asyncInterval<T>(
        _ name: StaticString,
        isolation: isolated (any Actor)? = #isolation,
        _ body: () async throws -> T
    ) async rethrows -> T {
        let state = begin(name)
        defer { end(name, state) }
        return try await body()
    }
}

package enum FreesideSignposts {
    package static let subsystem = "ai.freeside.app"

    package static let sync = SignpostCategory("sync")
    package static let cache = SignpostCategory("cache")
    package static let transcript = SignpostCategory("transcript")
    package static let view = SignpostCategory("view")
}
