import SwiftUI

enum TranscriptKeyScroll {
    static let keys: Set<KeyEquivalent> = [.space, .pageDown, .pageUp, .downArrow, .upArrow, .home, .end]
    static let line: CGFloat = 40

    struct Geometry: Equatable {
        var offset: CGFloat
        var viewport: CGFloat
        var content: CGFloat
    }

    static func target(for key: KeyEquivalent, shift: Bool, in geometry: Geometry) -> CGFloat? {
        let page = geometry.viewport - line
        let end = max(0, geometry.content - geometry.viewport)
        let target: CGFloat
        switch key {
        case .space: target = geometry.offset + (shift ? -page : page)
        case .pageDown: target = geometry.offset + page
        case .pageUp: target = geometry.offset - page
        case .downArrow: target = geometry.offset + line
        case .upArrow: target = geometry.offset - line
        case .home: target = 0
        case .end: target = end
        default: return nil
        }
        return min(max(0, target), end)
    }
}
