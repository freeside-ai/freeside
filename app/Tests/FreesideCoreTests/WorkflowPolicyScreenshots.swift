#if os(macOS)
    import Foundation
    import FreesideAPI

    @testable import FreesideCore

    @MainActor enum WorkflowPolicyScreenshots {
        enum State: CaseIterable {
            case layers
            case unconfirmed
            case failed

            var surface: String {
                switch self {
                case .layers: "workflow"
                case .unconfirmed: "workflow-unconfirmed"
                case .failed: "workflow-failed"
                }
            }
        }

        static func model(_ state: State) async -> WorkflowPolicyModel {
            let server = MockServer()
            let coordinator = SyncCoordinator(
                client: APIClientFactory.mock(server: server), cache: InMemoryCacheStore())
            await coordinator.refresh()
            let model = WorkflowPolicyModel(coordinator: coordinator)
            switch state {
            case .layers:
                break
            case .unconfirmed:
                await server.setBeforeRespond { operation in
                    if operation == "submitCommand" { throw MockServer.ForcedStatus(503) }
                }
                await model.set(.gates_period_issue_comment, to: "true", in: .general)
            case .failed:
                let other = Components.Schemas.ClientCommand(
                    command_id: "cmd-workflow-other", device_id: DeviceFixtures.otherDeviceID,
                    payload: .set_workflow_policy(
                        .init(
                            kind: .set_workflow_policy, scope: .general, project_id: nil,
                            key: .follow_up_filing_period_max_per_run, value: "3", expected_revision: 2)))
                _ = try? await coordinator.store.client.submitCommand(body: .json(other))
                await model.set(.gates_period_issue_comment, to: "true", in: .general)
            }
            return model
        }
    }
#endif
