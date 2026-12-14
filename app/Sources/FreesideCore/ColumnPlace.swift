#if os(macOS)
    import FreesideModel
    import SwiftUI

    struct ColumnPage: Equatable {
        let surface: NavigationModel.DetailSurface
        let abandonedPages: Int
    }

    @MainActor
    final class ColumnPlaceMemory {
        private var page: ColumnPage?
        private var distance: CGFloat = 0

        func record(_ distance: CGFloat, on page: ColumnPage) {
            self.page = page
            self.distance = distance
        }

        func distance(on page: ColumnPage) -> CGFloat? {
            self.page == page ? distance : nil
        }

        func forget() {
            page = nil
        }
    }

    extension View {
        func keepsColumnPlace(on page: ColumnPage, in memory: ColumnPlaceMemory) -> some View {
            modifier(KeepsColumnPlace(page: page, memory: memory))
        }
    }

    private struct KeepsColumnPlace: ViewModifier {
        let page: ColumnPage
        let memory: ColumnPlaceMemory
        @State private var position: ScrollPosition

        init(page: ColumnPage, memory: ColumnPlaceMemory) {
            self.page = page
            self.memory = memory
            _position = State(
                initialValue: memory.distance(on: page).map { ScrollPosition(y: $0) } ?? ScrollPosition())
        }

        func body(content: Content) -> some View {
            content
                .scrollPosition($position)
                .onScrollGeometryChange(for: CGFloat.self) {
                    $0.contentOffset.y + $0.contentInsets.top
                } action: { _, distanceFromTop in
                    memory.record(distanceFromTop, on: page)
                }
        }
    }
#endif
