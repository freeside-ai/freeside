import Crypto
import Foundation
import FreesideAPI
import FreesideCore
import HTTPTypes
import OpenAPIRuntime
import OpenAPIURLSession

enum ConvergenceEnvironment {
    static var apiURL: URL? {
        ProcessInfo.processInfo.environment["FREESIDE_CONVERGENCE_URL"]
            .flatMap(URL.init(string:))
    }

    static var controlURL: URL? {
        ProcessInfo.processInfo.environment["FREESIDE_CONVERGENCE_CONTROL_URL"]
            .flatMap(URL.init(string:))
    }

    static var isConfigured: Bool { apiURL != nil && controlURL != nil }
}

struct ConvergenceOutage: Error {}

struct ControlClient {
    let baseURL: URL

    private func post(_ path: String, body: [String: Any]? = nil) async throws -> Data {
        var request = URLRequest(url: baseURL.appendingPathComponent(path))
        request.httpMethod = "POST"
        if let body {
            request.setValue("application/json", forHTTPHeaderField: "Content-Type")
            request.httpBody = try JSONSerialization.data(withJSONObject: body)
        }
        let (data, response) = try await URLSession.shared.data(for: request)
        guard let http = response as? HTTPURLResponse, (200...299).contains(http.statusCode) else {
            throw ConvergenceOutage()
        }
        return data
    }

    func mintPairingCode() async throws -> String {
        let data = try await post("control/pairing-codes")
        let payload = try JSONSerialization.jsonObject(with: data) as? [String: Any]
        guard let code = payload?["pairing_code"] as? String, !code.isEmpty else {
            throw ConvergenceOutage()
        }
        return code
    }

    func rotateEpoch() async throws {
        _ = try await post("control/epoch")
    }

    func checkpoint() async throws -> String {
        let data = try await post("control/checkpoint")
        let payload = try JSONSerialization.jsonObject(with: data) as? [String: Any]
        guard let path = payload?["checkpoint"] as? String, !path.isEmpty else {
            throw ConvergenceOutage()
        }
        return path
    }

    func restore(checkpoint: String) async throws {
        _ = try await post("control/restore", body: ["checkpoint": checkpoint])
    }

    func seedItem(id: String, version: Int, textClaim: String? = nil) async throws {
        var body: [String: Any] = ["id": id, "item_version": version]
        if let textClaim { body["text_claim"] = textClaim }
        _ = try await post("control/items", body: body)
    }

    func seedRun(id: String) async throws {
        _ = try await post("control/runs", body: ["id": id])
    }

    func seedItemOutcome(
        id: String, version: Int = 1, type: String?, actions: [String]?
    ) async throws -> SeedOutcome {
        var body: [String: Any] = ["id": id, "item_version": version]
        if let type { body["type"] = type }
        if let actions { body["requested_decision"] = actions }
        var request = URLRequest(url: baseURL.appendingPathComponent("control/items"))
        request.httpMethod = "POST"
        request.setValue("application/json", forHTTPHeaderField: "Content-Type")
        request.httpBody = try JSONSerialization.data(withJSONObject: body)
        let (data, response) = try await URLSession.shared.data(for: request)
        guard let http = response as? HTTPURLResponse else { throw ConvergenceOutage() }
        let message =
            (try? JSONSerialization.jsonObject(with: data) as? [String: Any])?["message"] as? String
        return SeedOutcome(statusCode: http.statusCode, message: message)
    }

    func seedItemOutcome(
        id: String, type: Components.Schemas.AttentionType, actions: [Components.Schemas.Action]
    ) async throws -> SeedOutcome {
        try await seedItemOutcome(id: id, type: type.rawValue, actions: actions.map(\.rawValue))
    }
}

struct SeedOutcome {
    let statusCode: Int
    let message: String?
}

final class FailableTransport: ClientTransport, @unchecked Sendable {
    private let base: any ClientTransport
    private let lock = NSLock()
    private var failingOperations: Set<String> = []
    private var lostResponseOperations: Set<String> = []
    private var operationCounts: [String: Int] = [:]

    init(base: any ClientTransport = URLSessionTransport()) {
        self.base = base
    }

    func fail(operations: Set<String>) {
        lock.withLock { failingOperations = operations }
    }

    func restore() {
        lock.withLock {
            failingOperations = []
            lostResponseOperations = []
        }
    }

    func loseResponses(operations: Set<String>) {
        lock.withLock { lostResponseOperations = operations }
    }

    func count(for operationID: String) -> Int {
        lock.withLock { operationCounts[operationID, default: 0] }
    }

    func send(
        _ request: HTTPRequest, body: HTTPBody?, baseURL: URL, operationID: String
    ) async throws -> (HTTPResponse, HTTPBody?) {
        let failing = lock.withLock {
            operationCounts[operationID, default: 0] += 1
            return failingOperations.contains(operationID)
        }
        if failing { throw ConvergenceOutage() }
        let result = try await base.send(request, body: body, baseURL: baseURL, operationID: operationID)
        if lock.withLock({ lostResponseOperations.contains(operationID) }) { throw ConvergenceOutage() }
        return result
    }
}

@MainActor
struct LiveDevice {
    let client: any APIProtocol
    let identity: DeviceIdentity
    let token: String
    let transport: FailableTransport

    var deviceID: String { identity.deviceID }
}

enum ConvergenceHarness {
    @MainActor
    static func control() throws -> ControlClient {
        guard let url = ConvergenceEnvironment.controlURL else { throw ConvergenceOutage() }
        return ControlClient(baseURL: url)
    }

    @MainActor
    static func pairDevice(displayName: String) async throws -> LiveDevice {
        guard let apiURL = ConvergenceEnvironment.apiURL else { throw ConvergenceOutage() }
        let code = try await control().mintPairingCode()
        let grant = try await APIClientFactory.live(serverURL: apiURL).pairDevice(
            body: .json(.init(pairing_code: code, display_name: displayName))
        ).created.body.json
        guard case .active(let active) = grant.device.device else {
            throw ConvergenceOutage()
        }
        let token = grant.device_token
        let transport = FailableTransport()
        let client = APIClientFactory.live(
            serverURL: apiURL,
            transport: transport,
            token: { token }
        )
        return LiveDevice(
            client: client,
            identity: DeviceIdentity(deviceID: active.id),
            token: token,
            transport: transport
        )
    }

    @MainActor
    static func coordinator(for device: LiveDevice, cache: CacheStore = InMemoryCacheStore()) -> SyncCoordinator {
        SyncCoordinator(client: device.client, device: device.identity, cache: cache)
    }

    static func uniqueItemID(_ label: String) -> String {
        "item-conv-\(label)-\(UUID().uuidString.prefix(8).lowercased())"
    }

    static func uniqueRunID(_ label: String) -> String {
        "run-conv-\(label)-\(UUID().uuidString.prefix(8).lowercased())"
    }

    @MainActor
    static func seedUniqueItem(label: String) async throws -> String {
        let itemID = uniqueItemID(label)
        try await control().seedItem(id: itemID, version: 1)
        return itemID
    }

    @MainActor
    static func uploadAttachment(_ bytes: Data, on device: LiveDevice) async throws -> String {
        let digest =
            "sha256:"
            + SHA256.hash(data: bytes)
            .map { String(format: "%02x", $0) }.joined()
        let response = try await device.client.uploadAttachment(
            path: .init(digest: digest),
            body: .binary(HTTPBody(bytes))
        )
        switch response {
        case .created, .ok:
            return digest
        default:
            throw ConvergenceOutage()
        }
    }
}
