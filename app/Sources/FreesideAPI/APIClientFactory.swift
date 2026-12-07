import Foundation
import OpenAPIRuntime
import OpenAPIURLSession

#if canImport(FoundationNetworking)
    import FoundationNetworking
#endif

public enum APIClientFactory {
    public static let configuration = Configuration(dateTranscoder: .rfc3339)

    private static func uncachedSession() -> URLSession {
        let configuration = URLSessionConfiguration.ephemeral
        configuration.urlCache = nil
        configuration.requestCachePolicy = .reloadIgnoringLocalCacheData
        return URLSession(configuration: configuration)
    }

    public static func live(
        serverURL: URL,
        transport: (any ClientTransport)? = nil,
        token: @escaping BearerAuthMiddleware.TokenProvider = { nil },
        localAddresses: (@Sendable () -> Set<String>)? = nil
    ) -> Client {
        var middlewares: [any ClientMiddleware] = [BearerAuthMiddleware(token: token)]
        #if os(macOS)
            middlewares.insert(
                SameHostLoopbackMiddleware(
                    addressSource: localAddresses ?? SameHostLoopbackMiddleware.localInterfaceAddresses
                ),
                at: 0
            )
        #endif
        return Client(
            serverURL: serverURL,
            configuration: configuration,
            transport: transport
                ?? URLSessionTransport(configuration: .init(session: uncachedSession())),
            middlewares: middlewares
        )
    }

    public static func mock() -> Client {
        mock(server: MockServer(automaticallyCompletesAgentWork: true))
    }

    public static func mock(
        server: MockServer,
        token: @escaping BearerAuthMiddleware.TokenProvider = { nil }
    ) -> Client {
        // swift-format-ignore: NeverForceUnwrap
        Client(
            serverURL: URL(string: "https://freeside.invalid")!,
            configuration: configuration,
            transport: MockServerTransport(server: server),
            middlewares: [BearerAuthMiddleware(token: token)]
        )
    }
}
