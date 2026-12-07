import SwiftUI

#if os(iOS)
    import UIKit
#endif

extension View {
    func exactInstant(_ date: Date) -> some View {
        exactStamp(FreesideFormat.exactTime(date))
    }

    func exactInstants(_ start: Date, to end: Date) -> some View {
        exactStamp("\(FreesideFormat.exactTime(start)) to \(FreesideFormat.exactTime(end))")
    }

    func exactInstants(_ labelled: [(label: String, date: Date)]) -> some View {
        exactStamp(labelled.map { "\($0.label) \(FreesideFormat.exactTime($0.date))" }.joined(separator: " · "))
    }

    @ViewBuilder
    private func exactStamp(_ exact: String) -> some View {
        #if os(macOS)
            help(exact)
        #elseif os(iOS)
            copyMenu {
                Button("Copy \(exact)") {
                    UIPasteboard.general.string = exact
                }
            }
        #else
            self
        #endif
    }
}

extension EnvironmentValues {
    @Entry var pinnedNow: Date? = nil
}
