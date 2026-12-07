package struct DiffCounts: Equatable {
    package let added: Int
    package let removed: Int

    package init(added: Int, removed: Int) {
        self.added = added
        self.removed = removed
    }

    package var plain: String { "+\(added) \u{2212}\(removed)" }

    package var spoken: String { "\(added) added, \(removed) removed" }

    package static func plain(_ measurements: [DiffCounts]) -> String {
        measurements.map(\.plain).joined(separator: growthSeparator)
    }

    package static func spoken(_ measurements: [DiffCounts]) -> String {
        measurements.map(\.spoken).joined(separator: ", then ")
    }

    package static let growthSeparator = " \u{2192} "
}
