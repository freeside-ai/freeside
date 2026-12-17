#if os(macOS)
    import SwiftUI

    public struct UsageWindow: View {
        public static let id = "usage"

        private let session: AppSession
        private let launchColorScheme: ColorScheme?
        private let launchDynamicTypeSize: DynamicTypeSize?
        private let openSlotWaiters: (String) -> Void
        @Environment(\.dynamicTypeSize) private var systemDynamicTypeSize

        public init(
            session: AppSession, launchInputs: LaunchInputs, openSlotWaiters: @escaping (String) -> Void
        ) {
            FreesideFont.registration
            self.session = session
            self.openSlotWaiters = openSlotWaiters
            launchColorScheme = launchInputs.colorScheme
            launchDynamicTypeSize = launchInputs.dynamicTypeSize
        }

        public var body: some View {
            Group {
                if case .ready(let coordinator) = session.phase {
                    if case .incompatible(let incompatibility) = coordinator.store.freshness {
                        CompatibilityRefusalView(incompatibility: incompatibility, checkAgain: coordinator.refresh)
                            .usageWindowFrame()
                    } else {
                        let model = AccountUsageModel(coordinator: coordinator)
                        UsageWindowContent(
                            model: model, openSlotWaiters: openSlotWaiters
                        )
                        .task { await model.refreshOnOpen() }
                        .id(ObjectIdentifier(coordinator))
                    }
                } else {
                    UsageWindowContent(model: nil)
                }
            }
            .dynamicTypeSize(launchDynamicTypeSize ?? systemDynamicTypeSize)
            .preferredColorScheme(launchColorScheme)
            .textSelection(.enabled)
            .background(Color.ground)
            .tint(.accentText)
        }
    }

    struct UsageWindowContent: View {
        static let width: CGFloat = 640

        let model: AccountUsageModel?
        var openSlotWaiters: (String) -> Void = { _ in }
        var rendersInteractiveControls = true

        var body: some View {
            Group {
                if rendersInteractiveControls {
                    ScrollView { page }
                } else {
                    page
                }
            }
            .usageWindowFrame()
            .background(Color.ground)
        }

        @ViewBuilder private var page: some View {
            if let model {
                UsagePage(model: model, client: .mac, openSlotWaiters: openSlotWaiters)
            } else {
                UnpairedPane(title: "Usage", client: .mac)
                    .frame(maxWidth: .infinity, alignment: .topLeading)
            }
        }
    }

    extension View {
        fileprivate func usageWindowFrame() -> some View {
            frame(width: UsageWindowContent.width)
                .frame(minHeight: 400, maxHeight: .infinity, alignment: .top)
        }
    }
#endif
