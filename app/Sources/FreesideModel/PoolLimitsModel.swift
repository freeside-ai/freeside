import FreesideAPI

package struct PoolLimitDraft: Equatable {
    package var unlimited = false
    package var launches = ""
    package var calls = ""

    package init() {}

    package func payload(for pool: String) -> Components.Schemas.SetPoolLimitPayload? {
        func valid(_ text: String) -> Bool {
            text.isEmpty || (text.allSatisfy { $0.isASCII && $0.isNumber } && (Int(text) ?? 0) > 0)
        }
        guard !pool.isEmpty, unlimited || !launches.isEmpty || !calls.isEmpty,
            unlimited || valid(launches), valid(calls)
        else { return nil }
        return .init(
            kind: .set_pool_limit, pool: pool,
            max_parallel_executions: unlimited ? LaunchLimit.unlimited : Int(launches), max_calls_per_site: Int(calls))
    }
}
