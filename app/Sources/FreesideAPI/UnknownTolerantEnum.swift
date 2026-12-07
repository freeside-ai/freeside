public protocol UnknownTolerantEnum: RawRepresentable, Decodable, CaseIterable, Sendable where RawValue == String {
    static var unknown: Self { get }
}

extension UnknownTolerantEnum {
    public init(from decoder: any Decoder) throws {
        let raw = try decoder.singleValueContainer().decode(String.self)
        self = Self(rawValue: raw) ?? .unknown
    }
}
