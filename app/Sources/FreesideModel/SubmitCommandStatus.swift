import FreesideAPI

extension Operations.submitCommand.Output {
    var statusCode: Int {
        switch self {
        case .ok: 200
        case .badRequest: 400
        case .unauthorized: 401
        case .forbidden: 403
        case .notFound: 404
        case .conflict: 409
        case .contentTooLarge: 413
        case .internalServerError: 500
        case .undocumented(let statusCode, _): statusCode
        }
    }
}
