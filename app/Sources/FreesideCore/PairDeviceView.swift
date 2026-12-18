#if os(macOS)
    import SwiftUI

    public struct PairDeviceWindow: View {
        public static let id = "pair-device"

        @State private var model: PairDeviceModel

        public init(source: any PairingCodeSource, submitClientStore: (any SubmitClientCredentialStore)?) {
            FreesideFont.registration
            _model = State(
                initialValue: PairDeviceModel(
                    source: source, phoneAddress: { PhoneAddress.resolve(apiURL: $0) },
                    submitClientStore: submitClientStore))
        }

        public var body: some View {
            PairDeviceView(
                state: model.state,
                scope: model.scope,
                thisMac: model.canPairThisMac ? model.thisMac : nil,
                selectScope: { scope in Task { await model.select(scope) } },
                newCode: { Task { await model.mint() } },
                pairThisMac: { Task { await model.pairThisMac() } }
            )
            .task { await model.mint() }
            .onDisappear { model.clear() }
            .textSelection(.enabled)
            .tint(.accentText)
        }
    }

    struct PairDeviceView: View {
        let state: PairDeviceModel.State
        let scope: PairingCodeScope
        let thisMac: PairDeviceModel.ThisMacPairing?
        let selectScope: (PairingCodeScope) -> Void
        let newCode: () -> Void
        let pairThisMac: () -> Void
        var now: Date? = nil

        static func instructions(for scope: PairingCodeScope) -> String {
            switch scope {
            case .fullOperator:
                "On your phone, open Freeside and enter this address, then the code. The code works once."
            case .submitOnly:
                "This code pairs one freeside-submit client. The code works once."
            }
        }

        static func authority(for scope: PairingCodeScope) -> String {
            switch scope {
            case .fullOperator:
                "Grants full operator access: the paired app reads every task and decision and can act on them, "
                    + "until it's revoked in Devices."
            case .submitOnly:
                "Grants submit-only access: freeside-submit can submit tasks and see which projects are served. "
                    + "It can't read the inbox or act on decisions."
            }
        }

        static let remoteCommandNote =
            "Run this from the freeside-submit skill's scripts folder, then type the code at the prompt."
        static let thisMacNote =
            "Pairs freeside-submit for this Mac's user with its own submit-only code and stores its credential here."

        static func remoteCommand(for address: PhoneAddress) -> String? {
            switch address {
            case .tailnet(let url), .forwarded(let url):
                "python3 -I freeside_submit.py pair --url \(SubmitClientGrant.baseURL(of: url))"
            case .thisMacOnly:
                nil
            }
        }

        static let minimumHeight: CGFloat = 400

        var body: some View {
            ScrollsBelowNaturalHeight(floor: Self.minimumHeight) {
                ViewThatFits(in: .vertical) {
                    content.fixedSize(horizontal: false, vertical: true)
                    ScrollView { content }
                }
            }
            .frame(width: 420)
            .background(Color.ground)
        }

        private var content: some View {
            VStack(alignment: .leading, spacing: 22) {
                Text("Pair a Device")
                    .font(FreesideFont.ask)
                    .accessibilityAddTraits(.isHeader)
                FreesideSegmentedControl(
                    accessibilityLabel: "Scope",
                    segments: PairingCodeScope.allCases.map { .init(value: $0, label: $0.label) },
                    selection: Binding(get: { scope }, set: { selectScope($0) })
                )
                .disabled(state == .minting || state == .idle || thisMac == .pairing)
                Text(Self.authority(for: scope))
                    .font(FreesideFont.cardBody)
                    .foregroundStyle(Color.ink)
                    .fixedSize(horizontal: false, vertical: true)
                if showsLocalOperatorNotice {
                    Notice(
                        tone: .accent, keyword: "This Mac Only",
                        sentence: Self.thisMacOnlySentence(for: .fullOperator)
                    )
                    .accessibilityElement(children: .combine)
                } else {
                    Text(Self.instructions(for: scope))
                        .font(FreesideFont.cardBody)
                        .foregroundStyle(Color.inkDim)
                        .fixedSize(horizontal: false, vertical: true)
                }
                stateContent
                Button("New Code", action: newCode)
                    .buttonStyle(FreesideActionButtonStyle(tone: .secondary, expands: false))
                    .disabled(state == .minting || state == .idle)
                if scope == .submitOnly, let thisMac {
                    ReaderRule()
                    VStack(alignment: .leading, spacing: 10) {
                        KeywordLabel(text: "This Mac")
                            .accessibilityAddTraits(.isHeader)
                        Text(Self.thisMacNote)
                            .font(FreesideFont.cardBody)
                            .foregroundStyle(Color.inkDim)
                            .fixedSize(horizontal: false, vertical: true)
                        Button("Pair This Mac", action: pairThisMac)
                            .buttonStyle(FreesideActionButtonStyle(tone: .secondary, expands: false))
                            .disabled(thisMac == .pairing)
                        thisMacResult(thisMac)
                    }
                }
            }
            .padding(.horizontal, 24)
            .padding(.vertical, 20)
            .frame(width: 420, alignment: .leading)
            .foregroundStyle(Color.ink)
            .background(Color.ground)
            .readerTreatment()
        }

        private var showsLocalOperatorNotice: Bool {
            if case .minted(_, .thisMacOnly, .fullOperator) = state { true } else { false }
        }

        @ViewBuilder private var stateContent: some View {
            switch state {
            case .idle, .minting:
                HStack(spacing: 10) {
                    ProgressView().controlSize(.small)
                    Text("Getting a code…")
                        .font(FreesideFont.cardBody)
                        .foregroundStyle(Color.inkDim)
                }
            case .minted(let minted, let address, let mintedScope):
                VStack(alignment: .leading, spacing: 16) {
                    labeled(showsLocalOperatorNotice ? "Local Address" : "Address") {
                        valueBox {
                            Text(address.url.absoluteString)
                                .font(FreesideFont.monoValue)
                        }
                    }
                    addressNote(address, scope: mintedScope)
                    labeled(Self.codeLabel(for: mintedScope)) {
                        valueBox {
                            Text(minted.formattedCode)
                                .font(FreesideFont.mono(.title2, weight: .medium))
                                .accessibilityLabel(
                                    "\(Self.codeAccessibilityLabel(for: mintedScope)) \(minted.formattedCode)")
                        }
                    }
                    expiry(minted.expiresAt)
                    if mintedScope == .submitOnly, let command = Self.remoteCommand(for: address) {
                        labeled("Another Machine") {
                            Text(Self.remoteCommandNote)
                                .font(FreesideFont.cardBody)
                                .foregroundStyle(Color.inkDim)
                                .fixedSize(horizontal: false, vertical: true)
                            valueBox {
                                Text(command)
                                    .font(FreesideFont.monoValue)
                                    .fixedSize(horizontal: false, vertical: true)
                            }
                        }
                    }
                }
            case .failed(let failure):
                Notice(tone: .wax, keyword: "Code Request Failed", sentence: failure.message)
                    .accessibilityElement(children: .combine)
            }
        }

        static func codeLabel(for scope: PairingCodeScope) -> String {
            switch scope {
            case .fullOperator: "One-Time Code"
            case .submitOnly: "Submit-Only Code"
            }
        }

        static func codeAccessibilityLabel(for scope: PairingCodeScope) -> String {
            switch scope {
            case .fullOperator: "Pairing code"
            case .submitOnly: "Submit-only pairing code"
            }
        }

        @ViewBuilder private func thisMacResult(_ thisMac: PairDeviceModel.ThisMacPairing) -> some View {
            switch thisMac {
            case .idle:
                EmptyView()
            case .pairing:
                HStack(spacing: 10) {
                    ProgressView().controlSize(.small)
                    Text("Pairing freeside-submit on this Mac…")
                        .font(FreesideFont.cardBody)
                        .foregroundStyle(Color.inkDim)
                }
            case .paired(let deviceID, let previousDeviceID, let configPath):
                Notice(
                    tone: .neutral, keyword: "Paired on This Mac",
                    sentence: Self.pairedSentence(
                        deviceID: deviceID, previousDeviceID: previousDeviceID, configPath: configPath)
                )
                .accessibilityElement(children: .combine)
            case .failed(let message):
                Notice(tone: .wax, keyword: "Pairing Failed", sentence: message)
                    .accessibilityElement(children: .combine)
            }
        }

        static func pairedSentence(deviceID: String, previousDeviceID: String?, configPath: String) -> String {
            var sentence =
                "Paired freeside-submit on this Mac as device \(deviceID). Its config is \(configPath)."
            if let previousDeviceID {
                sentence += " Device \(previousDeviceID) stays paired until you revoke it in Settings → Devices."
            }
            return sentence
        }

        @ViewBuilder private func addressNote(_ address: PhoneAddress, scope: PairingCodeScope) -> some View {
            switch address {
            case .tailnet:
                EmptyView()
            case .forwarded(let url):
                Text(Self.forwardingNote(port: url.port ?? 80))
                    .font(FreesideFont.cardBody)
                    .foregroundStyle(Color.inkDim)
                    .fixedSize(horizontal: false, vertical: true)
            case .thisMacOnly:
                if scope == .submitOnly {
                    Notice(
                        tone: .accent, keyword: "This Mac Only",
                        sentence: Self.thisMacOnlySentence(for: scope)
                    )
                    .accessibilityElement(children: .combine)
                }
            }
        }

        static func thisMacOnlySentence(for scope: PairingCodeScope) -> String {
            switch scope {
            case .fullOperator:
                "Your phone can’t reach this address. Connect this Mac to Tailscale, then choose New Code."
            case .submitOnly: "This Mac has no Tailscale address, so another machine can't reach the daemon here."
            }
        }

        static func forwardingNote(port: Int) -> String {
            "This Mac's Tailscale address. It assumes Tailscale forwards port \(port) to the daemon."
        }

        @ViewBuilder private func expiry(_ expiresAt: Date) -> some View {
            if let now {
                expiryLine(until: expiresAt, at: now)
            } else {
                TimelineView(.periodic(from: .now, by: 1)) { _ in
                    expiryLine(until: expiresAt, at: Date())
                }
            }
        }

        @ViewBuilder private func expiryLine(until expiresAt: Date, at now: Date) -> some View {
            if let text = Self.expiryText(until: expiresAt, at: now) {
                Text(text)
                    .font(FreesideFont.trailingSummary)
                    .foregroundStyle(expiresAt.timeIntervalSince(now) < 60 ? Color.accentText : Color.inkDim)
                    .help(expiresAt.formatted(.iso8601))
            } else {
                HStack(spacing: 10) {
                    StateChip(label: "Expired", cut: .attention)
                    Text("Get a new code to pair.")
                        .font(FreesideFont.cardBody)
                        .foregroundStyle(Color.inkDim)
                }
                .accessibilityElement(children: .combine)
            }
        }

        static func expiryText(until expiresAt: Date, at now: Date) -> String? {
            let remaining = Int(expiresAt.timeIntervalSince(now).rounded(.up))
            guard remaining > 0 else { return nil }
            return "Expires in \(remaining / 60):" + String(format: "%02d", remaining % 60)
        }

        private func labeled(_ label: String, @ViewBuilder value: () -> some View) -> some View {
            VStack(alignment: .leading, spacing: 6) {
                KeywordLabel(text: label)
                    .accessibilityHidden(true)
                value()
            }
        }

        private func valueBox(@ViewBuilder value: () -> some View) -> some View {
            value()
                .frame(maxWidth: .infinity, alignment: .leading)
                .padding(.horizontal, 10)
                .padding(.vertical, 8)
                .background(Color.ground2, in: RoundedRectangle(cornerRadius: 6))
                .overlay(RoundedRectangle(cornerRadius: 6).strokeBorder(Color.rule, lineWidth: 1))
        }
    }

    private struct ScrollsBelowNaturalHeight: Layout {
        let floor: CGFloat

        func sizeThatFits(proposal: ProposedViewSize, subviews: Subviews, cache: inout ()) -> CGSize {
            let natural = subviews[0].sizeThatFits(ProposedViewSize(width: proposal.width, height: nil)).height
            let height = min(natural, max(proposal.height ?? natural, floor))
            return subviews[0].sizeThatFits(ProposedViewSize(width: proposal.width, height: height))
        }

        func placeSubviews(in bounds: CGRect, proposal: ProposedViewSize, subviews: Subviews, cache: inout ()) {
            subviews[0].place(at: bounds.origin, proposal: ProposedViewSize(bounds.size))
        }
    }
#endif
