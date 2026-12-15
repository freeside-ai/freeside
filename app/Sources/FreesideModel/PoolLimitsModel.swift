import FreesideAPI

package struct PoolLimitDraft: Equatable {
    package var launches = ""
    package var calls = ""

    package init() {}

    package func payload(for pool: String) -> Components.Schemas.SetPoolLimitPayload? {
        func valid(_ text: String) -> Bool {
            text.isEmpty || (text.allSatisfy { $0.isASCII && $0.isNumber } && (Int(text) ?? 0) > 0)
        }
        guard !pool.isEmpty, !launches.isEmpty || !calls.isEmpty, valid(launches), valid(calls) else { return nil }
        return .init(
            kind: .set_pool_limit, pool: pool, max_parallel_executions: Int(launches), max_calls_per_site: Int(calls))
    }
}
