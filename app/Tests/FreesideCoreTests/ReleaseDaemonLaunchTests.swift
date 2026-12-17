#if os(macOS)
    import Foundation
    import FreesideModel
    import Testing

    @testable import FreesideCore

    @Suite struct ReleaseDaemonLaunchTests {
        private func launch(_ environment: FreesideEnvironment, listen: String?) -> ReleaseDaemonLaunch? {
            ReleaseDaemonLaunch(
                environment: environment,
                resources: URL(filePath: "/Applications/Freeside.app/Contents/Resources", directoryHint: .isDirectory),
                stateDirectory: URL(filePath: "/Users/o/Library/State Dir/daemon", directoryHint: .isDirectory),
                savedListen: listen)
        }

        @Test func bindsTheSameArgumentsTheSourceInstallerTemplates() throws {
            let launch = try #require(launch(.prod, listen: "100.64.0.9:7331"))
            #expect(launch.executable.path == "/Applications/Freeside.app/Contents/Resources/freesided")
            #expect(
                launch.arguments == [
                    "freesided", "-environment", "prod",
                    "-db", "/Users/o/Library/State Dir/daemon/freeside.db",
                    "-state-dir", "/Users/o/Library/State Dir/daemon",
                    "-listen", "100.64.0.9:7331",
                ])
        }

        @Test(arguments: [
            "0.0.0.0:7331", "100.128.0.1:7331", "100.63.0.1:7331", "100.64.0.1:80", "100.064.0.1:7331",
            "100.64.0.256:7331", "100.64.0:7331", "192.168.1.2:7331", "[::]:7331", "",
        ])
        func anUnsafeSavedAddressFallsBackToLoopback(_ address: String) throws {
            #expect(try #require(launch(.prod, listen: address)).arguments.last == "127.0.0.1:7331")
        }

        @Test func onlyProdLaunches() {
            #expect(launch(.dev, listen: nil) == nil)
            #expect(launch(.ephemeral, listen: nil) == nil)
        }

        @Test func exclusiveRenameNeverReplacesOrNests() throws {
            let root = FileManager.default.temporaryDirectory.appending(path: UUID().uuidString)
            try FileManager.default.createDirectory(at: root, withIntermediateDirectories: false)
            defer { try? FileManager.default.removeItem(at: root) }
            let source = root.appending(path: "source")
            let target = root.appending(path: "target")
            for directory in [source, target] {
                try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: false)
            }
            #expect(ExclusiveRename.run(from: source.path, to: target.path) == 1)
            #expect(try FileManager.default.contentsOfDirectory(atPath: target.path).isEmpty)
            try FileManager.default.removeItem(at: target)
            #expect(ExclusiveRename.run(from: source.path, to: target.path) == 0)
            #expect(FileManager.default.fileExists(atPath: target.path))
        }
    }
#endif
