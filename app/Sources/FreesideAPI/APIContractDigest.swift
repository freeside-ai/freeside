import Crypto
import Foundation

extension APIContract {
    public static let digest: String = {
        guard let url = Bundle.module.url(forResource: "openapi", withExtension: "yaml") else {
            preconditionFailure("FreesideAPI bundle is missing openapi.yaml")
        }
        do {
            let spec = try Data(contentsOf: url)
            return "sha256:" + SHA256.hash(data: spec).map { String(format: "%02x", $0) }.joined()
        } catch {
            preconditionFailure("FreesideAPI failed to read openapi.yaml: \(error)")
        }
    }()
}
