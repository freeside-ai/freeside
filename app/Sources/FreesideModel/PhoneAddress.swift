import Foundation

public enum PhoneAddress: Equatable, Sendable {
    case tailnet(URL)
    case forwarded(URL)
    case thisMacOnly(URL)

    public var url: URL {
        switch self {
        case .tailnet(let url), .forwarded(let url), .thisMacOnly(let url): url
        }
    }
}
