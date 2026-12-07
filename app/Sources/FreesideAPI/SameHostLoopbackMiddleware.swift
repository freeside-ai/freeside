#if os(macOS)
    import Darwin
    import Foundation
    import HTTPTypes
    import Network
    import OpenAPIRuntime

    public struct SameHostLoopbackMiddleware: ClientMiddleware {
        public typealias AddressSource = @Sendable () -> Set<String>

        private let addressSource: AddressSource
        private let decision = LoopbackDecision()

        public init(addressSource: @escaping AddressSource = SameHostLoopbackMiddleware.localInterfaceAddresses) {
            self.addressSource = addressSource
        }

        public func intercept(
            _ request: HTTPRequest,
            body: HTTPBody?,
            baseURL: URL,
            operationID: String,
            next: @Sendable (HTTPRequest, HTTPBody?, URL) async throws -> (HTTPResponse, HTTPBody?)
        ) async throws -> (HTTPResponse, HTTPBody?) {
            try await next(request, body, destination(for: baseURL))
        }

        private func destination(for baseURL: URL) -> URL {
            if let loopback = Self.loopbackURL(for: baseURL, localAddresses: addressSource()) {
                decision.markLoopback()
                return loopback
            }
            if decision.isLoopback, let loopback = Self.loopbackURLIgnoringLocality(for: baseURL) {
                return loopback
            }
            return baseURL
        }

        public static func loopbackURL(for baseURL: URL, localAddresses: Set<String>) -> URL? {
            guard let host = baseURL.host,
                let key = ipKey(host),
                isTailscaleIP(host),
                localAddresses.contains(where: { ipKey($0) == key })
            else { return nil }
            return loopbackURLIgnoringLocality(for: baseURL)
        }

        static func loopbackURLIgnoringLocality(for baseURL: URL) -> URL? {
            guard baseURL.scheme?.lowercased() == "http",
                let host = baseURL.host, isTailscaleIP(host),
                var components = URLComponents(url: baseURL, resolvingAgainstBaseURL: false)
            else { return nil }
            components.scheme = "http"
            components.host = "127.0.0.1"
            return components.url
        }

        static func ipKey(_ value: String) -> String? {
            if let v4 = IPv4Address(value) {
                return "4:" + [UInt8](v4.rawValue).map(String.init).joined(separator: ".")
            }
            if let v6 = IPv6Address(value) {
                return "6:" + [UInt8](v6.rawValue).map { String(format: "%02x", $0) }.joined()
            }
            return nil
        }

        package static func isTailscaleIP(_ value: String) -> Bool {
            if let v4 = IPv4Address(value) {
                let b = [UInt8](v4.rawValue)
                return b.count == 4 && b[0] == 100 && (64...127).contains(b[1])
            }
            if let v6 = IPv6Address(value) {
                let b = [UInt8](v6.rawValue)
                return b.count == 16
                    && b[0] == 0xfd && b[1] == 0x7a && b[2] == 0x11
                    && b[3] == 0x5c && b[4] == 0xa1 && b[5] == 0xe0
            }
            return false
        }

        public static func localInterfaceAddresses() -> Set<String> {
            var addresses: Set<String> = []
            var head: UnsafeMutablePointer<ifaddrs>?
            guard getifaddrs(&head) == 0, let first = head else { return addresses }
            defer { freeifaddrs(head) }
            for pointer in sequence(first: first, next: { $0.pointee.ifa_next }) {
                guard let sockaddr = pointer.pointee.ifa_addr else { continue }
                let family = sockaddr.pointee.sa_family
                guard family == UInt8(AF_INET) || family == UInt8(AF_INET6) else { continue }
                var buffer = [CChar](repeating: 0, count: Int(NI_MAXHOST))
                let result = getnameinfo(
                    sockaddr, socklen_t(sockaddr.pointee.sa_len),
                    &buffer, socklen_t(buffer.count),
                    nil, 0, NI_NUMERICHOST
                )
                guard result == 0 else { continue }
                var host = buffer.withUnsafeBufferPointer { pointer in
                    pointer.baseAddress.map { String(cString: $0) } ?? ""
                }
                if let percent = host.firstIndex(of: "%") {
                    host = String(host[..<percent])
                }
                addresses.insert(host)
            }
            return addresses
        }
    }

    private final class LoopbackDecision: @unchecked Sendable {
        private let lock = NSLock()
        private var loopback = false

        var isLoopback: Bool {
            lock.lock()
            defer { lock.unlock() }
            return loopback
        }

        func markLoopback() {
            lock.lock()
            loopback = true
            lock.unlock()
        }
    }
#endif
