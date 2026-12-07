#if os(macOS)
    import Foundation
    import FreesideAPI
    import Network

    extension PhoneAddress {
        public static func resolve(apiURL: URL, localAddresses: Set<String>) -> PhoneAddress {
            if let host = apiURL.host, SameHostLoopbackMiddleware.isTailscaleIP(host) {
                return .tailnet(apiURL)
            }
            guard
                let tailnetIPv4 = localAddresses.filter({
                    IPv4Address($0) != nil && SameHostLoopbackMiddleware.isTailscaleIP($0)
                }).min(),
                var components = URLComponents(url: apiURL, resolvingAgainstBaseURL: false)
            else { return .thisMacOnly(apiURL) }
            components.host = tailnetIPv4
            return components.url.map(PhoneAddress.forwarded) ?? .thisMacOnly(apiURL)
        }

        public static func resolve(apiURL: URL) -> PhoneAddress {
            resolve(apiURL: apiURL, localAddresses: SameHostLoopbackMiddleware.localInterfaceAddresses())
        }
    }
#endif
