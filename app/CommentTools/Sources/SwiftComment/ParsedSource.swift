import SwiftParser
import SwiftSyntax

enum CommentKind {
    case line
    case block
    case docLine
    case docBlock
}

struct Comment {
    let kind: CommentKind
    let text: String
    let range: Range<Int>
    let nextToken: Int
}

struct TreeElement: Equatable {
    let kind: SyntaxKind
    let tokenKind: TokenKind?
    let text: String
}

struct ParsedSource {
    let bytes: [UInt8]
    let comments: [Comment]
    let elements: [TreeElement]
    let elementOffsets: [Int]
    private let lineStarts: [Int]

    init(_ bytes: [UInt8]) throws {
        guard let source = String(validating: bytes, as: UTF8.self) else {
            throw SwiftCommentError.notUTF8
        }
        if bytes.contains(UInt8(ascii: "\r")) {
            throw SwiftCommentError.carriageReturn
        }
        self.bytes = bytes
        lineStarts = [0] + bytes.indices.filter { bytes[$0] == newline }.map { $0 + 1 }
        let tree = Parser.parse(source: source)
        if Self.hasSyntaxError(tree) {
            throw SwiftCommentError.doesNotParse(
                line: Self.firstErrorOffset(in: tree).map(Self.lineNumber(in: lineStarts))
            )
        }
        comments = Self.collectComments(in: tree)
        (elements, elementOffsets) = Self.flatten(tree)
    }

    func line(of offset: Int) -> Int {
        Self.lineNumber(in: lineStarts)(offset)
    }

    func lineRange(containing offset: Int) -> Range<Int> {
        let index = line(of: offset) - 1
        let end = index + 1 < lineStarts.count ? lineStarts[index + 1] - 1 : bytes.count
        return lineStarts[index]..<end
    }

    private static func lineNumber(in lineStarts: [Int]) -> (Int) -> Int {
        { offset in
            var low = 0
            var high = lineStarts.count
            while high - low > 1 {
                let middle = (low + high) / 2
                if lineStarts[middle] <= offset {
                    low = middle
                } else {
                    high = middle
                }
            }
            return low + 1
        }
    }

    private static func hasSyntaxError(_ tree: SourceFileSyntax) -> Bool {
        tree.hasError || tree.tokens(viewMode: .all).contains { $0.tokenDiagnostic?.severity == .error }
    }

    private static func firstErrorOffset(in tree: SourceFileSyntax) -> Int? {
        tree.tokens(viewMode: .all).first { token in
            token.presence == .missing || token.tokenDiagnostic?.severity == .error || isUnexpected(token)
        }?.positionAfterSkippingLeadingTrivia.utf8Offset
    }

    private static func isUnexpected(_ token: TokenSyntax) -> Bool {
        var node: Syntax? = Syntax(token)
        while let current = node {
            if current.is(UnexpectedNodesSyntax.self) {
                return true
            }
            node = current.parent
        }
        return false
    }

    private static func collectComments(in tree: SourceFileSyntax) -> [Comment] {
        var comments: [Comment] = []
        for (index, token) in tree.tokens(viewMode: .sourceAccurate).enumerated() {
            var offset = token.position.utf8Offset
            for piece in token.leadingTrivia {
                if let comment = comment(piece, at: offset, nextToken: index) {
                    comments.append(comment)
                }
                offset += piece.sourceLength.utf8Length
            }
            offset = token.endPositionBeforeTrailingTrivia.utf8Offset
            for piece in token.trailingTrivia {
                if let comment = comment(piece, at: offset, nextToken: index + 1) {
                    comments.append(comment)
                }
                offset += piece.sourceLength.utf8Length
            }
        }
        return comments
    }

    private static func comment(_ piece: TriviaPiece, at offset: Int, nextToken: Int) -> Comment? {
        let kind: CommentKind
        let text: String
        switch piece {
        case .lineComment(let value):
            (kind, text) = (.line, value)
        case .blockComment(let value):
            (kind, text) = (.block, value)
        case .docLineComment(let value):
            (kind, text) = (.docLine, value)
        case .docBlockComment(let value):
            (kind, text) = (.docBlock, value)
        default:
            return nil
        }
        return Comment(kind: kind, text: text, range: offset..<(offset + text.utf8.count), nextToken: nextToken)
    }

    private static func flatten(_ tree: SourceFileSyntax) -> ([TreeElement], [Int]) {
        var elements: [TreeElement] = []
        var offsets: [Int] = []
        var stack: [Syntax] = [Syntax(tree)]
        while let node = stack.popLast() {
            offsets.append(node.positionAfterSkippingLeadingTrivia.utf8Offset)
            if let token = node.as(TokenSyntax.self) {
                elements.append(TreeElement(kind: .token, tokenKind: token.tokenKind, text: token.text))
                continue
            }
            elements.append(TreeElement(kind: node.kind, tokenKind: nil, text: ""))
            stack.append(contentsOf: node.children(viewMode: .sourceAccurate).reversed())
        }
        return (elements, offsets)
    }
}

let newline = UInt8(ascii: "\n")

func isHorizontalSpace(_ byte: UInt8) -> Bool {
    byte == UInt8(ascii: " ") || byte == UInt8(ascii: "\t")
}
