import Foundation
import FreesideAPI
import Testing

@Suite struct TolerantEnumTests {
    @Test func everyListedEnumDecodesAnUndeclaredStringAsUnknown() throws {
        #expect(TolerantEnums.all.count >= 100)
        for type in TolerantEnums.all {
            try expectTolerant(type)
        }
    }

    private func expectTolerant<T: UnknownTolerantEnum>(_ type: T.Type) throws {
        let decoder = JSONDecoder()
        let undeclared = try decoder.decode(T.self, from: Data(#""added_by_a_newer_daemon""#.utf8))
        #expect(undeclared.rawValue == T.unknown.rawValue, "\(T.self)")
        let explicit = try decoder.decode(T.self, from: Data(#""unknown""#.utf8))
        #expect(explicit.rawValue == T.unknown.rawValue, "\(T.self)")
        let declared = try #require(T.allCases.first { $0.rawValue != T.unknown.rawValue }, "\(T.self)")
        let encoded = try JSONEncoder().encode(declared.rawValue)
        #expect(try decoder.decode(T.self, from: encoded).rawValue == declared.rawValue, "\(T.self)")
        #expect(throws: DecodingError.self, "\(T.self)") {
            try decoder.decode(T.self, from: Data("42".utf8))
        }
        #expect(throws: DecodingError.self, "\(T.self)") {
            try decoder.decode(T.self, from: Data("null".utf8))
        }
    }
}
