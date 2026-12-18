import CoreText
import SwiftUI

#if canImport(AppKit)
    import AppKit
#elseif canImport(UIKit)
    import UIKit
#endif

struct FreesideColorCuts: Sendable {
    let day: UInt32
    let dusk: UInt32
    let dayIC: UInt32
    let duskIC: UInt32

    init(day: UInt32, dusk: UInt32, dayIC: UInt32? = nil, duskIC: UInt32? = nil) {
        self.day = day
        self.dusk = dusk
        self.dayIC = dayIC ?? day
        self.duskIC = duskIC ?? dusk
    }
}

enum FreesidePalette {
    static let ground = FreesideColorCuts(day: 0xEEEEEB, dusk: 0x131416)
    static let ground2 = FreesideColorCuts(day: 0xFAFAF8, dusk: 0x1A1C1F)
    static let ground3 = FreesideColorCuts(day: 0xE4E4E0, dusk: 0x25282C)
    static let sidebarGround = FreesideColorCuts(day: 0xE4E4E0, dusk: 0x1A1C1F)
    static let ruleStrong = FreesideColorCuts(day: 0x7B7B76, dusk: 0x7E838A)
    static let rule = FreesideColorCuts(
        day: 0xD5D5D1, dusk: 0x2B2F33,
        dayIC: ruleStrong.day, duskIC: ruleStrong.dusk)
    static let secondaryBorder = FreesideColorCuts(
        day: 0xC8C8C3, dusk: 0x393E44,
        dayIC: ruleStrong.day, duskIC: ruleStrong.dusk)
    static let ink = FreesideColorCuts(day: 0x212120, dusk: 0xE9E7E0)
    static let inkDim = FreesideColorCuts(day: 0x5C5C58, dusk: 0xB2B0A6)
    static let inkFaint = FreesideColorCuts(
        day: 0x777772, dusk: 0x7F8287,
        dayIC: inkDim.day, duskIC: inkDim.dusk)
    static let accentText = FreesideColorCuts(
        day: 0x7A5A0C, dusk: 0xD4A23A, dayIC: 0x6B4E0B, duskIC: 0xE3B449)
    static let accentBorder = FreesideColorCuts(
        day: 0x8F6B14, dusk: 0x96742B, dayIC: 0x6B4E0B, duskIC: 0xE3B449)
    static let accentWash = FreesideColorCuts(day: 0xEDE4CD, dusk: 0x2B2515)
    static let accentWashSoft = FreesideColorCuts(day: 0xF1ECDD, dusk: 0x221F19)
    static let waxText = FreesideColorCuts(
        day: 0x8A2D1C, dusk: 0xD97553, dayIC: 0x71230F, duskIC: 0xE2855F)
    static let waxWash = FreesideColorCuts(day: 0xEEDAD3, dusk: 0x2A1816)
    static let neutralWash = FreesideColorCuts(day: accentWashSoft.day, dusk: accentWashSoft.dusk)
    static let segmentSelected = FreesideColorCuts(day: ground2.day, dusk: ground3.dusk)
    static let waterText = FreesideColorCuts(
        day: 0x3B6B70, dusk: 0x86B1B6, dayIC: 0x33595E, duskIC: 0x9FC5CA)
    static let waterWash = FreesideColorCuts(day: 0xDAE6E5, dusk: 0x18252A)

    static let milestonePrior = FreesideColorCuts(day: 0xB6B6B0, dusk: 0x4A4E55)
    static let milestoneConnector = FreesideColorCuts(day: rule.day, dusk: ground3.dusk)

    static let quoteWash = FreesideColorCuts(day: accentWashSoft.day, dusk: ground3.dusk)
    static let quoteRule = FreesideColorCuts(day: ruleStrong.day, dusk: accentBorder.dusk)
    static let itemBorder = FreesideColorCuts(
        day: rule.day, dusk: 0x3E434A,
        dayIC: ruleStrong.day, duskIC: ruleStrong.dusk)
    static let noticeAccentWash = FreesideColorCuts(day: accentWash.day, dusk: 0x2E2716)
    static let noticeWaxWash = FreesideColorCuts(day: waxWash.day, dusk: 0x311B17)
    static let hover = FreesideColorCuts(day: ground3.day, dusk: ground3.dusk)
    static let factStripe = FreesideColorCuts(
        day: 0xE9E9E5, dusk: 0x202226, dayIC: ground3.day, duskIC: ground3.dusk)

    static let diffAdd = FreesideColorCuts(day: 0x357040, dusk: 0x82B78E)
    static let diffRemove = FreesideColorCuts(day: 0xA83D2C, dusk: 0xE27E66)
    static let diffAddWash = FreesideColorCuts(day: 0xDDE8DA, dusk: 0x17281B)
    static let diffRemoveWash = FreesideColorCuts(day: 0xF2DBD4, dusk: 0x2F1A17)
}

extension Color {
    fileprivate static func freeside(day: UInt32, dusk: UInt32) -> Color {
        freeside(day: day, dusk: dusk, dayIC: day, duskIC: dusk)
    }

    fileprivate static func freeside(
        day: UInt32, dusk: UInt32, dayIC: UInt32, duskIC: UInt32, standardAlpha: CGFloat = 1
    ) -> Color {
        #if canImport(AppKit)
            Color(
                nsColor: NSColor(name: nil) { appearance in
                    let isDark = appearance.bestMatch(from: [.aqua, .darkAqua]) == .darkAqua
                    let isIncreasedContrast =
                        LaunchInputs.accessibilityContrastOverride()
                        .map { $0 == .increased }
                        ?? NSWorkspace.shared.accessibilityDisplayShouldIncreaseContrast
                    switch (isDark, isIncreasedContrast) {
                    case (true, true): return NSColor(hex: duskIC)
                    case (true, false): return NSColor(hex: dusk).withAlphaComponent(standardAlpha)
                    case (false, true): return NSColor(hex: dayIC)
                    case (false, false): return NSColor(hex: day).withAlphaComponent(standardAlpha)
                    }
                })
        #elseif canImport(UIKit)
            Color(
                uiColor: UIColor { traits in
                    switch (traits.userInterfaceStyle, traits.accessibilityContrast) {
                    case (.dark, .high): UIColor(hex: duskIC)
                    case (.dark, _): UIColor(hex: dusk).withAlphaComponent(standardAlpha)
                    case (_, .high): UIColor(hex: dayIC)
                    default: UIColor(hex: day).withAlphaComponent(standardAlpha)
                    }
                })
        #endif
    }

    fileprivate static func freeside(_ cuts: FreesideColorCuts) -> Color {
        freeside(day: cuts.day, dusk: cuts.dusk, dayIC: cuts.dayIC, duskIC: cuts.duskIC)
    }

    fileprivate static func increasedContrastOnly(_ cuts: FreesideColorCuts) -> Color {
        freeside(
            day: cuts.day, dusk: cuts.dusk, dayIC: cuts.dayIC, duskIC: cuts.duskIC, standardAlpha: 0)
    }

    static let ground = freeside(FreesidePalette.ground)
    static let ground2 = freeside(FreesidePalette.ground2)
    static let ground3 = freeside(FreesidePalette.ground3)
    static let sidebarGround = freeside(FreesidePalette.sidebarGround)
    static let rule = freeside(FreesidePalette.rule)
    static let ruleStrong = freeside(FreesidePalette.ruleStrong)
    static let secondaryBorder = freeside(FreesidePalette.secondaryBorder)
    static let ink = freeside(FreesidePalette.ink)
    static let inkDim = freeside(FreesidePalette.inkDim)
    static let inkFaint = freeside(FreesidePalette.inkFaint)
    static let accentText = freeside(FreesidePalette.accentText)
    static let accentBorder = freeside(FreesidePalette.accentBorder)
    static let waxText = freeside(FreesidePalette.waxText)
    static let waterText = freeside(FreesidePalette.waterText)

    static let accentWash = freeside(FreesidePalette.accentWash)
    static let accentWashSoft = freeside(FreesidePalette.accentWashSoft)
    static let waxWash = freeside(FreesidePalette.waxWash)
    static let neutralWash = freeside(FreesidePalette.neutralWash)
    static let segmentSelected = freeside(FreesidePalette.segmentSelected)
    static let waterWash = freeside(FreesidePalette.waterWash)
    static let milestonePrior = freeside(FreesidePalette.milestonePrior)
    static let milestoneConnector = freeside(FreesidePalette.milestoneConnector)

    static let quoteWash = freeside(FreesidePalette.quoteWash)
    static let quoteRule = freeside(FreesidePalette.quoteRule)
    static let itemBorder = freeside(FreesidePalette.itemBorder)
    static let increasedContrastRowOutline = increasedContrastOnly(FreesidePalette.itemBorder)
    static let noticeAccentWash = freeside(FreesidePalette.noticeAccentWash)
    static let noticeWaxWash = freeside(FreesidePalette.noticeWaxWash)
    static let hover = freeside(FreesidePalette.hover)
    static let factStripe = freeside(FreesidePalette.factStripe)
    static let diffAdd = freeside(FreesidePalette.diffAdd)
    static let diffRemove = freeside(FreesidePalette.diffRemove)
    static let diffAddWash = freeside(FreesidePalette.diffAddWash)
    static let diffRemoveWash = freeside(FreesidePalette.diffRemoveWash)
}

#if canImport(AppKit)
    extension NSColor {
        convenience init(hex: UInt32) {
            self.init(
                srgbRed: CGFloat((hex >> 16) & 0xFF) / 255,
                green: CGFloat((hex >> 8) & 0xFF) / 255,
                blue: CGFloat(hex & 0xFF) / 255,
                alpha: 1)
        }
    }
#elseif canImport(UIKit)
    extension UIColor {
        fileprivate convenience init(hex: UInt32) {
            self.init(
                red: CGFloat((hex >> 16) & 0xFF) / 255,
                green: CGFloat((hex >> 8) & 0xFF) / 255,
                blue: CGFloat(hex & 0xFF) / 255,
                alpha: 1)
        }
    }
#endif

struct FreesideLadder: Equatable, Sendable {
    let floor: CGFloat
    let ask: CGFloat
    let sheetAsk: CGFloat
    let statement: CGFloat
    let rowTitle: CGFloat
    let label: CGFloat
    let body: CGFloat
    let monoValue: CGFloat
    let trailingSummary: CGFloat
    let keyword: CGFloat
    let chip: CGFloat
    let link: CGFloat
    let actionLabel: CGFloat
    let infoMark: CGFloat
    let actionHeight: CGFloat
    let accessibilityActionHeight: CGFloat
    let actionPadding: CGSize
    let sectionGap: CGFloat
    let moduleGap: CGFloat
    let controlGap: CGFloat
    let foldLead: CGFloat

    static let mac = FreesideLadder(
        floor: 11, ask: 20, sheetAsk: 20, statement: 15, rowTitle: 14, label: 13, body: 13, monoValue: 11.5,
        trailingSummary: 12, keyword: 11, chip: 11, link: 13, actionLabel: 13, infoMark: 15,
        actionHeight: 28, accessibilityActionHeight: 40,
        actionPadding: CGSize(width: 14, height: 4),
        sectionGap: 18, moduleGap: 9, controlGap: 8, foldLead: 14)

    static let phone = FreesideLadder(
        floor: 11.5, ask: 24, sheetAsk: 22, statement: 16, rowTitle: 15.5, label: 15, body: 13.5, monoValue: 12.5,
        trailingSummary: 12.5, keyword: 11.5, chip: 11.5, link: 14, actionLabel: 15, infoMark: 16,
        actionHeight: 44, accessibilityActionHeight: 56,
        actionPadding: CGSize(width: 16, height: 7),
        sectionGap: 20, moduleGap: 10, controlGap: 10, foldLead: 16)

    #if os(macOS)
        static let current = mac
    #else
        static let current = phone
    #endif
}

enum FreesideFont {
    @TaskLocal static var screenshotDynamicTypeSize: DynamicTypeSize?

    static let registration: Void = {
        let urls = Bundle.module.urls(forResourcesWithExtension: "ttf", subdirectory: "Fonts") ?? []
        for url in urls {
            CTFontManagerRegisterFontsForURL(url as CFURL, .process, nil)
        }
    }()

    static func size(of style: Font.TextStyle) -> CGFloat {
        #if canImport(AppKit)
            if let screenshotDynamicTypeSize {
                return iOSPointSize(of: style, at: screenshotDynamicTypeSize)
            }
            return floored(NSFont.preferredFont(forTextStyle: platformStyle(style)).pointSize)
        #elseif canImport(UIKit)
            floored(
                UIFont.preferredFont(
                    forTextStyle: platformStyle(style),
                    compatibleWith: UITraitCollection(preferredContentSizeCategory: .large)
                ).pointSize)
        #endif
    }

    static func floored(_ size: CGFloat, on ladder: FreesideLadder = .current) -> CGFloat {
        max(size, ladder.floor)
    }

    #if canImport(AppKit)
        private static func iOSPointSize(
            of style: Font.TextStyle,
            at dynamicTypeSize: DynamicTypeSize
        ) -> CGFloat {
            let sizes:
                (
                    xSmall: CGFloat, large: CGFloat, xxxLarge: CGFloat,
                    accessibility1: CGFloat, accessibility3: CGFloat,
                    accessibility5: CGFloat
                ) =
                    switch style {
                    case .largeTitle, .extraLargeTitle, .extraLargeTitle2:
                        (31, 34, 40, 44, 52, 60)
                    case .title:
                        (25, 28, 34, 38, 48, 58)
                    case .title2:
                        (19, 22, 28, 30, 38, 46)
                    case .title3:
                        (17, 20, 26, 28, 34, 40)
                    case .headline, .body:
                        (14, 17, 23, 25, 31, 37)
                    case .callout:
                        (13, 16, 22, 24, 30, 36)
                    case .subheadline:
                        (12, 15, 21, 23, 28, 34)
                    case .footnote:
                        (12, 13, 19, 21, 25, 29)
                    case .caption:
                        (11, 12, 18, 20, 24, 28)
                    case .caption2:
                        (11, 11, 17, 18, 22, 26)
                    @unknown default:
                        (14, 17, 23, 25, 31, 37)
                    }

            return switch dynamicTypeSize {
            case .xSmall: sizes.xSmall
            case .large: sizes.large
            case .xxxLarge: sizes.xxxLarge
            case .accessibility1: sizes.accessibility1
            case .accessibility3: sizes.accessibility3
            case .accessibility5: sizes.accessibility5
            default:
                preconditionFailure("Unsupported screenshot Dynamic Type size")
            }
        }

        private static func platformStyle(_ style: Font.TextStyle) -> NSFont.TextStyle {
            switch style {
            case .largeTitle: .largeTitle
            case .title: .title1
            case .title2: .title2
            case .title3: .title3
            case .headline: .headline
            case .subheadline: .subheadline
            case .body: .body
            case .callout: .callout
            case .footnote: .footnote
            case .caption: .caption1
            case .caption2: .caption2
            case .extraLargeTitle, .extraLargeTitle2: .largeTitle
            @unknown default: .body
            }
        }
    #elseif canImport(UIKit)
        private static func platformStyle(_ style: Font.TextStyle) -> UIFont.TextStyle {
            switch style {
            case .largeTitle: .largeTitle
            case .title: .title1
            case .title2: .title2
            case .title3: .title3
            case .headline: .headline
            case .subheadline: .subheadline
            case .body: .body
            case .callout: .callout
            case .footnote: .footnote
            case .caption: .caption1
            case .caption2: .caption2
            case .extraLargeTitle, .extraLargeTitle2: .largeTitle
            @unknown default: .body
            }
        }
    #endif

    static func serif(_ style: Font.TextStyle, scale: CGFloat = 1) -> Font {
        .custom("FreesideSerif-Medium", size: size(of: style) * scale, relativeTo: style)
    }

    static func sans(_ style: Font.TextStyle, weight: Font.Weight = .regular) -> Font {
        let name =
            switch weight {
            case .semibold, .bold, .heavy, .black: "IBMPlexSans-SmBld"
            case .medium: "IBMPlexSans-Medm"
            default: "IBMPlexSans"
            }
        return .custom(name, size: size(of: style), relativeTo: style)
    }

    static func mono(_ style: Font.TextStyle, weight: Font.Weight = .regular) -> Font {
        let name =
            switch weight {
            case .semibold, .bold, .heavy, .black: "IBMPlexMono-SmBld"
            case .medium: "IBMPlexMono-Medm"
            default: "IBMPlexMono"
            }
        return .custom(name, size: size(of: style), relativeTo: style)
    }

    private static func fixed(
        _ name: String, _ size: CGFloat, relativeTo style: Font.TextStyle
    ) -> Font {
        #if os(macOS)
            .custom(name, fixedSize: screenshotMetricBase(size, relativeTo: style))
        #else
            .custom(name, size: size, relativeTo: style)
        #endif
    }

    private static let ladder = FreesideLadder.current
    static let keywordSize = ladder.keyword
    static let chipSize = ladder.chip
    static let statementSize = ladder.statement
    static let trailingSummarySize = ladder.trailingSummary
    static let keywordTracking: CGFloat = 0.08 * keywordSize
    static let chipTracking: CGFloat = 0.04 * chipSize

    static var cardBody: Font { fixed("IBMPlexSans", ladder.body, relativeTo: .body) }
    static var ask: Font { fixed("FreesideSerif-Medium", ladder.ask, relativeTo: .title2) }
    static var sheetAsk: Font { fixed("FreesideSerif-Medium", ladder.sheetAsk, relativeTo: .title3) }
    static var statement: Font { fixed("FreesideSerif-Regular", ladder.statement, relativeTo: .body) }
    static func summary(strong: Bool = false, code: Bool = false) -> Font {
        fixed(plexName(strong: strong, code: code), ladder.statement, relativeTo: .body)
    }
    static func cardBody(strong: Bool, code: Bool) -> Font {
        fixed(plexName(strong: strong, code: code), ladder.body, relativeTo: .body)
    }
    private static func plexName(strong: Bool, code: Bool) -> String {
        code
            ? (strong ? "IBMPlexMono-SmBld" : "IBMPlexMono")
            : (strong ? "IBMPlexSans-SmBld" : "IBMPlexSans")
    }
    static var message: Font { statement }
    static var optionLabel: Font { fixed("FreesideSerif-Medium", ladder.statement, relativeTo: .body) }
    static var rowTitle: Font { fixed("FreesideSerif-Regular", ladder.rowTitle, relativeTo: .body) }
    static var eventTitle: Font { fixed("IBMPlexSans", ladder.rowTitle, relativeTo: .body) }
    static var factLabel: Font { fixed("IBMPlexSans", ladder.label, relativeTo: .callout) }
    static var monoValue: Font { fixed("IBMPlexMono", ladder.monoValue, relativeTo: .callout) }
    static var strongMonoValue: Font { fixed("IBMPlexMono-SmBld", ladder.monoValue, relativeTo: .callout) }
    static var trailingSummary: Font { fixed("IBMPlexMono", ladder.trailingSummary, relativeTo: .footnote) }
    static var actionLabel: Font { fixed("IBMPlexSans-Medm", ladder.actionLabel, relativeTo: .body) }
    static var noticeAction: Font { fixed("IBMPlexSans-Medm", ladder.link, relativeTo: .body) }
    static func railTitle(emphasized: Bool) -> Font {
        fixed(emphasized ? "IBMPlexSans-SmBld" : "IBMPlexSans", ladder.label, relativeTo: .callout)
    }
    static let readerContextSize: CGFloat = 13
    static let readerHeadingCapHeight: CGFloat = 0.698 * readerContextSize
    static var readerRowTitle: Font { fixed("FreesideSerif-Medium", ladder.statement, relativeTo: .body) }
    static var readerRowContext: Font { fixed("IBMPlexSans", ladder.trailingSummary, relativeTo: .footnote) }
    static var readerTitle: Font { fixed("FreesideSerif-Medium", 21, relativeTo: .title2) }
    static var readerQuestion: Font { fixed("FreesideSerif-Medium", 18, relativeTo: .title3) }
    static var readerBody: Font { fixed("IBMPlexSans", 15, relativeTo: .body) }
    static var readerChoice: Font { fixed("IBMPlexSans-Medm", 15, relativeTo: .body) }
    static var readerContext: Font { fixed("IBMPlexSans", readerContextSize, relativeTo: .callout) }
    static var readerHeading: Font { fixed("IBMPlexSans-Medm", readerContextSize, relativeTo: .callout) }
    static var readerAction: Font { fixed("IBMPlexSans-Medm", 14, relativeTo: .body) }
    static var attachmentFact: Font { fixed("IBMPlexMono", keywordSize, relativeTo: .caption2) }
    static var stageName: Font { fixed("IBMPlexMono", keywordSize, relativeTo: .caption2) }
    static func attachmentState(emphasized: Bool = false) -> Font {
        fixed(emphasized ? "IBMPlexSans-SmBld" : "IBMPlexSans", keywordSize, relativeTo: .caption)
    }
    static var disclosureGlyph: Font { fixed("IBMPlexSans", 10, relativeTo: .callout) }
    static var infoGlyph: Font { fixed("IBMPlexSans", ladder.infoMark, relativeTo: .caption2) }

    static var title: Font { serif(.title2) }
    static var largeTitle: Font { serif(.largeTitle) }
    static var itemTitle: Font { serif(.headline, scale: 1.1) }
    static var sectionTitle: Font { serif(.title3) }
    static var body: Font { sans(.body) }
    static var callout: Font { sans(.callout) }
    static var subheadline: Font { sans(.subheadline) }
    static var caption: Font { sans(.caption) }
    static var monoCallout: Font { mono(.callout) }
    static var monoCaption: Font { mono(.caption) }
    static var keyword: Font { fixed("IBMPlexMono-Medm", keywordSize, relativeTo: .caption2) }
    static var keywordStrong: Font { fixed("IBMPlexMono-SmBld", keywordSize, relativeTo: .caption2) }
    static var chip: Font { fixed("IBMPlexMono-Medm", chipSize, relativeTo: .caption2) }
}

struct StateChip: View {
    typealias Cut = StateChipCut

    let label: String
    let color: Color
    var dashed = false
    var glyph: String? = nil
    var cut: Cut? = nil
    var fill: Color? = nil
    @Environment(\.dynamicTypeSize) private var dynamicTypeSize

    var body: some View {
        Group {
            if dynamicTypeSize >= .accessibility1 {
                Text((glyph.map { "\($0) " } ?? "") + label)
                    .font(FreesideFont.callout)
            } else {
                Text((glyph.map { "\($0) " } ?? "") + label)
                    .font(FreesideFont.chip)
                    .tracking(FreesideFont.chipTracking)
                    .lineLimit(cut == nil ? 1 : nil)
                    .fixedSize(horizontal: cut == nil, vertical: true)
                    .padding(.horizontal, 8)
                    .padding(.vertical, 3)
                    .background(fill.map { RoundedRectangle(cornerRadius: 3).fill($0) })
                    .overlay(
                        RoundedRectangle(cornerRadius: 3)
                            .strokeBorder(
                                cut?.border ?? color,
                                style: StrokeStyle(
                                    lineWidth: 1,
                                    dash: dashed ? [2, 2] : []))
                    )
            }
        }
        .foregroundStyle(color)
        .accessibilityElement(children: .ignore)
        .accessibilityAddTraits(.isStaticText)
        .accessibilityLabel(label)
    }
}

extension StateChipCut {
    var border: Color {
        switch self {
        case .attention: .accentBorder
        case .ink: .ruleStrong
        case .faint: .secondaryBorder
        }
    }

    var text: Color {
        switch self {
        case .attention: .accentText
        case .ink: .ink
        case .faint: .inkDim
        }
    }
}

extension StateChip {
    init(label: String, cut: Cut, fill: Color? = nil) {
        self.init(label: label, color: cut.text, cut: cut, fill: fill)
    }
}

struct KeywordLabel: View {
    let text: String
    var color: Color = .inkDim
    var isStrong = false
    @Environment(\.readerTreatment) private var readerTreatment

    var body: some View {
        if readerTreatment {
            Text(text)
                .font(FreesideFont.readerHeading)
                .foregroundStyle(color)
        } else {
            Text(text)
                .textCase(.uppercase)
                .font(isStrong ? FreesideFont.keywordStrong : FreesideFont.keyword)
                .tracking(FreesideFont.keywordTracking)
                .foregroundStyle(color)
        }
    }
}

struct UnverifiedLabel: View {
    static let explanation = "Written by the agent, not checked by the daemon."

    let text: String
    var carriesInfo = false
    var rendersInteractiveControls = true
    var attribution = Attribution.written

    enum Attribution {
        case written
        case spokenOnly
    }

    @State private var showsExplanation = false

    var body: some View {
        HStack(alignment: .lastTextBaseline, spacing: 6) {
            switch attribution {
            case .written:
                KeywordLabel(text: "\(text) (unverified)")
            case .spokenOnly:
                KeywordLabel(text: text)
                    .accessibilityLabel("\(text) (unverified)")
                    .accessibilityAddTraits(.isHeader)
            }
            if carriesInfo {
                infoControl
            }
        }
    }

    @ViewBuilder private var infoControl: some View {
        if rendersInteractiveControls {
            Button {
                showsExplanation = true
            } label: {
                glyph
                    .padding(12)
                    .contentShape(Rectangle())
                    .padding(-12)
            }
            .buttonStyle(.plain)
            .accessibilityLabel("About unverified content")
            .popover(isPresented: $showsExplanation) {
                Text(Self.explanation)
                    .font(FreesideFont.callout)
                    .foregroundStyle(Color.ink)
                    .frame(maxWidth: 280, alignment: .leading)
                    .fixedSize(horizontal: false, vertical: true)
                    .padding(12)
                    .presentationCompactAdaptation(.popover)
            }
        } else {
            glyph.accessibilityHidden(true)
        }
    }

    private var glyph: some View {
        Image(systemName: "info.circle")
            .font(FreesideFont.infoGlyph)
            .foregroundStyle(Color.inkDim)
    }
}

struct SentenceDisclosure<Content: View, MenuItems: View>: View {
    let label: String
    var summary: String? = nil
    var spokenLabel: String? = nil
    @Binding var isExpanded: Bool
    @Environment(\.readerTreatment) private var readerTreatment
    private let menuItems: (() -> MenuItems)?
    @ViewBuilder let content: () -> Content

    init(
        label: String, summary: String? = nil, spokenLabel: String? = nil, isExpanded: Binding<Bool>,
        menuItems: (() -> MenuItems)?, @ViewBuilder content: @escaping () -> Content
    ) {
        self.label = label
        self.summary = summary
        self.spokenLabel = spokenLabel
        _isExpanded = isExpanded
        self.menuItems = menuItems
        self.content = content
    }

    var body: some View {
        VStack(alignment: .leading, spacing: FreesideLadder.current.moduleGap) {
            spoken(menu(toggle))
                .accessibilityValue(isExpanded ? "Expanded" : "Collapsed")
            if isExpanded {
                content()
            }
        }
    }

    @ViewBuilder
    private func menu(_ control: some View) -> some View {
        if let menuItems {
            control.copyMenu(menuItems)
        } else {
            control
        }
    }

    @ViewBuilder
    private func spoken(_ control: some View) -> some View {
        if let spokenLabel {
            control.accessibilityLabel(Text(spokenLabel))
        } else {
            control
        }
    }

    private var toggle: some View {
        Button {
            isExpanded.toggle()
        } label: {
            HStack(alignment: .firstTextBaseline, spacing: 8) {
                if readerTreatment {
                    labelText
                } else {
                    Image(systemName: "arrowtriangle.right.fill")
                        .font(FreesideFont.disclosureGlyph)
                        .foregroundStyle(Color.accentText)
                        .rotationEffect(.degrees(isExpanded ? 90 : 0))
                        .accessibilityHidden(true)
                    labelText
                }
            }
            .frame(maxWidth: .infinity, alignment: .leading)
            .padding(.vertical, 8)
            .contentShape(Rectangle())
            .padding(.vertical, -8)
        }
        .buttonStyle(.plain)
        .freesideFocusRing(cornerRadius: 4)
    }

    @ViewBuilder private var labelText: some View {
        if let summary {
            ViewThatFits(in: .horizontal) {
                HStack(alignment: .firstTextBaseline, spacing: 8) {
                    title
                    summaryText(summary)
                    readerMark
                }
                VStack(alignment: .leading, spacing: 3) {
                    HStack(alignment: .firstTextBaseline, spacing: 8) {
                        title
                        readerMark
                    }
                    summaryText(summary)
                }
            }
        } else {
            HStack(alignment: .firstTextBaseline, spacing: 8) {
                title
                readerMark
            }
        }
    }

    @ViewBuilder private var readerMark: some View {
        if readerTreatment {
            ReaderDisclosureMark(isExpanded: isExpanded)
        }
    }

    private var title: some View {
        Text(label)
            .font(readerTreatment ? FreesideFont.readerHeading : FreesideFont.factLabel)
            .foregroundStyle(readerTreatment ? Color.inkDim : Color.ink)
            .multilineTextAlignment(.leading)
    }

    private func summaryText(_ summary: String) -> some View {
        Text(summary)
            .font(readerTreatment ? FreesideFont.readerContext : FreesideFont.trailingSummary)
            .foregroundStyle(Color.inkDim)
            .multilineTextAlignment(.leading)
    }
}

extension SentenceDisclosure where MenuItems == EmptyView {
    init(
        label: String, summary: String? = nil, spokenLabel: String? = nil, isExpanded: Binding<Bool>,
        @ViewBuilder content: @escaping () -> Content
    ) {
        self.label = label
        self.summary = summary
        self.spokenLabel = spokenLabel
        _isExpanded = isExpanded
        menuItems = nil
        self.content = content
    }
}

struct QuoteBlock<Content: View>: View {
    var producer: String? = nil
    var carriesInfo = false
    var rendersInteractiveControls = true
    @ViewBuilder let content: () -> Content
    @Environment(\.decisionReader) private var decisionReader

    var body: some View {
        if decisionReader {
            quote
        } else {
            quote
                .padding(.horizontal, 16)
                .padding(.vertical, 12)
                .quoteSurface()
        }
    }

    private var quote: some View {
        VStack(alignment: .leading, spacing: 4) {
            if let producer {
                UnverifiedLabel(
                    text: producer, carriesInfo: carriesInfo,
                    rendersInteractiveControls: rendersInteractiveControls)
            }
            content()
        }
        .frame(maxWidth: .infinity, alignment: .leading)
    }
}

struct SystemCallout<Content: View>: View {
    @ViewBuilder let content: () -> Content

    var body: some View {
        VStack(alignment: .leading, spacing: 2) {
            content()
        }
        .frame(maxWidth: .infinity, alignment: .leading)
        .padding(.horizontal, 14)
        .padding(.vertical, 10)
        .padding(.leading, 4)
        .background(alignment: .leading) { Color.accentBorder.frame(width: 4) }
        .background(Color.accentWash)
        .clipShape(RoundedRectangle(cornerRadius: 6))
    }
}

struct Notice: View {
    enum Tone: CaseIterable {
        case neutral
        case accent
        case wax

        var wash: Color {
            switch self {
            case .neutral: .neutralWash
            case .accent: .noticeAccentWash
            case .wax: .noticeWaxWash
            }
        }

        var tint: Color {
            switch self {
            case .neutral: .inkDim
            case .accent: .accentText
            case .wax: .waxText
            }
        }

        var actionTone: FreesideActionButtonStyle.Tone {
            switch self {
            case .neutral, .accent: .secondary
            case .wax: .destructive
            }
        }
    }

    struct Action {
        let label: String
        var accessibilityLabel: String? = nil
        var isEnabled = true
        var isHighlighted = false
        let handler: () -> Void
    }

    let tone: Tone
    let keyword: String
    let sentence: String
    var drawn: Text? = nil
    var action: Action? = nil

    var body: some View {
        VStack(alignment: .leading, spacing: 4) {
            ViewThatFits(in: .horizontal) {
                HStack(alignment: .firstTextBaseline, spacing: 12) {
                    KeywordLabel(text: keyword, color: tone.tint)
                    sentenceText
                    Spacer(minLength: 0)
                }
                VStack(alignment: .leading, spacing: 4) {
                    KeywordLabel(text: keyword, color: tone.tint)
                    sentenceText
                }
            }
            if let action {
                Button(action.label, action: action.handler)
                    .buttonStyle(FreesideActionButtonStyle(tone: tone.actionTone, expands: false))
                    .disabled(!action.isEnabled)
                    .accessibilityLabel(action.accessibilityLabel ?? action.label)
                    .overlay {
                        if action.isHighlighted {
                            RoundedRectangle(cornerRadius: 8)
                                .strokeBorder(Color.accentBorder, lineWidth: 1)
                                .padding(-2)
                        }
                    }
                    .padding(.top, 2)
            }
        }
        .frame(maxWidth: .infinity, alignment: .leading)
        .padding(.horizontal, 14)
        .padding(.vertical, 10)
        .background(RoundedRectangle(cornerRadius: 6).fill(tone.wash))
    }

    private var sentenceText: some View {
        (drawn ?? Text(sentence))
            .font(FreesideFont.cardBody)
            .foregroundStyle(Color.inkDim)
            .multilineTextAlignment(.leading)
    }
}

struct CardEyebrow<Trailing: View>: View {
    let keyword: String
    var carriesInfo = false
    var rendersInteractiveControls = true
    @ViewBuilder let trailing: () -> Trailing
    @Environment(\.dynamicTypeSize) private var dynamicTypeSize

    var body: some View {
        if dynamicTypeSize.isAccessibilitySize {
            VStack(alignment: .leading, spacing: 8) {
                keywordLabel
                trailing()
            }
            .frame(maxWidth: .infinity, alignment: .leading)
        } else {
            HStack(alignment: .center, spacing: 12) {
                keywordLabel
                Spacer(minLength: 0)
                trailing()
            }
        }
    }

    @ViewBuilder private var keywordLabel: some View {
        if carriesInfo {
            UnverifiedLabel(
                text: keyword, carriesInfo: true,
                rendersInteractiveControls: rendersInteractiveControls)
        } else {
            KeywordLabel(text: keyword)
                .accessibilityAddTraits(.isHeader)
        }
    }
}

extension CardEyebrow where Trailing == StateChip? {
    init(
        keyword: String, chip: StateChip? = nil, carriesInfo: Bool = false,
        rendersInteractiveControls: Bool = true
    ) {
        self.init(
            keyword: keyword, carriesInfo: carriesInfo,
            rendersInteractiveControls: rendersInteractiveControls
        ) { chip }
    }
}

struct CompactMark: View {
    let text: String

    var body: some View {
        KeywordLabel(text: text, color: .accentText)
    }
}

struct ChoiceList<Value: Hashable>: View {
    enum Register {
        case quote
        case item
    }

    enum Style {
        case card
        case quiet
    }

    struct Option: Identifiable {
        let value: Value
        let label: String
        var consequence: String? = nil
        var mark: String? = nil
        var key: ChoiceKey = .none
        var spokenLabel: String? = nil
        let register: Register
        var isEnabled = true
        var detail: AnyView? = nil
        var accessibilityValue: String? = nil
        var id: Value { value }
    }

    let accessibilityLabel: String
    let options: [Option]
    @Binding var selection: Value
    var isInert = false
    var style = Style.card
    var onPress: () -> Void = {}

    @FocusState private var isFocused: Bool
    @State private var hoveredOption: Value?

    @ViewBuilder
    var body: some View {
        if isInert {
            stack { inertOption($0) }
                .accessibilityElement(children: .contain)
                .accessibilityLabel(accessibilityLabel)
        } else {
            interactiveList
        }
    }

    private var interactiveList: some View {
        stack { optionButton($0) }
            .overlay {
                if style == .quiet {
                    RoundedRectangle(cornerRadius: ReaderScale.blockRadius + 3)
                        .inset(by: -3)
                        .strokeBorder(isFocused ? Color.accentBorder : .clear, lineWidth: 1)
                }
            }
            .focusable()
            .focused($isFocused)
            .focusEffectDisabled()
            .onKeyPress(.upArrow) { move(by: -1) }
            .onKeyPress(.downArrow) { move(by: 1) }
            .accessibilityElement(children: .contain)
            .accessibilityLabel(accessibilityLabel)
    }

    @ViewBuilder
    private func stack(_ row: @escaping (Option) -> some View) -> some View {
        switch style {
        case .card:
            VStack(alignment: .leading, spacing: 10) {
                ForEach(options) { row($0) }
            }
        case .quiet:
            VStack(alignment: .leading, spacing: 0) {
                ForEach(options) { option in
                    row(option)
                        .overlay(alignment: .top) {
                            if option.id != options.first?.id {
                                ReaderRule().padding(.horizontal, 6)
                            }
                        }
                }
            }
            .readerBlock()
        }
    }

    @ViewBuilder
    private func inertOption(_ option: Option) -> some View {
        let isSelected = option.value == selection
        Group {
            switch style {
            case .card:
                ChoiceOptionSurface<Value, _>(
                    register: option.register, isSelected: isSelected, showsMark: false,
                    wash: option.register == .quote ? .quoteWash : .clear, isFocused: false,
                    label: optionContent(option))
            case .quiet:
                QuietChoiceRow(
                    key: option.key, isSelected: isSelected, showsMark: false, wash: .clear,
                    label: optionContent(option))
            }
        }
        .spokenChoice(option.spokenLabel)
        .accessibilityValue(option.accessibilityValue ?? "")
        .accessibilityAddTraits(isSelected ? .isSelected : [])
    }

    private func optionContent(_ option: Option) -> some View {
        VStack(alignment: .leading, spacing: 3) {
            optionLabel(option)
            if let consequence = option.consequence {
                Text(consequence)
                    .font(style == .quiet ? FreesideFont.readerContext : FreesideFont.cardBody)
                    .foregroundStyle(option.isEnabled ? Color.inkDim : Color.inkFaint)
                    .multilineTextAlignment(.leading)
                    .fixedSize(horizontal: false, vertical: true)
            }
            if let detail = option.detail {
                detail
            }
        }
    }

    @ViewBuilder
    private func styledButton(_ option: Option, isSelected: Bool) -> some View {
        let button = Button {
            selection = option.value
            onPress()
        } label: {
            optionContent(option)
        }
        switch style {
        case .card:
            button.buttonStyle(
                ChoiceOptionStyle(
                    register: option.register,
                    isSelected: isSelected,
                    isHovered: hoveredOption == option.value,
                    isFocused: isFocused && isSelected))
        case .quiet:
            button
                .buttonStyle(
                    QuietChoiceStyle(
                        key: option.key, isSelected: isSelected, isHovered: hoveredOption == option.value)
                )
                .spokenButton(option.spokenLabel)
        }
    }

    private func optionButton(_ option: Option) -> some View {
        let isSelected = option.value == selection
        return styledButton(option, isSelected: isSelected)
            .focusable(false)
            .disabled(!option.isEnabled)
            .onHover { hovering in
                if hovering, option.isEnabled {
                    hoveredOption = option.value
                } else if hoveredOption == option.value {
                    hoveredOption = nil
                }
            }
            .accessibilityValue(option.accessibilityValue ?? "")
            .accessibilityAddTraits(isSelected ? .isSelected : [])
    }

    @ViewBuilder
    private func optionLabel(_ option: Option) -> some View {
        let label = Text(option.label)
            .font(style == .quiet ? FreesideFont.readerChoice : FreesideFont.optionLabel)
            .foregroundStyle(option.isEnabled ? Color.ink : Color.inkFaint)
            .multilineTextAlignment(.leading)
            .fixedSize(horizontal: false, vertical: true)
        if let mark = option.mark {
            ViewThatFits(in: .horizontal) {
                HStack(alignment: .firstTextBaseline, spacing: 12) {
                    label
                    if style == .card { Spacer(minLength: 0) }
                    markText(mark)
                }
                VStack(alignment: .leading, spacing: 3) {
                    label
                    markText(mark)
                }
            }
        } else {
            label
        }
    }

    @ViewBuilder
    private func markText(_ mark: String) -> some View {
        switch style {
        case .card: CompactMark(text: mark)
        case .quiet:
            Text(mark)
                .font(FreesideFont.readerContext)
                .foregroundStyle(Color.inkDim)
        }
    }

    private func move(by offset: Int) -> KeyPress.Result {
        let selectedIndex = options.firstIndex(where: { $0.value == selection })
        guard
            let nextIndex = Self.indexAfterMoving(
                isEnabled: options.map(\.isEnabled), selectedIndex: selectedIndex, offset: offset)
        else {
            return .ignored
        }
        if nextIndex != selectedIndex { selection = options[nextIndex].value }
        return .handled
    }

    static func indexAfterMoving(isEnabled: [Bool], selectedIndex: Int?, offset: Int) -> Int? {
        guard isEnabled.contains(true) else { return nil }
        let step = offset > 0 ? 1 : -1
        guard let selectedIndex else {
            return step > 0 ? isEnabled.firstIndex(of: true) : isEnabled.lastIndex(of: true)
        }
        var index = selectedIndex + step
        while isEnabled.indices.contains(index) {
            if isEnabled[index] { return index }
            index += step
        }
        return selectedIndex
    }
}

private struct ChoiceOptionStyle<Value: Hashable>: ButtonStyle {
    let register: ChoiceList<Value>.Register
    let isSelected: Bool
    let isHovered: Bool
    let isFocused: Bool

    func makeBody(configuration: Configuration) -> some View {
        ChoiceOptionSurface<Value, _>(
            register: register, isSelected: isSelected, showsMark: true,
            wash: fill(isPressed: configuration.isPressed), isFocused: isFocused,
            label: configuration.label)
    }

    private func fill(isPressed: Bool) -> Color {
        if isPressed { return .accentWashSoft }
        if isHovered { return .hover }
        return register == .quote ? .quoteWash : .clear
    }
}

private struct ChoiceOptionSurface<Value: Hashable, Label: View>: View {
    let register: ChoiceList<Value>.Register
    let isSelected: Bool
    let showsMark: Bool
    let wash: Color
    let isFocused: Bool
    let label: Label

    var body: some View {
        HStack(alignment: .top, spacing: 10) {
            if showsMark {
                mark
                    .padding(.top, 4)
            }
            surface(
                label
                    .frame(maxWidth: .infinity, alignment: .leading)
                    .padding(.horizontal, 14)
                    .padding(.vertical, 10),
                wash: wash
            )
            .overlay(shape.strokeBorder(border, lineWidth: 1))
            .overlay(
                shape.inset(by: -3)
                    .strokeBorder(isFocused ? Color.accentBorder : .clear, lineWidth: 1)
            )
        }
        .contentShape(Rectangle())
    }

    private var shape: RoundedRectangle {
        RoundedRectangle(cornerRadius: register == .quote ? 6 : 8)
    }

    @ViewBuilder
    private func surface(_ content: some View, wash: Color) -> some View {
        switch register {
        case .quote: content.quoteSurface(wash: wash)
        case .item: content.background(wash).clipShape(shape)
        }
    }

    private var mark: some View {
        Group {
            if isSelected {
                Circle().fill(Color.ink)
            } else {
                Circle().strokeBorder(Color.ruleStrong, lineWidth: 1.5)
            }
        }
        .frame(width: 14, height: 14)
        .accessibilityHidden(true)
    }

    private var border: Color {
        if isSelected { return .ink }
        return register == .quote ? .clear : .itemBorder
    }
}

struct ChronologyMarker: View {
    enum Kind: Equatable {
        case current, prior, stageStart, failure
    }

    enum Disclosure: Equatable {
        case closed, open
    }

    static let diameter: CGFloat = 10
    private static let ringWidth: CGFloat = 1.5
    let kind: Kind
    var disclosure: Disclosure?

    init(isCurrent: Bool) {
        kind = isCurrent ? .current : .prior
    }

    init(kind: Kind, disclosure: Disclosure? = nil) {
        self.kind = kind
        self.disclosure = disclosure
    }

    private var color: Color {
        switch kind {
        case .current: .ink
        case .prior: .milestonePrior
        case .stageStart: .diffAdd
        case .failure: .waxText
        }
    }

    var body: some View {
        Group {
            if let disclosure {
                Group {
                    if kind == .prior {
                        DisclosureTriangle(inset: Self.ringWidth / 2)
                            .stroke(color, style: StrokeStyle(lineWidth: Self.ringWidth, lineJoin: .round))
                    } else {
                        DisclosureTriangle(inset: 0).fill(color)
                    }
                }
                .rotationEffect(.degrees(disclosure == .open ? 90 : 0))
            } else if kind == .prior {
                Circle().strokeBorder(color, lineWidth: Self.ringWidth)
            } else {
                Circle().fill(color)
            }
        }
        .frame(width: Self.diameter, height: Self.diameter)
        .accessibilityHidden(true)
    }
}

private struct DisclosureTriangle: Shape {
    let inset: CGFloat

    func path(in rect: CGRect) -> Path {
        let box = rect.insetBy(dx: rect.width * 0.1 + inset, dy: inset)
        var path = Path()
        path.move(to: CGPoint(x: box.minX, y: box.minY))
        path.addLine(to: CGPoint(x: box.maxX, y: box.midY))
        path.addLine(to: CGPoint(x: box.minX, y: box.maxY))
        path.closeSubpath()
        return path
    }
}

struct FreesideLink: View {
    let title: String
    private let font: Font

    init(title: String, style: Font.TextStyle = .callout) {
        self.title = title
        font = FreesideFont.sans(style, weight: .medium)
    }

    init(title: String, face: Font) {
        self.title = title
        font = face
    }

    var body: some View {
        Text("\(title) ›")
            .font(font)
            .foregroundStyle(Color.accentText)
            .accessibilityLabel(title)
    }
}

struct FactRow: View {
    static let stackThreshold = 40

    static func stacks(_ value: String, at size: DynamicTypeSize) -> Bool {
        size >= .accessibility1 || value.count > stackThreshold
    }

    let label: String
    let value: String
    var valueColor: Color? = nil
    private(set) var chip: StateChip? = nil
    var drawn: Text? = nil
    var isTechnical = false
    @Environment(\.dynamicTypeSize) private var dynamicTypeSize
    @Environment(\.decisionReader) private var decisionReader

    var body: some View {
        if decisionReader {
            ReaderFact(label: label) { valueContent }
        } else if Self.stacks(value, at: dynamicTypeSize) {
            StackedFact(label: label) { valueContent }
        } else {
            HStack(alignment: .firstTextBaseline) {
                labelText
                Spacer(minLength: 12)
                valueContent
                    .multilineTextAlignment(.trailing)
            }
            .reportsFactRow()
        }
    }

    private var labelText: some View {
        FactLabel(label: label)
    }

    @ViewBuilder private var valueContent: some View {
        if let chip {
            chip
        } else {
            (drawn ?? Text(value))
                .font(decisionReader && !isTechnical ? FreesideFont.readerBody : FreesideFont.monoValue)
                .foregroundStyle(valueColor ?? .ink)
        }
    }
}

private struct FactLabel: View {
    let label: String

    var body: some View {
        Text(label)
            .font(FreesideFont.factLabel)
            .foregroundStyle(Color.ink)
    }
}

struct StackedFact<Value: View>: View {
    let label: String
    @ViewBuilder let value: Value
    @Environment(\.decisionReader) private var decisionReader

    var body: some View {
        if decisionReader {
            ReaderFact(label: label) { value }
        } else {
            VStack(alignment: .leading, spacing: 3) {
                FactLabel(label: label)
                value
                    .fixedSize(horizontal: false, vertical: true)
            }
            .reportsFactRow()
        }
    }
}

extension DiffCounts {
    var text: Text {
        Text(
            "\(Text("+\(added)").foregroundStyle(Color.diffAdd)) \(Text("\u{2212}\(removed)").foregroundStyle(Color.diffRemove))"
        )
    }

    static func text(_ measurements: [DiffCounts]) -> Text {
        measurements.dropFirst().reduce(measurements.first?.text ?? Text(verbatim: "")) {
            Text("\($0)\(growthSeparator)\($1.text)")
        }
    }
}

struct FactLinkRow: View {
    let label: String
    let value: String
    var accessibilityName: String? = nil
    let action: () -> Void
    @Environment(\.dynamicTypeSize) private var dynamicTypeSize
    @Environment(\.decisionReader) private var decisionReader

    var body: some View {
        Button(action: action) {
            Group {
                if decisionReader {
                    ReaderFact(label: label) { ReaderLink(title: Text(value)) }
                } else if FactRow.stacks(value, at: dynamicTypeSize) {
                    VStack(alignment: .leading, spacing: 3) {
                        labelText
                        valueLink
                    }
                    .frame(maxWidth: .infinity, alignment: .leading)
                } else {
                    HStack(alignment: .firstTextBaseline) {
                        labelText
                        Spacer(minLength: 12)
                        valueLink
                            .multilineTextAlignment(.trailing)
                    }
                }
            }
            .contentShape(Rectangle())
        }
        .buttonStyle(.plain)
        .accessibilityLabel("Open \(accessibilityName ?? label): \(value)")
        .reportsFactRow()
    }

    private var labelText: some View {
        Text(label)
            .font(FreesideFont.factLabel)
            .foregroundStyle(Color.ink)
    }

    private var valueLink: some View {
        FreesideLink(title: value, face: FreesideFont.noticeAction)
            .fixedSize(horizontal: false, vertical: true)
    }
}

extension FactRow {
    init(label: String, chip: StateChip) {
        self.init(label: label, value: chip.label, chip: chip)
    }
}

struct FactGroup<Content: View>: View {
    let spacing: CGFloat
    @ViewBuilder let content: Content

    var body: some View {
        VStack(alignment: .leading, spacing: spacing) {
            content
        }
        .frame(maxWidth: .infinity, alignment: .leading)
        .backgroundPreferenceValue(FactRowFrames.self) { rows in
            GeometryReader { proxy in
                let bands = FactStripe.bands(
                    rows: rows.map { proxy[$0] }, width: proxy.size.width, spacing: spacing)
                Path { path in
                    for band in bands {
                        path.addRoundedRect(
                            in: band,
                            cornerSize: CGSize(width: FactStripe.cornerRadius, height: FactStripe.cornerRadius))
                    }
                }
                .fill(Color.factStripe)
            }
            .allowsHitTesting(false)
            .accessibilityHidden(true)
        }
        .transformPreference(FactRowFrames.self) { $0 = [] }
    }
}

enum FactStripe {
    static let outset: CGFloat = 6
    static let cornerRadius: CGFloat = 4

    static func bands(rows: [CGRect], width: CGFloat, spacing: CGFloat) -> [CGRect] {
        rows.enumerated().compactMap { index, row in
            guard index.isMultiple(of: 2) == false else { return nil }
            return CGRect(
                x: -outset, y: row.minY - spacing / 2,
                width: width + 2 * outset, height: row.height + spacing)
        }
    }
}

private struct FactRowFrames: PreferenceKey {
    static var defaultValue: [Anchor<CGRect>] { [] }

    static func reduce(value: inout [Anchor<CGRect>], nextValue: () -> [Anchor<CGRect>]) {
        value.append(contentsOf: nextValue())
    }
}

extension View {
    fileprivate func reportsFactRow() -> some View {
        anchorPreference(key: FactRowFrames.self, value: .bounds) { [$0] }
    }
}

struct FreesideActionButtonStyle: ButtonStyle {
    enum Tone {
        case primary
        case secondary
        case tertiary
        case destructive
    }

    let tone: Tone
    var compact: Bool = false
    var expands: Bool = true

    func makeBody(configuration: Configuration) -> some View {
        FreesideActionButtonBody(
            tone: tone, compact: compact, expands: expands, configuration: configuration)
    }
}

private struct FreesideActionButtonBody: View {
    typealias Tone = FreesideActionButtonStyle.Tone

    let tone: Tone
    let compact: Bool
    let expands: Bool
    let configuration: ButtonStyleConfiguration
    @State private var isHovered = false
    @Environment(\.isEnabled) private var isEnabled
    @Environment(\.isFocused) private var isFocused
    @Environment(\.dynamicTypeSize) private var dynamicTypeSize
    @Environment(\.readerTreatment) private var readerTreatment

    private let shape = RoundedRectangle(cornerRadius: 6)
    private let ladder = FreesideLadder.current

    var body: some View {
        configuration.label
            .font(readerTreatment ? FreesideFont.readerAction : FreesideFont.actionLabel)
            .foregroundStyle(labelColor)
            .lineLimit(2)
            .fixedSize(horizontal: false, vertical: true)
            .padding(.horizontal, ladder.actionPadding.width)
            .padding(.vertical, verticalPadding)
            .frame(minHeight: minHeight)
            .frame(maxWidth: hugsLabel ? nil : .infinity)
            .background(shape.fill(fillColor))
            .overlay(shape.strokeBorder(borderColor, lineWidth: 1))
            .overlay(
                shape.inset(by: -3)
                    .strokeBorder(isFocused && isEnabled ? Color.accentBorder : .clear, lineWidth: 1)
            )
            .contentShape(shape)
            .onHover { isHovered = $0 }
    }

    private var hugsLabel: Bool {
        tone == .tertiary || !expands
    }

    private var verticalPadding: CGFloat {
        if compact { return 4 }
        return ladder.actionPadding.height + (dynamicTypeSize.isAccessibilitySize ? 5 : 0)
    }

    private var minHeight: CGFloat {
        if compact { return 28 }
        return dynamicTypeSize.isAccessibilitySize
            ? ladder.accessibilityActionHeight : ladder.actionHeight
    }

    private var labelColor: Color {
        guard isEnabled else { return .inkFaint }
        switch tone {
        case .primary: return .ground2
        case .secondary: return .ink
        case .tertiary: return .inkDim
        case .destructive: return .waxText
        }
    }

    private var borderColor: Color {
        guard isEnabled else {
            return tone == .tertiary || (readerTreatment && tone == .primary) ? .clear : .rule
        }
        switch tone {
        case .primary: return .accentBorder
        case .secondary: return readerTreatment ? .secondaryBorder : .ruleStrong
        case .tertiary: return .clear
        case .destructive: return .waxText
        }
    }

    private var fillColor: Color {
        guard isEnabled else { return readerTreatment && tone == .primary ? .ground3 : .clear }
        if tone == .primary { return .accentText }
        if configuration.isPressed { return .accentWashSoft }
        if isHovered { return .hover }
        return tone == .tertiary ? .clear : .ground2
    }
}

struct FreesideSheetHeader: View {
    var eyebrow: String? = nil
    var chip: StateChip? = nil
    let ask: String
    var consequence: String? = nil
    var binding: String? = nil
    var askLineLimit: Int? = 2

    var body: some View {
        VStack(alignment: .leading, spacing: 6) {
            if let eyebrow {
                if let chip {
                    CardEyebrow(keyword: eyebrow) { chip }
                } else {
                    KeywordLabel(text: eyebrow)
                }
            }
            Text(ask)
                .font(FreesideFont.sheetAsk)
                .foregroundStyle(Color.ink)
                .lineLimit(askLineLimit)
                .accessibilityAddTraits(.isHeader)
            if let consequence {
                Text(consequence)
                    .font(FreesideFont.callout)
                    .foregroundStyle(Color.inkDim)
            }
            if let binding {
                Text(binding)
                    .font(FreesideFont.monoValue)
                    .foregroundStyle(Color.inkDim)
            }
        }
        .fixedSize(horizontal: false, vertical: true)
        .frame(maxWidth: .infinity, alignment: .leading)
        .padding(16)
    }
}

struct FreesideSheetActionRow: View {
    let submitLabel: String
    var tone: FreesideActionButtonStyle.Tone = .primary
    var submitHint: String? = nil
    var isSubmitEnabled: Bool = true
    var submitsOnReturn = true
    let submit: () -> Void
    let cancel: (() -> Void)?
    @Environment(\.dynamicTypeSize) private var dynamicTypeSize

    static func done(_ dismiss: @escaping () -> Void) -> FreesideSheetActionRow {
        FreesideSheetActionRow(submitLabel: "Done", tone: .secondary, submit: dismiss, cancel: nil)
    }

    var body: some View {
        VStack(spacing: 0) {
            Divider()
            content
                .padding(.horizontal, 16)
                .padding(.vertical, 12)
        }
    }

    @ViewBuilder private var content: some View {
        if let cancel {
            if dynamicTypeSize.isAccessibilitySize {
                VStack(spacing: 12) {
                    submitButton(expands: true)
                    cancelButton(cancel).frame(maxWidth: .infinity)
                }
            } else {
                HStack(spacing: 10) {
                    cancelButton(cancel)
                    submitButton(expands: true)
                }
            }
        } else {
            HStack(spacing: 0) {
                Spacer(minLength: 0)
                submitButton(expands: dynamicTypeSize.isAccessibilitySize)
            }
            .background(
                Button("", action: submit)
                    .buttonStyle(.plain)
                    .keyboardShortcut(.cancelAction)
                    .frame(width: 0, height: 0)
                    .opacity(0)
                    .accessibilityHidden(true)
            )
        }
    }

    private func cancelButton(_ cancel: @escaping () -> Void) -> some View {
        Button("Cancel", action: cancel)
            .buttonStyle(FreesideActionButtonStyle(tone: .secondary))
            .keyboardShortcut(.cancelAction)
    }

    private func submitButton(expands: Bool) -> some View {
        Button(submitLabel, action: submit)
            .buttonStyle(
                FreesideActionButtonStyle(tone: tone, expands: expands)
            )
            .keyboardShortcut(submitsOnReturn ? .defaultAction : nil)
            .disabled(!isSubmitEnabled)
            .accessibilityHint(submitHint ?? "")
    }
}

struct CapacityMeter: View {
    let left: Int
    let level: UsageDisplay.WindowCapacity.Level

    var body: some View {
        Gauge(value: Double(left), in: 0...100) {
            Text("Left")
        } currentValueLabel: {
            Text(level == .usedUp ? "Used up" : "\(left)% left")
        }
        .gaugeStyle(CapacityGaugeStyle(level: level))
    }
}

struct CapacityGaugeStyle: GaugeStyle {
    let level: UsageDisplay.WindowCapacity.Level

    func makeBody(configuration: Configuration) -> some View {
        MeterTrack(
            fraction: configuration.value,
            fill: level == .usedUp ? nil : (level == .low ? Color.waxText : Color.accentText)
        )
        .overlay {
            if level == .usedUp {
                Capsule().strokeBorder(Color.waxText, lineWidth: 1.5)
            }
        }
    }
}

struct MeterTrack: View {
    let fraction: Double
    let fill: Color?

    var body: some View {
        Capsule()
            .fill(Color.ground3)
            .overlay(alignment: .leading) {
                if let fill {
                    GeometryReader { proxy in
                        Capsule()
                            .fill(fill)
                            .frame(width: proxy.size.width * fraction)
                    }
                }
            }
            .frame(height: 10)
    }
}

struct CapacityBlock: View {
    let capacity: UsageDisplay.WindowCapacity
    let observation: (text: String, instant: Date)?
    let historical: Bool
    let resetLine: String?

    var body: some View {
        VStack(alignment: .leading, spacing: 6) {
            ViewThatFits(in: .horizontal) {
                HStack(alignment: .firstTextBaseline, spacing: 12) {
                    name
                    Spacer(minLength: 0)
                    value
                }
                VStack(alignment: .leading, spacing: 3) {
                    name
                    value
                }
            }
            if let observation {
                Text(observation.text)
                    .font(FreesideFont.trailingSummary)
                    .foregroundStyle(Color.inkDim)
                    .fixedSize(horizontal: false, vertical: true)
                    .exactInstant(observation.instant)
            }
            if let resetLine {
                reset(resetLine)
            }
            if let left = capacity.left {
                CapacityMeter(left: left, level: capacity.level)
                    .opacity(historical ? 0.4 : 1)
                    .accessibilityHidden(true)
            }
        }
        .frame(maxWidth: .infinity, alignment: .leading)
        .accessibilityElement(children: .combine)
    }

    private var name: some View {
        Text(capacity.name)
            .font(capacity.nameIsWindowID ? FreesideFont.monoValue : FreesideFont.factLabel)
            .foregroundStyle(Color.ink)
    }

    private var value: some View {
        Text(capacity.value)
            .font(FreesideFont.monoValue)
            .foregroundStyle(historical ? Color.inkDim : valueColor)
    }

    @ViewBuilder private func reset(_ line: String) -> some View {
        let text = Text(line)
            .font(FreesideFont.trailingSummary)
            .foregroundStyle(Color.inkDim)
            .fixedSize(horizontal: false, vertical: true)
        if let resetsAt = capacity.resetsAt {
            text.exactInstant(resetsAt)
        } else {
            text
        }
    }

    private var valueColor: Color {
        switch capacity.level {
        case .low, .usedUp: .waxText
        case .noReading: .inkDim
        case .fine: .ink
        }
    }
}

struct ComposerChip: View {
    let glyph: String
    let text: String
    var isOpen = false
    @Environment(\.isEnabled) private var isEnabled

    var body: some View {
        HStack(alignment: .firstTextBaseline, spacing: 6) {
            Text(glyph)
                .font(FreesideFont.trailingSummary)
                .foregroundStyle(Color.inkDim)
                .accessibilityHidden(true)
            Text(text)
                .font(FreesideFont.trailingSummary)
                .foregroundStyle(isEnabled ? Color.ink : Color.inkFaint)
            ComposerChevron(pointsUp: isOpen)
        }
        .padding(.vertical, 3)
        .padding(.leading, 8)
        .padding(.trailing, 10)
        .composerPill(isActive: isOpen)
        .accessibilityElement(children: .combine)
    }
}

struct RoleChip: View {
    let role: String
    let value: String?
    var defaultValue: String? = nil
    var isActive = false

    var body: some View {
        ViewThatFits(in: .horizontal) {
            HStack(alignment: .firstTextBaseline, spacing: 6) {
                keyword
                valueText
                ComposerChevron()
            }
            HStack(alignment: .lastTextBaseline, spacing: 6) {
                VStack(alignment: .leading, spacing: 2) {
                    keyword
                    valueText
                }
                ComposerChevron()
            }
        }
        .padding(.vertical, 3)
        .padding(.horizontal, 10)
        .composerPill(isActive: isActive)
        .accessibilityElement(children: .combine)
    }

    private var keyword: some View {
        KeywordLabel(text: role, color: value == nil ? .inkFaint : .inkDim)
    }

    private var valueText: some View {
        Text(value ?? defaultValue ?? "Default")
            .font(FreesideFont.trailingSummary)
            .foregroundStyle(value == nil ? Color.inkDim : Color.ink)
    }
}

struct RoleRow: View {
    let role: String
    let value: [String]?
    var defaultValue: [String]? = nil
    var isActive = false

    var body: some View {
        VStack(alignment: .leading, spacing: 2) {
            HStack(alignment: .firstTextBaseline, spacing: 6) {
                KeywordLabel(text: role, color: value == nil ? .inkFaint : .inkDim)
                Spacer(minLength: 0)
                ComposerChevron()
            }
            ForEach(Array((value ?? defaultValue ?? ["Default"]).enumerated()), id: \.offset) { _, line in
                Text(line)
                    .font(FreesideFont.trailingSummary)
                    .foregroundStyle(value == nil ? Color.inkDim : Color.ink)
                    .fixedSize(horizontal: false, vertical: true)
            }
        }
        .padding(.top, 7)
        .padding(.bottom, 8)
        .padding(.horizontal, 10)
        .frame(maxWidth: .infinity, alignment: .leading)
        .background(isActive ? Color.accentWash : Color.clear)
        .contentShape(Rectangle())
        .accessibilityElement(children: .combine)
    }
}

private struct ComposerChevron: View {
    var pointsUp = false

    var body: some View {
        Image(systemName: pointsUp ? "chevron.up" : "chevron.down")
            .font(.system(size: 9, weight: .semibold))
            .foregroundStyle(Color.inkDim)
            .accessibilityHidden(true)
    }
}

extension View {
    func composerPill(isActive: Bool) -> some View {
        background(Capsule().fill(isActive ? Color.accentWash : Color.ground2))
            .overlay(Capsule().strokeBorder(isActive ? Color.accentBorder : Color.secondaryBorder, lineWidth: 1))
    }
}

extension View {
    func freesideSheetPresentation() -> some View {
        #if os(iOS)
            presentationDragIndicator(.visible)
        #else
            self
        #endif
    }

    func freesideHover(cornerRadius: CGFloat = 6) -> some View {
        modifier(FreesideHover(cornerRadius: cornerRadius))
    }

    func freesideFocusRing(cornerRadius: CGFloat = 6, outset: CGFloat = 3) -> some View {
        modifier(FreesideFocusRing(cornerRadius: cornerRadius, outset: outset))
    }

    func quoteSurface(wash: Color = .quoteWash, cornerRadius: CGFloat = 6) -> some View {
        padding(.leading, 3)
            .background(alignment: .leading) { Color.quoteRule.frame(width: 3) }
            .background(wash)
            .clipShape(RoundedRectangle(cornerRadius: cornerRadius))
    }

    func freesideCard(border: Color = .rule, dashed: Bool = false, cornerRadius: CGFloat = 8) -> some View {
        background(RoundedRectangle(cornerRadius: cornerRadius).fill(Color.ground2))
            .overlay(
                RoundedRectangle(cornerRadius: cornerRadius)
                    .strokeBorder(border, style: StrokeStyle(lineWidth: 1, dash: dashed ? [4, 3] : []))
            )
    }
}

private struct FreesideHover: ViewModifier {
    let cornerRadius: CGFloat
    @State private var isHovered = false
    @Environment(\.isEnabled) private var isEnabled

    func body(content: Content) -> some View {
        content
            .background(
                RoundedRectangle(cornerRadius: cornerRadius)
                    .fill(isHovered && isEnabled ? Color.hover : .clear)
            )
            .onHover { isHovered = $0 }
    }
}

private struct FreesideFocusRing: ViewModifier {
    let cornerRadius: CGFloat
    let outset: CGFloat
    @FocusState private var isFocused: Bool

    func body(content: Content) -> some View {
        content
            .focused($isFocused)
            .focusEffectDisabled()
            .overlay(
                RoundedRectangle(cornerRadius: cornerRadius)
                    .strokeBorder(isFocused ? Color.accentBorder : .clear, lineWidth: 1)
                    .padding(-outset)
            )
    }
}

enum FreesideNavigationChrome {
    @MainActor
    static func apply() {
        #if canImport(UIKit)
            let appearance = UINavigationBar.appearance()
            if let large = UIFont(name: "FreesideSerif-Medium", size: 30) {
                appearance.largeTitleTextAttributes = [
                    .font: UIFontMetrics(forTextStyle: .largeTitle).scaledFont(for: large)
                ]
            }
            if let inline = UIFont(name: "FreesideSerif-Medium", size: 18) {
                appearance.titleTextAttributes = [
                    .font: UIFontMetrics(forTextStyle: .headline).scaledFont(for: inline)
                ]
            }
        #endif
    }
}
