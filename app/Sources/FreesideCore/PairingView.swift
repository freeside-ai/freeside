import FreesideAPI
import SwiftUI

#if os(macOS)
    import AppKit
#elseif os(iOS)
    import UIKit
#endif

struct PairingView: View {
    @Environment(\.dynamicTypeSize) private var dynamicTypeSize
    @Bindable var model: PairingModel
    var address: URL? = nil
    var onChangeServer: (() -> Void)? = nil
    let onPaired: (DeviceCredential) -> Void

    var body: some View {
        NavigationStack {
            ScrollView {
                content(now: nil, rendersInteractiveControls: true)
                    .frame(maxWidth: .infinity)
            }
            .background(Color.ground)
            .toolbar {
                if let onChangeServer {
                    ToolbarItem(placement: .cancellationAction) {
                        Button("Change server", action: onChangeServer)
                            .disabled(model.phase == .pairing)
                    }
                }
            }
            #if os(macOS)
                .navigationTitle("Pair with Freeside")
            #else
                .navigationBarTitleDisplayMode(.inline)
                .toolbar(onChangeServer == nil ? .hidden : .visible, for: .navigationBar)
            #endif
        }
        .task(id: model.pairingCode) {
            try? await Task.sleep(for: .milliseconds(400))
            guard !Task.isCancelled else { return }
            await model.refreshFacts()
        }
    }

    static func instructions(offersGetCode: Bool) -> String {
        offersGetCode
            ? "Choose Get Code for a one-time code from this Mac's daemon, or enter a code from the daemon's host."
            : "Enter the one-time code from the daemon's host. Run freesided pairing-code there to get one."
    }

    static let deviceNameNote = "This name appears in Devices on the host and on every decision made from this device."
    static let expiredNote = "This code has expired. Get a new code from the daemon's host."

    struct NoticeWords: Equatable {
        let keyword: String
        let sentence: String
        var offersCheckAgain = false
    }

    static func previewFailureNotice(for preview: PairingModel.PreviewState) -> NoticeWords? {
        switch preview {
        case .idle, .checking:
            nil
        case .refused:
            NoticeWords(
                keyword: "Code Unavailable",
                sentence: "The daemon doesn't accept this code: it's invalid, expired, or already used. "
                    + "Get a new code from the daemon's host.")
        case .unreachable:
            NoticeWords(
                keyword: "Couldn't Reach the Daemon",
                sentence:
                    "Couldn't reach the daemon to check this code. "
                    + "Check that it's running and that this device can reach its address.",
                offersCheckAgain: true)
        case .unexpectedAnswer(let statusCode):
            NoticeWords(
                keyword: "Unexpected Answer",
                sentence: statusCode.map {
                    "The daemon gave an unexpected answer (HTTP \($0)) when checking this code."
                } ?? "The daemon gave an unexpected answer when checking this code.",
                offersCheckAgain: true)
        }
    }

    static func scopeNotice(for scope: Components.Schemas.DeviceScope) -> NoticeWords? {
        switch scope {
        case ._operator:
            nil
        case .submit_only:
            NoticeWords(
                keyword: "Operator Code Required",
                sentence: "This code can only submit tasks, so it can't pair this app. "
                    + "Ask the daemon's host for a full operator code.")
        case .unknown:
            NoticeWords(
                keyword: "Operator Code Required",
                sentence: "This code grants access this app doesn't recognize, so it can't pair this app. "
                    + "Ask the daemon's host for a full operator code.")
        }
    }

    private func notice(_ words: NoticeWords, action: Notice.Action? = nil) -> some View {
        Notice(tone: .wax, keyword: words.keyword, sentence: words.sentence, action: action)
            .accessibilityElement(children: action == nil ? .combine : .contain)
    }

    private func content(now: Date?, rendersInteractiveControls: Bool) -> some View {
        VStack(alignment: .leading, spacing: 22) {
            VStack(alignment: .leading, spacing: 8) {
                Text("Pair This Device")
                    .font(FreesideFont.ask)
                    .accessibilityAddTraits(.isHeader)
                Text(Self.instructions(offersGetCode: model.canGetCode))
                    .font(FreesideFont.cardBody)
                    .foregroundStyle(Color.inkDim)
                    .fixedSize(horizontal: false, vertical: true)
            }
            VStack(alignment: .leading, spacing: 16) {
                labeled("One-Time Code") {
                    if rendersInteractiveControls {
                        if dynamicTypeSize.isAccessibilitySize {
                            fieldBox { pairingCodeField }
                            HStack(spacing: 12) {
                                getCodeButton
                                pasteButton
                            }
                            .frame(maxWidth: .infinity, alignment: .trailing)
                        } else {
                            HStack(spacing: 12) {
                                fieldBox { pairingCodeField }
                                getCodeButton
                                pasteButton
                            }
                        }
                    } else {
                        HStack(spacing: 12) {
                            fieldBox {
                                Text(model.formattedPairingCode)
                                    .font(FreesideFont.monoValue)
                                    .frame(maxWidth: .infinity, alignment: .leading)
                            }
                            getCodeButton
                        }
                    }
                }
                if case .failed(let message) = model.codeRequest {
                    notice(NoticeWords(keyword: "No Code Returned", sentence: message))
                }
                labeled("Device Name") {
                    fieldBox {
                        if rendersInteractiveControls {
                            TextField("Device name", text: $model.displayName)
                                .textFieldStyle(.plain)
                                .font(FreesideFont.cardBody)
                                .accessibilityLabel("Device name")
                                .accessibilityHint(Self.deviceNameNote)
                        } else {
                            Text(model.displayName)
                                .font(FreesideFont.cardBody)
                                .frame(maxWidth: .infinity, alignment: .leading)
                        }
                    }
                    Text(Self.deviceNameNote)
                        .font(FreesideFont.cardBody)
                        .foregroundStyle(Color.inkDim)
                        .fixedSize(horizontal: false, vertical: true)
                        .accessibilityHidden(true)
                }
            }
            hostDetails(now: now)
            if case .failed(let message) = model.phase {
                notice(NoticeWords(keyword: "Pairing Failed", sentence: message))
            }
            Button {
                Task {
                    if let credential = await model.pair() {
                        onPaired(credential)
                    }
                }
            } label: {
                if model.phase == .pairing {
                    ProgressView()
                } else {
                    Text("Pair")
                }
            }
            .buttonStyle(FreesideActionButtonStyle(tone: .primary))
            .disabled(!model.canSubmit)
        }
        .padding(.horizontal, 24)
        .padding(.vertical, 20)
        .frame(maxWidth: 528, alignment: .leading)
        .foregroundStyle(Color.ink)
        .tint(.accentText)
        .readerTreatment()
    }

    @ViewBuilder private func hostDetails(now: Date?) -> some View {
        VStack(alignment: .leading, spacing: 11) {
            KeywordLabel(text: "Host Details")
                .accessibilityAddTraits(.isHeader)
            if let facts = model.facts {
                FactGroup(spacing: 11) {
                    if let address {
                        FactRow(label: "Address", value: address.absoluteString)
                    }
                    Self.detailsContent(facts, now: now)
                }
                if let words = Self.scopeNotice(for: facts.granted_scope) {
                    notice(words)
                }
            } else {
                if let address {
                    FactRow(label: "Address", value: address.absoluteString)
                }
                switch model.preview {
                case .checking:
                    hostDetailsLine("Checking this code with the daemon…")
                case .idle:
                    hostDetailsLine("Enter a code to see the host and the access it grants.")
                case .refused, .unreachable, .unexpectedAnswer:
                    if let words = Self.previewFailureNotice(for: model.preview) {
                        notice(
                            words,
                            action: words.offersCheckAgain
                                ? Notice.Action(label: "Check Again", isEnabled: model.phase != .pairing) {
                                    Task { await model.refreshFacts() }
                                } : nil)
                    }
                }
            }
        }
        .frame(maxWidth: .infinity, alignment: .leading)
    }

    private func hostDetailsLine(_ text: String) -> some View {
        Text(text)
            .font(FreesideFont.cardBody)
            .foregroundStyle(Color.inkDim)
            .fixedSize(horizontal: false, vertical: true)
    }

    private func labeled(_ label: String, @ViewBuilder field: () -> some View) -> some View {
        VStack(alignment: .leading, spacing: 6) {
            KeywordLabel(text: label)
                .accessibilityHidden(true)
            field()
        }
    }

    private func fieldBox(@ViewBuilder field: () -> some View) -> some View {
        field()
            .padding(.horizontal, 10)
            .padding(.vertical, 8)
            .background(Color.ground2, in: RoundedRectangle(cornerRadius: 6))
            .overlay(RoundedRectangle(cornerRadius: 6).strokeBorder(Color.rule, lineWidth: 1))
            .freesideFocusRing()
    }

    struct DetailRow {
        let label: String
        let value: String
        var valueColor: Color? = nil
        var exact: String? = nil
    }

    static func expiryText(until expiry: Date, at now: Date) -> String {
        let remaining = expiry.timeIntervalSince(now)
        guard remaining > 0 else { return "expired" }
        guard remaining >= 60 else { return "in under a minute" }
        return "in \(Int(remaining / 60)) min"
    }

    static func expiryIsUrgent(until expiry: Date, at now: Date) -> Bool {
        expiry.timeIntervalSince(now) < 5 * 60
    }

    private static func expiryRow(until expiry: Date, at now: Date) -> DetailRow {
        DetailRow(
            label: "Code expires",
            value: expiryText(until: expiry, at: now),
            valueColor: expiryIsUrgent(until: expiry, at: now) ? .accentText : nil,
            exact: expiry.formatted(.iso8601))
    }

    static func detailRows(_ facts: Components.Schemas.PairingFacts, now: Date) -> [DetailRow] {
        [
            DetailRow(label: "Host", value: facts.host_display_name),
            expiryRow(until: facts.code_expires_at, at: now),
            DetailRow(label: "Connection", value: PairingModel.connectionLabel(facts.connection_mode)),
            DetailRow(label: "Access", value: PairingModel.scopeLabel(facts.granted_scope)),
        ]
    }

    @ViewBuilder
    static func detailsContent(_ facts: Components.Schemas.PairingFacts, now: Date? = nil) -> some View {
        ForEach(detailRows(facts, now: now ?? Date()), id: \.label) { row in
            if row.exact != nil, now == nil {
                TimelineView(.periodic(from: .now, by: 1)) { _ in
                    expiryContent(until: facts.code_expires_at, at: Date())
                }
            } else if row.exact != nil, let now {
                expiryContent(until: facts.code_expires_at, at: now)
            } else {
                detailContent(row)
            }
        }
    }

    @ViewBuilder
    private static func expiryContent(until expiry: Date, at now: Date) -> some View {
        detailContent(expiryRow(until: expiry, at: now))
        if expiry <= now {
            Text(expiredNote)
                .font(FreesideFont.cardBody)
                .foregroundStyle(Color.waxText)
                .fixedSize(horizontal: false, vertical: true)
        }
    }

    @ViewBuilder
    private static func detailContent(_ row: DetailRow) -> some View {
        let content = FactRow(label: row.label, value: row.value, valueColor: row.valueColor ?? .ink)
        if let exact = row.exact {
            #if os(macOS)
                content.help(exact)
            #elseif os(iOS)
                content.copyMenu {
                    Button("Copy \(exact)") {
                        UIPasteboard.general.string = exact
                    }
                }
            #endif
        } else {
            content
        }
    }

    func screenshotContent(now: Date) -> some View {
        content(now: now, rendersInteractiveControls: false)
    }

    @ViewBuilder private var getCodeButton: some View {
        if model.canGetCode {
            Button(model.codeRequest == .requesting ? "Getting Code…" : "Get Code") {
                Task { await model.getCode() }
            }
            .buttonStyle(.plain)
            .font(FreesideFont.noticeAction)
            .foregroundStyle(Color.accentText)
            .freesideFocusRing(cornerRadius: 4)
            .disabled(model.codeRequest == .requesting || model.phase == .pairing)
        }
    }

    private var pasteButton: some View {
        Button("Paste") {
            if let value = clipboardString {
                model.applyPairingCodeInput(value)
            }
        }
        .buttonStyle(.plain)
        .font(FreesideFont.noticeAction)
        .foregroundStyle(Color.accentText)
        .freesideFocusRing(cornerRadius: 4)
    }

    @ViewBuilder private var pairingCodeField: some View {
        let field = TextField(
            "Pairing code",
            text: Binding(
                get: { model.formattedPairingCode },
                set: { model.applyPairingCodeInput($0) })
        )
        .textFieldStyle(.plain)
        .textContentType(.oneTimeCode)
        .autocorrectionDisabled()
        .font(FreesideFont.monoValue)
        .accessibilityLabel("Pairing code")

        #if os(iOS)
            field
                .keyboardType(.asciiCapable)
                .textInputAutocapitalization(.characters)
        #else
            field
        #endif
    }

    private var clipboardString: String? {
        #if os(macOS)
            NSPasteboard.general.string(forType: .string)
        #elseif os(iOS)
            UIPasteboard.general.string
        #endif
    }
}
