#if os(macOS)
    import SwiftUI

    struct ReleaseUpdateSection: View {
        let summary: ReleaseUpdateSummary
        let highlightedAction: ReleaseUpdateAction?
        let perform: (ReleaseUpdateAction) -> Void

        var body: some View {
            VStack(alignment: .leading, spacing: 8) {
                VStack(alignment: .leading, spacing: 3) {
                    HStack(alignment: .firstTextBaseline, spacing: 8) {
                        Text("Release")
                            .foregroundStyle(Color.inkDim)
                        Text(summary.word)
                            .foregroundStyle(wordColor)
                    }
                    .font(FreesideFont.readerHeading)
                    .accessibilityElement(children: .combine)
                    Text(summary.installed)
                        .font(FreesideFont.readerContext)
                        .foregroundStyle(Color.inkDim)
                        .fixedSize(horizontal: false, vertical: true)
                }
                FreesideSegmentedControl(
                    accessibilityLabel: "Update channel",
                    segments: ReleaseChannel.allCases.map { .init(value: $0, label: $0.title) },
                    selection: Binding(get: { summary.channel }, set: { perform(.follow($0)) })
                )
                .disabled(!summary.canChangeChannel)
                ForEach(Array(summary.lines.enumerated()), id: \.offset) { _, line in
                    Text(line)
                        .font(FreesideFont.cardBody)
                        .foregroundStyle(Color.ink)
                        .fixedSize(horizontal: false, vertical: true)
                }
                if let problem = summary.problem {
                    SettingsNotice(tone: .wax, title: "Release Action Failed", sentence: problem)
                        .padding(.horizontal, -6)
                }
                if !summary.controls.isEmpty {
                    HStack(spacing: 8) {
                        ForEach(summary.controls, id: \.action) { control in
                            Button(control.label) { perform(control.action) }
                                .buttonStyle(
                                    FreesideActionButtonStyle(
                                        tone: control.isPrimary ? .primary : .secondary,
                                        compact: true, expands: false)
                                )
                                .overlay(
                                    RoundedRectangle(cornerRadius: 8)
                                        .strokeBorder(
                                            highlightedAction == control.action ? Color.accentBorder : .clear,
                                            lineWidth: 1
                                        )
                                        .padding(-2)
                                )
                        }
                    }
                }
            }
            .padding(.horizontal, 10)
            .padding(.top, 4)
            .padding(.bottom, 8)
        }

        private var wordColor: Color {
            switch summary.tone {
            case .quiet: .inkDim
            case .attention: .accentText
            case .failure: .waxText
            }
        }
    }
#endif
