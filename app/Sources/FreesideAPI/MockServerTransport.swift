import Foundation
import HTTPTypes
import OpenAPIRuntime

public struct MockServerTransport: ClientTransport {
    public let server: MockServer

    public init(server: MockServer) {
        self.server = server
    }

    public func send(
        _ request: HTTPRequest,
        body: HTTPBody?,
        baseURL: URL,
        operationID: String
    ) async throws -> (HTTPResponse, HTTPBody?) {
        do {
            try await server.runBeforeRespond(operationID)
        } catch let forced as MockServer.ForcedStatus {
            return try Self.json(
                status: .init(code: forced.code),
                body: Components.Schemas._Error(message: "forced status \(forced.code)"))
        }
        let response = try await route(request, body: body, operationID: operationID)
        try await server.runAfterRespond(operationID)
        return response
    }

    private func route(
        _ request: HTTPRequest,
        body: HTTPBody?,
        operationID: String
    ) async throws -> (HTTPResponse, HTTPBody?) {
        var authenticatedDevice: String?
        if !["pairDevice", "previewPairing", "getHealth"].contains(operationID) {
            switch await server.authenticate(
                authorization: request.headerFields[.authorization])
            {
            case .anonymous:
                break
            case .device(let id):
                authenticatedDevice = id
            case .revokedDevice(let id):
                if operationID == "submitCommand", let body {
                    let data = try await Data(collecting: body, upTo: 1 << 20)
                    if let command = try? Self.decodeRequest(
                        Components.Schemas.ClientCommand.self, from: data),
                        let recorded = await server.recordedResultForRevokedRetry(
                            command, deviceID: id)
                    {
                        return try Self.json(status: .ok, body: recorded)
                    }
                }
                return try Self.json(
                    status: .unauthorized,
                    body: Components.Schemas._Error(message: "unauthorized"))
            case .unauthorized:
                return try Self.json(
                    status: .unauthorized,
                    body: Components.Schemas._Error(message: "unauthorized"))
            }
        }
        switch operationID {
        case "getHealth":
            return try Self.json(status: .ok, body: await server.healthStatus())
        case "getSyncRevision":
            let afters =
                URLComponents(string: request.path ?? "")?.queryItems?
                .filter { $0.name == "after" } ?? []
            var after: Int64?
            if !afters.isEmpty {
                guard afters.count == 1, let value = afters[0].value.flatMap({ Int64($0) }), value >= 0 else {
                    return try Self.json(
                        status: .badRequest,
                        body: Components.Schemas._Error(message: "after must be a non-negative integer"))
                }
                after = value
            }
            return try Self.json(status: .ok, body: await server.serverRevision(after: after))
        case "getRestartReadiness":
            return try Self.json(status: .ok, body: await server.restartReadiness())
        case "listAutomations":
            return try Self.json(status: .ok, body: await server.listAutomations())
        case "listExecutionHosts":
            return try Self.json(status: .ok, body: await server.listExecutionHosts())
        case "getSettings":
            return try Self.json(status: .ok, body: await server.settingsSnapshot())
        case "getWorkHours":
            let query: MockWorkHours.Request
            do {
                query = try MockWorkHours.parse(URLComponents(string: request.path ?? "")?.queryItems ?? [])
            } catch {
                return try Self.json(status: .badRequest, body: Components.Schemas._Error(message: error.message))
            }
            guard let hours = await server.workHours(query) else {
                return try Self.json(status: .notFound, body: Components.Schemas._Error(message: "not found"))
            }
            if let breach = MockContractValidation.workHoursBreach(hours, from: query.from, days: query.days) {
                return try Self.json(
                    status: .internalServerError,
                    body: Components.Schemas._Error(message: "work hours failed: \(breach)"))
            }
            return try Self.json(status: .ok, body: hours)
        case "getSyncBootstrap":
            do {
                return try Self.json(
                    status: .ok,
                    body: await server.bootstrapSnapshot())
            } catch let invalid as MockServer.InvalidItemError {
                return try Self.json(
                    status: .internalServerError,
                    body: Components.Schemas._Error(
                        message:
                            "bootstrap reconstruction failed: item \(invalid.itemID): \(invalid.reason)"
                    )
                )
            } catch let invalid as MockServer.InvalidDeliveryError {
                return try Self.json(
                    status: .internalServerError,
                    body: Components.Schemas._Error(
                        message:
                            "bootstrap reconstruction failed: delivery for item \(invalid.itemID): \(invalid.reason)"
                    )
                )
            } catch let invalid as MockServer.InvalidRunError {
                return try Self.json(
                    status: .internalServerError,
                    body: Components.Schemas._Error(
                        message: "bootstrap reconstruction failed: run \(invalid.runID): \(invalid.reason)"
                    )
                )
            }
        case "listAttentionItems":
            do {
                return try Self.json(
                    status: .ok,
                    body: await server.listAttentionItems())
            } catch let invalid as MockServer.InvalidItemError {
                return try Self.json(
                    status: .internalServerError,
                    body: Components.Schemas._Error(
                        message: "list reconstruction failed: item \(invalid.itemID): \(invalid.reason)"
                    )
                )
            }
        case "getAttentionItem":
            do {
                guard
                    let itemID = Self.lastPathComponent(request.path),
                    let snapshot = try await server.servedSnapshot(itemID: itemID)
                else {
                    return try Self.json(
                        status: .notFound,
                        body: Components.Schemas._Error(
                            message: "no entity exists under the identifier")
                    )
                }
                return try Self.json(
                    status: .ok,
                    body: snapshot)
            } catch let invalid as MockServer.InvalidItemError {
                return try Self.json(
                    status: .internalServerError,
                    body: Components.Schemas._Error(
                        message: "reconstruction failed: item \(invalid.itemID): \(invalid.reason)"
                    )
                )
            }
        case "getConversation":
            guard let conversationID = Self.lastPathComponent(request.path),
                let conversation = await server.conversation(id: conversationID)
            else {
                return try Self.json(
                    status: .notFound,
                    body: Components.Schemas._Error(
                        message: "no entity exists under the identifier"))
            }
            return try Self.json(status: .ok, body: conversation)
        case "getTaskProposalFacts":
            guard let itemID = Self.taskProposalItemID(request.path),
                let facts = try await server.taskProposalFacts(itemID: itemID)
            else {
                return try Self.json(
                    status: .notFound,
                    body: Components.Schemas._Error(
                        message: "no visible task proposal exists under the identifier"))
            }
            return try Self.json(status: .ok, body: facts)
        case "getEffectProposalFacts":
            guard let itemID = Self.effectProposalItemID(request.path),
                let facts = try await server.effectProposalFactsResponse(itemID: itemID)
            else {
                return try Self.json(
                    status: .notFound,
                    body: Components.Schemas._Error(
                        message: "no visible effect proposal exists under the identifier"))
            }
            return try Self.json(status: .ok, body: facts)
        case "listRuns":
            do {
                return try Self.json(
                    status: .ok,
                    body: try await server.listRuns())
            } catch let invalid as MockServer.InvalidRunError {
                return try Self.json(
                    status: .internalServerError,
                    body: Components.Schemas._Error(
                        message: "list reconstruction failed: run \(invalid.runID): \(invalid.reason)"
                    )
                )
            }
        case "getRun":
            do {
                guard let runID = Self.lastPathComponent(request.path),
                    let run = try await server.run(id: runID)
                else {
                    return try Self.json(
                        status: .notFound,
                        body: Components.Schemas._Error(
                            message: "no entity exists under the identifier"))
                }
                return try Self.json(
                    status: .ok,
                    body: run)
            } catch let invalid as MockServer.InvalidRunError {
                return try Self.json(
                    status: .internalServerError,
                    body: Components.Schemas._Error(
                        message: "reconstruction failed: run \(invalid.runID): \(invalid.reason)"
                    )
                )
            }
        case "getRunTimeline":
            guard let runID = Self.resourceID(inTimelinePath: request.path),
                let timeline = await server.runTimeline(id: runID)
            else {
                return try Self.json(
                    status: .notFound,
                    body: Components.Schemas._Error(
                        message: "no entity exists under the identifier"))
            }
            if let breach = MockContractValidation.runOutcomesBreach(timeline.outcomes)
                ?? MockContractValidation.runTimeBreach(timeline)
                ?? MockContractValidation.currentVerificationStepBreach(timeline)
                ?? MockContractValidation.cordonedLaunchBreach(timeline.hold?.value1)
                ?? MockContractValidation.prerequisitesBreach(timeline.hold?.value1)
            {
                return try Self.json(
                    status: .internalServerError,
                    body: Components.Schemas._Error(message: "reconstruction failed: run \(runID): \(breach)"))
            }
            return try Self.json(status: .ok, body: timeline)
        case "getTaskTimeline":
            do {
                guard let taskID = Self.resourceID(inTimelinePath: request.path),
                    let timeline = try await server.taskTimeline(id: taskID)
                else {
                    return try Self.json(
                        status: .notFound,
                        body: Components.Schemas._Error(
                            message: "no entity exists under the identifier"))
                }
                return try Self.json(status: .ok, body: timeline)
            } catch let invalid as MockServer.InvalidTaskError {
                return try Self.json(
                    status: .internalServerError,
                    body: Components.Schemas._Error(
                        message: "reconstruction failed: task \(invalid.taskID): \(invalid.reason)"))
            } catch let invalid as MockServer.InvalidRunError {
                return try Self.json(
                    status: .internalServerError,
                    body: Components.Schemas._Error(
                        message: "reconstruction failed: run \(invalid.runID): \(invalid.reason)"))
            }
        case "getReviewEvidence":
            let parts = (request.path ?? "").split(separator: "/")
            guard parts.count == 5, parts[0] == "runs", parts[2] == "review", parts[4] == "evidence",
                let runID = String(parts[1]).removingPercentEncoding,
                let roundNumber = Int(parts[3]),
                let timeline = await server.runTimeline(id: runID),
                let round = timeline.review?.value1.rounds.first(where: { $0.round == roundNumber })
            else {
                return try Self.json(
                    status: .notFound, body: Components.Schemas._Error(message: "review round unavailable"))
            }
            return try Self.json(status: .ok, body: RunFixtures.reviewEvidence(runID: runID, round: round))
        case "getInvocationTranscript":
            let components = URLComponents(string: request.path ?? "")
            let parts = (components?.percentEncodedPath ?? "").split(separator: "/")
            guard parts.count == 5, parts[0] == "runs", parts[2] == "invocations", parts[4] == "transcript",
                let runID = String(parts[1]).removingPercentEncoding,
                let invocationID = String(parts[3]).removingPercentEncoding,
                let timeline = await server.runTimeline(id: runID),
                let invocation = timeline.invocations.first(where: { $0.invocation_id == invocationID }),
                !(timeline.review?.value1.rounds.contains { $0.invocation_id == invocationID } ?? false),
                !timeline.admissions.contains(where: { $0.invocation_id == invocationID && $0.kind == .review })
            else {
                return try Self.json(
                    status: .notFound, body: Components.Schemas._Error(message: "no entity exists under the identifier")
                )
            }
            let afters = components?.queryItems?.filter { $0.name == "after" } ?? []
            var after: Int64 = 0
            if !afters.isEmpty {
                guard afters.count == 1, let value = afters[0].value.flatMap({ Int64($0) }), value >= 0 else {
                    return try Self.json(
                        status: .badRequest,
                        body: Components.Schemas._Error(message: "after must be a non-negative integer"))
                }
                after = value
            }
            let omitPrompts = components?.queryItems?.filter { $0.name == "omit_prompt" } ?? []
            var omitPrompt = false
            if !omitPrompts.isEmpty {
                guard omitPrompts.count == 1, let value = omitPrompts[0].value,
                    value == "true" || value == "false"
                else {
                    return try Self.json(
                        status: .badRequest,
                        body: Components.Schemas._Error(message: "omit_prompt must be true or false"))
                }
                omitPrompt = value == "true"
            }
            guard var transcript = RunFixtures.invocationTranscript(runID: runID, invocation: invocation, after: after)
            else {
                return try Self.json(
                    status: .badRequest,
                    body: Components.Schemas._Error(message: "after is not a record boundary of the live transcript"))
            }
            if omitPrompt {
                transcript.prompt = nil
            }
            if let claim = transcript.transcript?.value1, await server.attachmentBytes(digest: claim.digest) == nil {
                transcript.transcript = nil
                transcript.availability = .unavailable
            }
            transcript.operator_messages = await server.operatorMessages(runID: runID, invocationID: invocationID)
            return try Self.json(status: .ok, body: transcript)
        case "listSchedules":
            return try Self.json(status: .ok, body: await server.listSchedules())
        case "pairDevice":
            guard let body else {
                return (HTTPResponse(status: .badRequest), nil)
            }
            let data = try await Data(collecting: body, upTo: 1 << 20)
            let pairing = try Self.decodeRequest(
                Components.Schemas.PairingRequest.self, from: data)
            do {
                return try Self.json(status: .created, body: try await server.pairDevice(pairing))
            } catch is MockServer.PairingRejectedError {
                return try Self.json(
                    status: .forbidden,
                    body: Components.Schemas._Error(
                        message: "the pairing code is unknown, expired, or already consumed")
                )
            }
        case "previewPairing":
            guard let body else {
                return (HTTPResponse(status: .badRequest), nil)
            }
            let data = try await Data(collecting: body, upTo: 1 << 20)
            let preview = try Self.decodeRequest(
                Components.Schemas.PairingPreviewRequest.self, from: data)
            do {
                return try Self.json(status: .ok, body: try await server.previewPairing(preview))
            } catch is MockServer.PairingRejectedError {
                return try Self.json(
                    status: .forbidden,
                    body: Components.Schemas._Error(
                        message: "the pairing code is unknown, expired, or already consumed")
                )
            }
        case "listDevices":
            return try Self.json(status: .ok, body: await server.listDevices())
        case "revokeDevice":
            guard let deviceID = Self.deviceID(inRevokePath: request.path) else {
                return (HTTPResponse(status: .badRequest), nil)
            }
            switch await server.revokeDevice(id: deviceID) {
            case .revoked(let snapshot):
                return try Self.json(status: .ok, body: snapshot)
            case .unknown:
                return try Self.json(
                    status: .notFound,
                    body: Components.Schemas._Error(
                        message: "no entity exists under the identifier")
                )
            }
        case "setDeviceNotifications":
            guard let deviceID = Self.deviceID(inNotificationsPath: request.path) else {
                return (HTTPResponse(status: .badRequest), nil)
            }
            guard let body else {
                return try Self.json(
                    status: .badRequest,
                    body: Components.Schemas._Error(message: "request body is required"))
            }
            let data = try await Data(collecting: body, upTo: 1 << 20)
            guard
                let input = try? Self.decodeRequest(
                    Components.Schemas.DeviceNotificationsInput.self, from: data)
            else {
                return try Self.json(
                    status: .badRequest,
                    body: Components.Schemas._Error(message: "malformed request body"))
            }
            switch await server.setDeviceNotifications(id: deviceID, enabled: input.enabled) {
            case .set(let entry):
                return try Self.json(status: .ok, body: entry)
            case .unknown:
                return try Self.json(
                    status: .notFound,
                    body: Components.Schemas._Error(
                        message: "no entity exists under the identifier")
                )
            }
        case "sendDeviceTestNotification":
            let callerID = authenticatedDevice ?? DeviceFixtures.currentDeviceID
            guard let deviceID = Self.deviceID(inTestNotificationPath: request.path),
                deviceID == callerID
            else {
                return try Self.json(
                    status: .notFound,
                    body: Components.Schemas._Error(
                        message: "no entity exists under the identifier"))
            }
            switch await server.sendDeviceTestNotification(id: deviceID) {
            case .ok(let result):
                return try Self.json(status: .ok, body: result)
            case .tooManyRequests(let retryAfter):
                let (base, responseBody) = try Self.json(
                    status: .tooManyRequests,
                    body: Components.Schemas._Error(message: "test notification sent too recently"))
                var response = base
                response.headerFields[.retryAfter] = String(max(1, retryAfter))
                return (response, responseBody)
            case .inactive:
                return try Self.json(
                    status: .forbidden,
                    body: Components.Schemas._Error(message: "device is not active"))
            case .notFound:
                return try Self.json(
                    status: .notFound,
                    body: Components.Schemas._Error(
                        message: "no entity exists under the identifier"))
            }
        case "submitCommand":
            guard let body else {
                return (HTTPResponse(status: .badRequest), nil)
            }
            let data = try await Data(collecting: body, upTo: 1 << 20)
            let command = try Self.decodeRequest(
                Components.Schemas.ClientCommand.self, from: data)
            if let authenticatedDevice, command.device_id != authenticatedDevice {
                return try Self.json(
                    status: .forbidden,
                    body: Components.Schemas._Error(
                        message: "device_id does not match the authenticated device")
                )
            }
            do {
                switch try await server.submitCommand(command) {
                case .ok(let result):
                    return try Self.json(status: .ok, body: result)
                case .staleTask(let rejection):
                    return try Self.json(status: .conflict, body: rejection)
                case .taskLineRejected(let rejection):
                    return try Self.json(status: .conflict, body: rejection)
                case .routingPolicyRejected(let rejection):
                    return try Self.json(status: .conflict, body: rejection)
                case .workflowPolicyRejected(let rejection):
                    return try Self.json(status: .conflict, body: rejection)
                case .stale(let rejection):
                    return try Self.json(status: .conflict, body: rejection)
                case .unservedKind:
                    return try Self.json(
                        status: .badRequest,
                        body: Components.Schemas.CommandRequestRejection(
                            message: "payload.kind is not a command kind this daemon serves",
                            reason: .unknown_command_kind))
                }
            } catch is MockServer.InactiveStopDeviceError {
                return try Self.json(
                    status: .forbidden, body: Components.Schemas._Error(message: "device is not active"))
            } catch let missing as MockServer.UnknownItemError {
                return try Self.json(
                    status: .notFound,
                    body: Components.Schemas._Error(
                        message: "no item exists under \(missing.itemID)")
                )
            } catch let rejection as MockServer.ImmutableConflictError {
                return try Self.json(
                    status: .badRequest,
                    body: Components.Schemas._Error(
                        message: "command \(rejection.commandID) reused with a different body")
                )
            } catch let rejection as MockServer.OperatorCommandRejectedError {
                return try Self.json(
                    status: .badRequest, body: Components.Schemas._Error(message: rejection.reason))
            } catch is MockServer.OperatorSettingUnavailableError {
                return try Self.json(
                    status: .badRequest,
                    body: Components.Schemas._Error(message: "operator setting is not available"))
            } catch let rejection as MockServer.ActionNotOfferedError {
                return try Self.json(
                    status: .badRequest,
                    body: Components.Schemas._Error(
                        message:
                            "action \(rejection.action.rawValue) not offered by item \(rejection.itemID)"
                    )
                )
            } catch let rejection as MockServer.UnsupportedActionError {
                return try Self.json(
                    status: .badRequest,
                    body: Components.Schemas._Error(
                        message:
                            "action \(rejection.action.rawValue) is not acceptable yet; its transaction belongs to a later unit"
                    )
                )
            } catch let rejection as MockServer.MalformedCommandError {
                return try Self.json(
                    status: .badRequest,
                    body: Components.Schemas._Error(
                        message: "malformed command: \(rejection.reason)")
                )
            } catch let rejection as MockServer.ActionSurfaceMismatchError {
                return try Self.json(
                    status: .badRequest,
                    body: Components.Schemas._Error(
                        message:
                            "command \(rejection.commandID) references an invalid decision action surface"
                    )
                )
            } catch let rejection as MockServer.ProposalSnoozedError {
                return try Self.json(
                    status: .badRequest,
                    body: Components.Schemas._Error(
                        message: "proposal \(rejection.itemID) is snoozed")
                )
            } catch let rejection as MockServer.InvalidProposalDecisionError {
                return try Self.json(
                    status: .badRequest,
                    body: Components.Schemas._Error(message: rejection.reason)
                )
            } catch let rejection as MockServer.InvalidFindingAdjudicationDecisionError {
                return try Self.json(
                    status: .badRequest,
                    body: Components.Schemas._Error(message: rejection.reason)
                )
            } catch let rejection as MockServer.ItemPolicyError {
                return try Self.json(
                    status: .unprocessableContent,
                    body: Components.Schemas._Error(
                        message: "item \(rejection.itemID) fails signet policy: \(rejection.reason)"
                    )
                )
            } catch let rejection as MockServer.InvalidItemError {
                return try Self.json(
                    status: .unprocessableContent,
                    body: Components.Schemas._Error(
                        message: "item \(rejection.itemID) fails validation: \(rejection.reason)"
                    )
                )
            }
        case "listAttentionItemDeliveries":
            guard let itemID = Self.itemID(inDeliveriesPath: request.path) else {
                return (HTTPResponse(status: .badRequest), nil)
            }
            do {
                return try Self.json(
                    status: .ok,
                    body: try await server.listAttentionItemDeliveries(itemID: itemID))
            } catch let missing as MockServer.UnknownItemError {
                return try Self.json(
                    status: .notFound,
                    body: Components.Schemas._Error(
                        message: "no entity exists under \(missing.itemID)")
                )
            } catch let invalid as MockServer.InvalidDeliveryError {
                return try Self.json(
                    status: .internalServerError,
                    body: Components.Schemas._Error(
                        message:
                            "list reconstruction failed: delivery for item \(invalid.itemID): \(invalid.reason)"
                    )
                )
            } catch let invalid as MockServer.InvalidItemError {
                return try Self.json(
                    status: .internalServerError,
                    body: Components.Schemas._Error(
                        message: "list reconstruction failed: item \(invalid.itemID): \(invalid.reason)"
                    )
                )
            }
        case "reportDeliveryOpened":
            guard let identity = Self.deliveryIdentity(inOpenedPath: request.path) else {
                return try Self.json(
                    status: .badRequest,
                    body: Components.Schemas._Error(
                        message: "attempt must be a positive integer")
                )
            }
            do {
                switch try await server.reportDeliveryOpened(
                    itemID: identity.itemID, channel: identity.channel,
                    attempt: identity.attempt, deviceID: authenticatedDevice)
                {
                case .ok(let snapshot):
                    return try Self.json(status: .ok, body: snapshot)
                case .unknown:
                    return try Self.json(
                        status: .notFound,
                        body: Components.Schemas._Error(
                            message: "no entity exists under the identifier")
                    )
                }
            } catch let invalid as MockServer.InvalidDeliveryError {
                return try Self.json(
                    status: .internalServerError,
                    body: Components.Schemas._Error(
                        message:
                            "delivery reconstruction failed: item \(invalid.itemID): \(invalid.reason)"
                    )
                )
            } catch let invalid as MockServer.InvalidItemError {
                return try Self.json(
                    status: .internalServerError,
                    body: Components.Schemas._Error(
                        message:
                            "delivery reconstruction failed: item \(invalid.itemID): \(invalid.reason)"
                    )
                )
            }
        case "getAttachment":
            guard let digest = Self.lastPathComponent(request.path),
                let bytes = await server.attachmentBytes(digest: digest)
            else {
                return try Self.json(
                    status: .notFound,
                    body: Components.Schemas._Error(
                        message: "no attachment exists under the digest")
                )
            }
            let response = HTTPResponse(
                status: .ok,
                headerFields: [.contentType: "application/octet-stream"]
            )
            return (response, HTTPBody(bytes))
        case "uploadAttachment":
            guard let digest = Self.lastPathComponent(request.path), TaskAttachmentLimits.validDigest(digest)
            else {
                return try Self.json(
                    status: .badRequest,
                    body: Components.Schemas._Error(message: "attachment digest is not sha256:<64 lowercase hex>"))
            }
            guard let body else {
                return try Self.json(
                    status: .badRequest,
                    body: Components.Schemas._Error(message: "request body is required"))
            }
            let bytes: Data
            do {
                bytes = try await Data(collecting: body, upTo: TaskAttachmentLimits.maxFileBytes)
            } catch {
                return try Self.json(
                    status: .contentTooLarge,
                    body: Components.Schemas._Error(message: "attachment body is too large"))
            }
            let receipt = Components.Schemas.AttachmentReceipt(digest: digest)
            switch await server.storeAttachment(digest: digest, bytes: bytes) {
            case .created:
                return try Self.json(status: .created, body: receipt)
            case .converged:
                return try Self.json(status: .ok, body: receipt)
            case .digestMismatch:
                return try Self.json(
                    status: .unprocessableContent,
                    body: Components.Schemas._Error(message: "attachment body does not hash to the path digest"))
            }
        case "registerCapabilityContract":
            guard let deviceID = Self.deviceID(inCapabilityPath: request.path),
                deviceID == authenticatedDevice
            else {
                return try Self.json(
                    status: .notFound,
                    body: Components.Schemas._Error(
                        message: "no entity exists under the identifier"))
            }
            guard let body else {
                return try Self.json(
                    status: .badRequest,
                    body: Components.Schemas._Error(message: "request body is required"))
            }
            let data = try await Data(collecting: body, upTo: 1 << 20)
            guard
                let input = try? Self.decodeRequest(
                    Components.Schemas.ClientCapabilityContractInput.self, from: data)
            else {
                return try Self.json(
                    status: .badRequest,
                    body: Components.Schemas._Error(message: "malformed request body"))
            }
            do {
                let contract = try await server.registerCapabilityContract(
                    deviceID: deviceID, actions: input.actions)
                return try Self.json(status: .ok, body: contract)
            } catch is MockServer.CapabilityInvalidError {
                return try Self.json(
                    status: .badRequest,
                    body: Components.Schemas._Error(message: "actions must be non-empty"))
            }
        case "getActionSurface":
            guard let itemID = Self.itemID(inActionSurfacePath: request.path) else {
                return try Self.json(
                    status: .notFound,
                    body: Components.Schemas._Error(
                        message: "no entity exists under the identifier"))
            }
            switch try await server.getActionSurface(
                deviceID: authenticatedDevice ?? "", itemID: itemID)
            {
            case .ok(let surface):
                return try Self.json(status: .ok, body: surface)
            case .noContract:
                return try Self.json(
                    status: .conflict,
                    body: Components.Schemas._Error(
                        message: "device has not registered a capability contract"))
            case .unknownItem:
                return try Self.json(
                    status: .notFound,
                    body: Components.Schemas._Error(
                        message: "no entity exists under the identifier"))
            }
        case "recordComprehensionEvent":
            guard let eventID = Self.eventID(inTelemetryPath: request.path) else {
                return try Self.json(
                    status: .notFound,
                    body: Components.Schemas._Error(
                        message: "no entity exists under the identifier"))
            }
            guard let body else {
                return try Self.json(
                    status: .badRequest,
                    body: Components.Schemas._Error(message: "request body is required"))
            }
            let data = try await Data(collecting: body, upTo: 1 << 20)
            guard
                let input = try? Self.decodeRequest(
                    Components.Schemas.ComprehensionEventInput.self, from: data)
            else {
                return try Self.json(
                    status: .badRequest,
                    body: Components.Schemas._Error(message: "malformed request body"))
            }
            do {
                switch try await server.recordComprehensionEvent(
                    deviceID: authenticatedDevice ?? "", eventID: eventID, input: input)
                {
                case .ok(let event):
                    return try Self.json(status: .ok, body: event)
                case .unknownItem:
                    return try Self.json(
                        status: .notFound,
                        body: Components.Schemas._Error(
                            message: "no entity exists under the identifier"))
                }
            } catch is MockServer.InvalidComprehensionEventError {
                return try Self.json(
                    status: .badRequest,
                    body: Components.Schemas._Error(message: "invalid comprehension event"))
            }
        default:
            return (HTTPResponse(status: .notImplemented), nil)
        }
    }

    private static func deviceID(inCapabilityPath path: String?) -> String? {
        let parts = path?.split(separator: "/") ?? []
        guard parts.count >= 2, parts.last == "capability-contract" else { return nil }
        return String(parts[parts.count - 2]).removingPercentEncoding
    }

    private static func itemID(inActionSurfacePath path: String?) -> String? {
        let parts = (path?.split(separator: "/") ?? [])
            .map { String($0).removingPercentEncoding ?? String($0) }
        guard parts.count == 4, parts[0] == "attention", parts[1] == "items",
            parts[3] == "action-surface"
        else { return nil }
        return parts[2]
    }

    private static func eventID(inTelemetryPath path: String?) -> String? {
        let parts = (path?.split(separator: "/") ?? [])
            .map { String($0).removingPercentEncoding ?? String($0) }
        guard parts.count == 3, parts[0] == "telemetry", parts[1] == "comprehension"
        else { return nil }
        return parts[2]
    }

    private static func taskProposalItemID(_ path: String?) -> String? {
        guard let path else { return nil }
        let parts = path.split(separator: "/")
        guard parts.count >= 4, parts.last == "task-proposal" else { return nil }
        return String(parts[parts.count - 2]).removingPercentEncoding
    }

    private static func effectProposalItemID(_ path: String?) -> String? {
        guard let path else { return nil }
        let parts = path.split(separator: "/")
        guard parts.count >= 4, parts.last == "effect-proposal" else { return nil }
        return String(parts[parts.count - 2]).removingPercentEncoding
    }

    private static func resourceID(inTimelinePath path: String?) -> String? {
        guard let path else { return nil }
        let parts = path.split(separator: "/")
        guard parts.count >= 3, parts.last == "timeline" else { return nil }
        return String(parts[parts.count - 2]).removingPercentEncoding
    }

    private static let encoder: JSONEncoder = {
        let encoder = JSONEncoder()
        encoder.dateEncodingStrategy = .iso8601
        return encoder
    }()

    private static func decodeRequest<T: Decodable>(_ type: T.Type, from data: Data) throws -> T {
        let value = try decoder.decode(type, from: data)
        if MockContractValidation.carriesUnknownMember(value) {
            throw DecodingError.dataCorrupted(
                .init(codingPath: [], debugDescription: "request carries a value the daemon doesn't register"))
        }
        return value
    }

    private static let decoder: JSONDecoder = {
        let decoder = JSONDecoder()
        decoder.dateDecodingStrategy = .iso8601
        return decoder
    }()

    private static func json(
        status: HTTPResponse.Status,
        body: some Encodable
    ) throws -> (HTTPResponse, HTTPBody?) {
        let response = HTTPResponse(
            status: status,
            headerFields: [.contentType: "application/json"]
        )
        let data = try requiredNullableMembersPresent(
            in: encoder.encode(body), taskTimeline: body is Components.Schemas.TaskTimeline,
            deviceList: body is [Components.Schemas.DeviceListEntry])
        return (response, HTTPBody(data))
    }

    private static func requiredNullableMembersPresent(
        in data: Data, taskTimeline: Bool, deviceList: Bool
    ) throws -> Data {
        var object = try JSONSerialization.jsonObject(with: data)
        if deviceList, let entries = object as? [[String: Any]] {
            object = entries.map { $0.merging(["last_seen_at": NSNull()]) { present, _ in present } }
        }
        return try JSONSerialization.data(
            withJSONObject: insertingRequiredNullableMembers(in: object, taskTimeline: taskTimeline),
            options: [.sortedKeys])
    }

    private static func insertingRequiredNullableMembers(
        in value: Any, taskTimeline: Bool, member: String? = nil
    ) -> Any {
        if let values = value as? [Any] {
            return values.map { insertingRequiredNullableMembers(in: $0, taskTimeline: taskTimeline, member: member) }
        }
        guard var object = value as? [String: Any] else { return value }
        for (key, nested) in object {
            object[key] = insertingRequiredNullableMembers(in: nested, taskTimeline: taskTimeline, member: key)
        }
        if taskTimeline {
            let keys: [String]
            switch member {
            case "events":
                keys = [
                    "campaign_id", "run_id", "approved_spec_digest", "specification_run_id", "pr_number",
                    "merge_commit_sha", "milestone", "review", "verification",
                ]
            case "sections":
                keys = ["campaign_id"]
            case "runs":
                keys = ["role", "attempt_number", "attempt_reason", "parent_run_id", "superseded_by", "hold"]
            case "milestones", "milestone":
                keys = ["invocation_id", "terminal", "outcome", "reason"]
            case "review":
                keys = ["outcome", "failure"]
            case "hold":
                keys = ["invocation_id"]
            default:
                keys = []
            }
            for key in keys where !object.keys.contains(key) {
                object[key] = NSNull()
            }
        }
        if var run = object["run"] as? [String: Any] {
            for key in [
                "created_at", "last_activity_at", "campaign_id", "attempt_number",
                "attempt_reason", "parent_run_id", "revises_run_id", "hold_usage_pool",
            ] where !run.keys.contains(key) {
                run[key] = NSNull()
            }
            object["run"] = run
        }
        if object["item_version"] != nil, object["requested_decision"] != nil,
            !object.keys.contains("readiness")
        {
            object["readiness"] = NSNull()
        }
        if object["item_version"] != nil, object["requested_decision"] != nil,
            !object.keys.contains("readiness_detail")
        {
            object["readiness_detail"] = NSNull()
        }
        if object["item_version"] != nil, object["requested_decision"] != nil,
            !object.keys.contains("yield_history")
        {
            object["yield_history"] = NSNull()
        }
        return object
    }

    private static func lastPathComponent(_ path: String?) -> String? {
        path?.split(separator: "/").last.flatMap { String($0).removingPercentEncoding }
    }

    private static func deviceID(inRevokePath path: String?) -> String? {
        let parts = path?.split(separator: "/") ?? []
        guard parts.count >= 2, parts.last == "revoke" else { return nil }
        return String(parts[parts.count - 2]).removingPercentEncoding
    }

    private static func deviceID(inNotificationsPath path: String?) -> String? {
        let parts = path?.split(separator: "/") ?? []
        guard parts.count >= 2, parts.last == "notifications" else { return nil }
        return String(parts[parts.count - 2]).removingPercentEncoding
    }

    private static func deviceID(inTestNotificationPath path: String?) -> String? {
        let parts = path?.split(separator: "/") ?? []
        guard parts.count == 3, parts[0] == "devices", parts[2] == "test-notification" else { return nil }
        return String(parts[1]).removingPercentEncoding
    }

    private static func itemID(inDeliveriesPath path: String?) -> String? {
        let parts = (path?.split(separator: "/") ?? [])
            .map { String($0).removingPercentEncoding ?? String($0) }
        guard parts.count == 4, parts[0] == "attention", parts[1] == "items",
            parts[3] == "deliveries"
        else { return nil }
        return parts[2]
    }

    private static func deliveryIdentity(
        inOpenedPath path: String?
    ) -> (itemID: String, channel: String, attempt: Int)? {
        let parts = (path?.split(separator: "/") ?? [])
            .map { String($0).removingPercentEncoding ?? String($0) }
        guard parts.count == 7, parts[0] == "attention", parts[1] == "items",
            parts[3] == "deliveries", parts[6] == "opened",
            let attempt = Int(parts[5]), attempt >= 1
        else { return nil }
        return (parts[2], parts[4], attempt)
    }
}
