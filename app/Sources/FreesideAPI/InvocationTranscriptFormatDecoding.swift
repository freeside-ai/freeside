extension KeyedDecodingContainer where K == Components.Schemas.InvocationTranscript.CodingKeys {
    func decode(
        _ type: Components.Schemas.InvocationTranscriptFormat.Type, forKey key: K
    ) throws -> Components.Schemas.InvocationTranscriptFormat {
        guard contains(key) else { return .unknown }
        return try decode(PresentFormat.self, forKey: key).value
    }
}

private struct PresentFormat: Decodable {
    let value: Components.Schemas.InvocationTranscriptFormat

    init(from decoder: any Decoder) throws {
        value = try decoder.singleValueContainer().decode(Components.Schemas.InvocationTranscriptFormat.self)
    }
}
