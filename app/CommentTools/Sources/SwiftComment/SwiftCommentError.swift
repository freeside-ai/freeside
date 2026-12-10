public enum SwiftCommentError: Error, Equatable, CustomStringConvertible {
    case notUTF8
    case carriageReturn
    case doesNotParse(line: Int?)
    case stripChangedCode(String)

    public var description: String {
        switch self {
        case .notUTF8:
            return "not valid UTF-8"
        case .carriageReturn:
            return "contains a carriage return"
        case .doesNotParse(let line?):
            return "syntax error at line \(line)"
        case .doesNotParse(nil):
            return "syntax error"
        case .stripChangedCode(let reason):
            let prefix = "strip would change more than comments: "
            return "\(prefix)\(reason)"
        }
    }
}
