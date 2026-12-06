import Testing

@testable import SwiftComment

func stripped(_ source: String, path: String = "Example.swift") throws -> String {
    switch try strip(path: path, source: Array(source.utf8)) {
    case .generated:
        Issue.record("\(path) was treated as generated")
        return source
    case .stripped(let bytes):
        return String(decoding: bytes, as: UTF8.self)
    }
}

@Suite struct SurvivorTests {
    @Test func keepsEachSwiftFormatIgnoreForm() throws {
        let source = """
            // swift-format-ignore-file
            import Foundation

            // swift-format-ignore
            let a = 1
            //swift-format-ignore: NeverForceUnwrap
            let b = 2
            // swift-format-ignore-file: NeverForceUnwrap, NeverUseForceTry
            let c = 3
            /* swift-format-ignore */
            let d = 4

            """
        #expect(try stripped(source) == source)
    }

    @Test func removesTextThatOnlyMentionsSwiftFormatIgnore() throws {
        let source = """
            // swift-format-ignore because of the fixture
            let a = 1
            /// swift-format-ignore
            let b = 2
            /* swift-format-ignore: NeverForceUnwrap */
            let c = 3

            """
        #expect(try stripped(source) == "let a = 1\nlet b = 2\nlet c = 3\n")
    }

    @Test func keepsTheToolsVersionLineOfAManifestOnly() throws {
        let manifest = "// swift-tools-version: 6.1\n// The package.\nimport PackageDescription\n"
        #expect(
            try stripped(manifest, path: "app/Package.swift")
                == "// swift-tools-version: 6.1\nimport PackageDescription\n")
        #expect(try stripped(manifest, path: "app/Sources/Package.swift.swift") == "import PackageDescription\n")
        let later = "import PackageDescription\n// swift-tools-version: 6.1\nlet a = 1\n"
        #expect(try stripped(later, path: "Package.swift") == "import PackageDescription\nlet a = 1\n")
    }

    @Test func removesMarkComments() throws {
        let source = """
            struct S {
                // MARK: - State

                var a = 1

                // MARK: Actions

                func f() {}
            }

            """
        #expect(try stripped(source) == "struct S {\n    var a = 1\n\n    func f() {}\n}\n")
    }

    @Test func removesDocComments() throws {
        let source = """
            /// A thing.
            /// - Parameter a: the a.
            func f(a: Int) {}
            /**
             The other thing.
             */
            func g() {}

            """
        #expect(try stripped(source) == "func f(a: Int) {}\nfunc g() {}\n")
    }
}

@Suite struct StripTests {
    @Test func leavesCommentMarkersInsideStringLiteralsAlone() throws {
        let source = ##"""
            let plain = "a // b /* c"
            let multiline = """
                // not a comment
                /* nor this */
                """
            let raw = #"// raw /* text */ "quoted""#
            let rawMultiline = #"""
                // raw multiline
                """#

            """##
        #expect(try stripped(source) == source)
    }

    @Test func removesANestedBlockCommentWhole() throws {
        let source = "let a = 1 /* outer /* inner */ still outer */\n/* a /* b */ c */\nlet b = 2\n"
        #expect(try stripped(source) == "let a = 1\nlet b = 2\n")
    }

    @Test func removesOwnLineTrailingAndMidLineComments() throws {
        let source = """
            func f() {
                // own line
                let a = 1  // trailing
                let b = /* mid */ 2
                /* leading */ let c = 3
                let d = [1,/* tight */2]
                return a + b + c + d.count /* last */ // and another
            }

            """
        let expected = """
            func f() {
                let a = 1
                let b = 2
                let c = 3
                let d = [1, 2]
                return a + b + c + d.count
            }

            """
        #expect(try stripped(source) == expected)
    }

    @Test func keepsALineBreakAMultilineBlockCommentCarried() throws {
        let source = "let a = 1 /* one\n two */ let b = 2\n"
        #expect(try stripped(source) == "let a = 1\nlet b = 2\n")
    }

    @Test func collapsesBlankRunsTheRemovalLeaves() throws {
        let source = """
            // File header.

            import Foundation

            // Between two blank lines.

            let a = 1
            func f() {
                // At the top of a block.

                let b = 2

                // At the end of a block.
            }

            // At the end of the file.

            """
        let expected = """
            import Foundation

            let a = 1
            func f() {
                let b = 2
            }

            """
        #expect(try stripped(source) == expected)
    }

    @Test func keepsBlankLinesNoRemovalTouched() throws {
        let source = "let a = 1\n\n\nlet b = 2\n"
        #expect(try stripped(source) == source)
    }

    @Test func emptiesAFileOfOnlyComments() throws {
        #expect(try stripped("// only\n/* comments */\n") == "")
    }

    @Test func skipsGeneratedFiles() throws {
        let generated = Array("let a = 1 // kept\n".utf8)
        #expect(
            try strip(path: "app/Sources/FreesideAPI/GeneratedSources/Types.swift", source: generated) == .generated
        )
        let marked = Array("// Generated by app/scripts/write-tolerant-enums.sh from\nlet a = 1 // kept\n".utf8)
        #expect(try strip(path: "app/Sources/FreesideAPI/TolerantEnums.swift", source: marked) == .generated)
        let goStyle = Array(
            "// Code generated by scripts/api-contract-digest.sh; DO NOT EDIT.\nlet a = 1 // kept\n".utf8
        )
        #expect(try strip(path: "app/Sources/FreesideAPI/ContractDigest.swift", source: goStyle) == .generated)
        let mention = Array("// Code generated once, edit freely.\nlet a = 1 // removed\n".utf8)
        #expect(try strip(path: "Example.swift", source: mention) == .stripped(Array("let a = 1\n".utf8)))
    }

    @Test func refusesASourceWithASyntaxError() {
        #expect(throws: SwiftCommentError.doesNotParse(line: 2)) {
            try strip(path: "Example.swift", source: Array("let a = 1\nlet b = (\n".utf8))
        }
    }

    @Test func refusesACarriageReturn() {
        #expect(throws: SwiftCommentError.carriageReturn) {
            try strip(path: "Example.swift", source: Array("let a = 1 // x\r\n".utf8))
        }
    }

    @Test func countsTheLinesItRemoves() throws {
        let source = Array("// a\n// b\nlet a = 1 // c\n".utf8)
        guard case .stripped(let result) = try strip(path: "Example.swift", source: source) else {
            Issue.record("not stripped")
            return
        }
        #expect(removedLineCount(from: source, to: result) == 2)
    }
}
