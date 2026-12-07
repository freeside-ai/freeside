import Crypto
import Foundation
import FreesideAPI
import Testing

@Suite struct APIContractDigestTests {
    @Test func digestMatchesRepositorySpec() throws {
        let repositoryRoot = URL(fileURLWithPath: #filePath)
            .deletingLastPathComponent()
            .deletingLastPathComponent()
            .deletingLastPathComponent()
            .deletingLastPathComponent()
        let specURL = repositoryRoot.appendingPathComponent("api/openapi.yaml")
        let specBytes = try Data(contentsOf: specURL)
        let expected =
            "sha256:" + SHA256.hash(data: specBytes).map { String(format: "%02x", $0) }.joined()

        #expect(APIContract.digest == expected)
    }
}
