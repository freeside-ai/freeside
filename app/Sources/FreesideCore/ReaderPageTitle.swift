import SwiftUI

extension View {
    func readerPageTitle(_ title: String) -> some View {
        #if os(iOS)
            navigationTitle(title)
                .navigationBarTitleDisplayMode(.inline)
                .toolbar(removing: .title)
        #else
            navigationTitle(title)
        #endif
    }
}
