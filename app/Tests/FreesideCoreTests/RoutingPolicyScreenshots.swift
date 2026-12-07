#if os(macOS)
    import Foundation
    import FreesideAPI

    @testable import FreesideCore

    @MainActor enum RoutingPolicyScreenshots {
        enum State: CaseIterable {
            case policy
            case differs
            case drainFirst
            case noTree
            case editing
            case editingDrainFirst
            case unconfirmed
            case failed

            var surface: String {
                switch self {
                case .policy: "routing"
                case .differs: "routing-differs"
                case .drainFirst: "routing-drain-first"
                case .noTree: "routing-no-tree"
                case .editing: "routing-editing"
                case .editingDrainFirst: "routing-editing-drain-first"
                case .unconfirmed: "routing-unconfirmed"
                case .failed: "routing-failed"
                }
            }

            var isEditing: Bool {
                switch self {
                case .editing, .editingDrainFirst: true
                case .policy, .differs, .drainFirst, .noTree, .unconfirmed, .failed: false
                }
            }
        }

        static func canvasPolicy() -> Components.Schemas.RoutingPolicy {
            var policy = UsageFixtures.defaultRoutingPolicy()
            let writers = [UsageFixtures.readingCollectorID, UsageFixtures.unsupportedCollectorID]
            policy.roles = [
                .init(role: .specifier, enrollments: writers), .init(role: .implementer, enrollments: writers),
                .init(role: .remediator, enrollments: writers),
                .init(role: .reviewer, enrollments: [UsageFixtures.unsupportedCollectorID]),
            ]
            return policy
        }

        static func model(_ state: State) async -> RoutingPolicyModel {
            let server =
                switch state {
                case .policy: MockServer(routingPolicy: canvasPolicy())
                case .noTree: MockServer(routingPolicy: nil, agentCatalog: UsageFixtures.treelessAgentCatalog())
                case .drainFirst: MockServer(routingPolicy: drainFirstPolicy())
                default: MockServer()
                }
            let coordinator = SyncCoordinator(
                client: APIClientFactory.mock(server: server), cache: InMemoryCacheStore())
            await coordinator.refresh()
            let model = RoutingPolicyModel(coordinator: coordinator)
            switch state {
            case .policy, .differs, .noTree, .drainFirst:
                break
            case .editing:
                edit(model)
            case .editingDrainFirst:
                edit(model)
                model.draft?.drainFirstAccount = UsageFixtures.unsupportedPoolID
            case .unconfirmed:
                await server.setBeforeRespond { operation in
                    if operation == "submitCommand" { throw MockServer.ForcedStatus(503) }
                }
                edit(model)
                await model.save()
            case .failed:
                edit(model)
                let other = Components.Schemas.ClientCommand(
                    command_id: "cmd-routing-other", device_id: DeviceFixtures.otherDeviceID,
                    payload: .set_routing_policy(
                        .init(
                            kind: .set_routing_policy,
                            roles: [.init(role: .implementer, enrollments: [UsageFixtures.unsupportedCollectorID])],
                            expected_revision: 2)))
                _ = try? await coordinator.store.client.submitCommand(body: .json(other))
                await model.save()
            }
            return model
        }

        private static func drainFirstPolicy() -> Components.Schemas.RoutingPolicy {
            var policy = UsageFixtures.defaultRoutingPolicy()
            policy.drain_first_account = UsageFixtures.readingPoolID
            return policy
        }

        private static func edit(_ model: RoutingPolicyModel) {
            model.beginEditing()
            model.draft?.add(UsageFixtures.readingSecondEnrollmentID, to: .implementer)
            model.draft?.move(UsageFixtures.readingSecondEnrollmentID, in: .implementer, by: -1)
            model.draft?.add(UsageFixtures.readingCollectorID, to: .reviewer)
        }
    }
#endif
