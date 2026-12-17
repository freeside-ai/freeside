#if os(macOS)
    import Foundation

    public struct ReleaseUpdateSummary: Equatable, Sendable {
        public struct Control: Equatable, Sendable {
            public let label: String
            public let action: ReleaseUpdateAction
            public let isPrimary: Bool

            public init(_ label: String, _ action: ReleaseUpdateAction, isPrimary: Bool = false) {
                self.label = label
                self.action = action
                self.isPrimary = isPrimary
            }
        }

        public enum Tone: Equatable, Sendable {
            case quiet
            case attention
            case failure
        }

        public var installed: String
        public var channel: ReleaseChannel
        public var canChangeChannel: Bool
        public var word: String
        public var tone: Tone
        public var lines: [String]
        public var problem: String?
        public var controls: [Control]

        public init(_ state: ReleaseUpdateState, locale: Locale = .current, timeZone: TimeZone = .current) {
            let release = state.installed
            installed =
                "Installed \(release.version) (\(release.sequence)), \(release.channel.title), "
                + "commit \(release.commit.prefix(9))"
            channel = state.channel
            canChangeChannel = !state.isBusy
            problem = state.problem
            word = ""
            tone = .quiet
            lines = []
            controls = []

            switch state.phase {
            case .idle:
                word = state.problem == nil ? "Not Checked" : "Check Failed"
                controls = [Control("Check for Updates", .check)]
            case .checking:
                word = "Checking…"
            case .upToDate:
                word = "Up to Date"
                controls = [Control("Check Again", .check)]
            case .offered(let offer):
                word = "Available"
                tone = .attention
                lines = [
                    "\(offer.version) (\(offer.sequence)), \(offer.channel.title), commit \(offer.commit.prefix(9))",
                    "Updating waits for running work, then reopens Freeside.",
                ]
                controls = [Control("Update", .update, isPrimary: true)]
                if !state.hasUnliftedDrain { controls.append(Control("Check Again", .check)) }
            case .preparing(let offer, let step):
                tone = .attention
                switch step {
                case .downloading(let fraction):
                    word = "Downloading"
                    lines = ["Downloading \(offer.version) (\(offer.sequence)): \(Int(fraction * 100))%."]
                case .verifying:
                    word = "Verifying"
                    lines = ["Checking the download's signature and contents."]
                }
            case .updating(let status):
                tone = .attention
                word = Self.word(for: status?.phase)
                lines = status.map { Self.progress($0, locale: locale, timeZone: timeZone) } ?? []
            case .interrupted(let status):
                word = "Interrupted"
                tone = .failure
                lines = [
                    (status.map { "The update to \($0.target.version) (\($0.target.sequence)) stopped partway. " }
                        ?? "An update stopped partway. ")
                        + "Finish Checking puts this Mac back in a known state."
                ]
                controls = [Control("Finish Checking", .finishChecking, isPrimary: true)]
            case .ended(let status):
                describe(status, hasUnliftedDrain: state.hasUnliftedDrain)
            }

            switch state.phase {
            case .idle, .upToDate, .offered:
                if state.hasUnliftedDrain {
                    lines.append(
                        "An earlier update's drain may still hold new work. Start the daemon, then choose "
                            + "Finish Checking.")
                    controls.append(Control("Finish Checking", .finishChecking))
                }
            case .checking, .preparing, .updating, .interrupted, .ended: break
            }

            if state.isCanceling {
                word = "Canceling…"
            } else if state.isConfirmingForce {
                lines = [
                    "Updating now cancels running implementations and runs them again after the update. "
                        + "Other work still finishes first."
                ]
                controls = [Control("Keep Waiting", .keepWaiting), Control("Cancel Work and Update", .confirmForce)]
            } else {
                if state.canForce { controls.append(Control("Update Now…", .askToForce)) }
                if state.canCancel { controls.append(Control("Cancel Update", .cancel)) }
            }
        }

        private mutating func describe(_ status: ReleaseOperationStatus, hasUnliftedDrain: Bool) {
            let target = "\(status.target.version) (\(status.target.sequence))"
            lines = status.message.isEmpty ? [] : [status.message]
            switch status.outcome {
            case .ready:
                word = "Updated"
                lines = ["\(target) is installed and its daemon is serving."]
            case .installedStopped:
                word = "Updated"
                lines = ["\(target) is installed. The daemon stays stopped, as you left it."]
            case .stillChecking:
                word = "Still Checking"
                tone = .attention
                lines = ["\(target) is installed, and its daemon is still running its start checks."]
            case .canceled:
                word = "Canceled"
            case .undone:
                word = "Undone"
                if status.message.isEmpty {
                    lines = ["The interrupted update to \(target) was undone. The installed release is unchanged."]
                } else {
                    tone = .attention
                }
            case .databaseRestored, .newBuildKept, .notServing, .notExecuting, .unconfirmed, .failed, nil:
                word = "Failed"
                tone = .failure
            }
            if status.databaseMissing {
                lines.append("There was no daemon database to check before the update.")
            }
            let unresolved =
                [.stillChecking, .unconfirmed].contains(status.outcome) || status.recoveryPending || hasUnliftedDrain
            controls = unresolved ? [Control("Finish Checking", .finishChecking, isPrimary: true)] : []
            if !status.recoveryPending {
                controls.append(Control("Check for Updates", .check))
            }
        }

        private static func word(for phase: ReleaseOperationStatus.Phase?) -> String {
            switch phase {
            case .starting, .recovering, nil: "Starting…"
            case .verifying, .checkingDatabase: "Verifying"
            case .draining: "Waiting for Work"
            case .drained, .checkpointing, .replacing: "Installing"
            case .restarting: "Restarting"
            case .restoring: "Restoring"
            case .finished: "Finishing…"
            }
        }

        private static func progress(
            _ status: ReleaseOperationStatus, locale: Locale, timeZone: TimeZone
        ) -> [String] {
            var lines: [String] = []
            switch status.phase {
            case .starting, .finished: break
            case .recovering: lines.append("Checking for an earlier unfinished update.")
            case .verifying: lines.append("Checking the release's signature, notarization, and identity.")
            case .checkingDatabase:
                lines.append(
                    status.databaseMissing
                        ? "There is no daemon database to check."
                        : "Checking the new daemon against a copy of the database.")
            case .draining:
                if status.forced { lines.append("Running implementations were canceled and will run again.") }
                lines.append(contentsOf: waiting(on: status.blockers))
                if status.stuck {
                    lines.append(
                        "Nothing has changed for 10 minutes, so this may be stuck. You can keep waiting, cancel, "
                            + "or stop the daemon, then update.")
                }
            case .drained: lines.append("Running work is done.")
            case .checkpointing: lines.append("Saving a copy of the database.")
            case .replacing: lines.append("Replacing the app.")
            case .restarting: lines.append("Waiting for the new daemon to answer.")
            case .restoring: lines.append("Putting back the previous app and database.")
            }
            if status.keptLaunches > 0 {
                lines.append(
                    status.keptLaunches == 1
                        ? "1 cordoned run keeps going through the update."
                        : "\(status.keptLaunches) cordoned runs keep going through the update.")
            }
            if status.phase == .restarting, let taken = status.checkpointTakenAt {
                let time = taken.formatted(
                    Date.FormatStyle(date: .omitted, time: .shortened, locale: locale, timeZone: timeZone))
                lines.append(
                    "If it can't start, Freeside puts back the previous app and the database as it was at \(time).")
            }
            return lines
        }

        private static let shownBlockers = 4

        private static func waiting(on blockers: [ReleaseOperationStatus.Blocker]) -> [String] {
            guard !blockers.isEmpty else { return ["Waiting for the daemon to stop starting new work."] }
            let named = blockers.prefix(shownBlockers).map { blocker in
                let kind = kindNames[blocker.kind] ?? blocker.kind.replacing("_", with: " ")
                if let id = blocker.id { return "• \(kind) \(id)" }
                return "• \(kind): \(blocker.count ?? 1)"
            }
            let hidden = blockers.count - named.count
            return ["Waiting for:"] + named + (hidden > 0 ? ["• and \(hidden) more"] : [])
        }

        private static let kindNames = [
            "execution_launch": "Agent run",
            "review_launch": "Review",
            "verification_job": "Verification",
            "image_build": "Image build",
            "probe": "Probe",
            "proof_pass": "Proof pass",
            "publication": "Publication",
            "credential_lease": "Credential lease",
        ]
    }
#endif
