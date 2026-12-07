import Foundation
import Testing

@testable import FreesideCore

@Suite struct DesignContrastTests {
    enum Cut: String, CaseIterable {
        case day
        case dusk
        case dayIC
        case duskIC
    }

    private struct Pair {
        let foregroundName: String
        let foreground: FreesideColorCuts
        let backgroundName: String
        let background: FreesideColorCuts
        let minimum: Double
    }

    @Test func everyUsedSemanticPairMeetsItsContrastThreshold() {
        #expect(FreesidePalette.rule.dayIC == FreesidePalette.ruleStrong.day)
        #expect(FreesidePalette.rule.duskIC == FreesidePalette.ruleStrong.dusk)
        #expect(FreesidePalette.secondaryBorder.dayIC == FreesidePalette.ruleStrong.day)
        #expect(FreesidePalette.secondaryBorder.duskIC == FreesidePalette.ruleStrong.dusk)
        #expect(FreesidePalette.inkFaint.dayIC == FreesidePalette.inkDim.day)
        #expect(FreesidePalette.inkFaint.duskIC == FreesidePalette.inkDim.dusk)
        #expect(FreesidePalette.itemBorder.dayIC == FreesidePalette.ruleStrong.day)
        #expect(FreesidePalette.itemBorder.duskIC == FreesidePalette.ruleStrong.dusk)

        for pair in Self.usedPairs {
            for cut in Cut.allCases {
                let ratio = contrastRatio(pair.foreground[cut], pair.background[cut])
                #expect(
                    ratio >= pair.minimum,
                    "\(pair.foregroundName) on \(pair.backgroundName), \(cut.rawValue): \(ratio) < \(pair.minimum)"
                )
            }
        }
    }

    private static let usedPairs: [Pair] = [
        text("ink", FreesidePalette.ink, on: "ground", FreesidePalette.ground),
        text("ink", FreesidePalette.ink, on: "ground2", FreesidePalette.ground2),
        text("ink", FreesidePalette.ink, on: "ground3", FreesidePalette.ground3),
        text(
            "ink", FreesidePalette.ink, on: "sidebarGround", FreesidePalette.sidebarGround),
        text(
            "ink", FreesidePalette.ink, on: "accentWashSoft",
            FreesidePalette.accentWashSoft),
        text("inkDim", FreesidePalette.inkDim, on: "ground", FreesidePalette.ground),
        text("inkDim", FreesidePalette.inkDim, on: "ground2", FreesidePalette.ground2),
        text("inkDim", FreesidePalette.inkDim, on: "ground3", FreesidePalette.ground3),
        text(
            "inkDim", FreesidePalette.inkDim, on: "sidebarGround",
            FreesidePalette.sidebarGround),
        text(
            "inkDim", FreesidePalette.inkDim, on: "accentWash", FreesidePalette.accentWash),
        text("inkDim", FreesidePalette.inkDim, on: "waxWash", FreesidePalette.waxWash),
        text(
            "inkDim", FreesidePalette.inkDim, on: "neutralWash", FreesidePalette.neutralWash),
        text("ground2", FreesidePalette.ground2, on: "accentText", FreesidePalette.accentText),

        text(
            "accentText", FreesidePalette.accentText, on: "ground", FreesidePalette.ground),
        text(
            "accentText", FreesidePalette.accentText, on: "ground2", FreesidePalette.ground2),
        text(
            "accentText", FreesidePalette.accentText, on: "ground3", FreesidePalette.ground3),
        text(
            "accentText", FreesidePalette.accentText, on: "sidebarGround",
            FreesidePalette.sidebarGround),
        text(
            "accentText", FreesidePalette.accentText, on: "accentWash",
            FreesidePalette.accentWash),
        text(
            "accentText", FreesidePalette.accentText, on: "accentWashSoft",
            FreesidePalette.accentWashSoft),
        text("waxText", FreesidePalette.waxText, on: "ground", FreesidePalette.ground),
        text("waxText", FreesidePalette.waxText, on: "ground2", FreesidePalette.ground2),
        text("waxText", FreesidePalette.waxText, on: "ground3", FreesidePalette.ground3),
        text(
            "waxText", FreesidePalette.waxText, on: "sidebarGround",
            FreesidePalette.sidebarGround),
        text("waxText", FreesidePalette.waxText, on: "waxWash", FreesidePalette.waxWash),
        text("waterText", FreesidePalette.waterText, on: "ground", FreesidePalette.ground),
        text(
            "waterText", FreesidePalette.waterText, on: "ground2", FreesidePalette.ground2),
        text(
            "waterText", FreesidePalette.waterText, on: "waterWash",
            FreesidePalette.waterWash),

        text("ink", FreesidePalette.ink, on: "quoteWash", FreesidePalette.quoteWash),
        text("inkDim", FreesidePalette.inkDim, on: "quoteWash", FreesidePalette.quoteWash),
        text(
            "accentText", FreesidePalette.accentText, on: "quoteWash",
            FreesidePalette.quoteWash),
        text("ink", FreesidePalette.ink, on: "accentWash", FreesidePalette.accentWash),
        text(
            "ink", FreesidePalette.ink, on: "noticeAccentWash",
            FreesidePalette.noticeAccentWash),
        text(
            "inkDim", FreesidePalette.inkDim, on: "noticeAccentWash",
            FreesidePalette.noticeAccentWash),
        text(
            "accentText", FreesidePalette.accentText, on: "noticeAccentWash",
            FreesidePalette.noticeAccentWash),
        text("ink", FreesidePalette.ink, on: "noticeWaxWash", FreesidePalette.noticeWaxWash),
        text(
            "inkDim", FreesidePalette.inkDim, on: "noticeWaxWash",
            FreesidePalette.noticeWaxWash),
        text(
            "waxText", FreesidePalette.waxText, on: "noticeWaxWash",
            FreesidePalette.noticeWaxWash),
        text("ink", FreesidePalette.ink, on: "neutralWash", FreesidePalette.neutralWash),

        text("ink", FreesidePalette.ink, on: "hover", FreesidePalette.hover),
        text("inkDim", FreesidePalette.inkDim, on: "hover", FreesidePalette.hover),
        text("accentText", FreesidePalette.accentText, on: "hover", FreesidePalette.hover),
        text("waxText", FreesidePalette.waxText, on: "hover", FreesidePalette.hover),
        text(
            "inkDim", FreesidePalette.inkDim, on: "accentWashSoft",
            FreesidePalette.accentWashSoft),
        text(
            "waxText", FreesidePalette.waxText, on: "accentWashSoft",
            FreesidePalette.accentWashSoft),
        text("waxText", FreesidePalette.waxText, on: "accentWash", FreesidePalette.accentWash),

        text("diffAdd", FreesidePalette.diffAdd, on: "ground", FreesidePalette.ground),
        text("diffAdd", FreesidePalette.diffAdd, on: "ground2", FreesidePalette.ground2),
        text(
            "diffAdd", FreesidePalette.diffAdd, on: "diffAddWash",
            FreesidePalette.diffAddWash),
        text("diffRemove", FreesidePalette.diffRemove, on: "ground", FreesidePalette.ground),
        text(
            "diffRemove", FreesidePalette.diffRemove, on: "ground2", FreesidePalette.ground2),
        text(
            "diffRemove", FreesidePalette.diffRemove, on: "diffRemoveWash",
            FreesidePalette.diffRemoveWash),

        text("ink", FreesidePalette.ink, on: "factStripe", FreesidePalette.factStripe),
        text("inkDim", FreesidePalette.inkDim, on: "factStripe", FreesidePalette.factStripe),
        text(
            "accentText", FreesidePalette.accentText, on: "factStripe",
            FreesidePalette.factStripe),
        text("waxText", FreesidePalette.waxText, on: "factStripe", FreesidePalette.factStripe),
        text("diffAdd", FreesidePalette.diffAdd, on: "factStripe", FreesidePalette.factStripe),
        text(
            "diffRemove", FreesidePalette.diffRemove, on: "factStripe",
            FreesidePalette.factStripe),

        disabledText("inkFaint", FreesidePalette.inkFaint, on: "ground", FreesidePalette.ground),
        disabledText(
            "inkFaint", FreesidePalette.inkFaint, on: "ground2", FreesidePalette.ground2),
        disabledText(
            "inkFaint", FreesidePalette.inkFaint, on: "ground3", FreesidePalette.ground3),

        border(
            "accentBorder", FreesidePalette.accentBorder, on: "ground",
            FreesidePalette.ground),
        border(
            "accentBorder", FreesidePalette.accentBorder, on: "ground2",
            FreesidePalette.ground2),
        border(
            "accentBorder", FreesidePalette.accentBorder, on: "ground3",
            FreesidePalette.ground3),
        border(
            "accentBorder", FreesidePalette.accentBorder, on: "sidebarGround",
            FreesidePalette.sidebarGround),
        border(
            "accentBorder", FreesidePalette.accentBorder, on: "accentWash",
            FreesidePalette.accentWash),
        border(
            "ruleStrong", FreesidePalette.ruleStrong, on: "ground", FreesidePalette.ground),
        border(
            "ruleStrong", FreesidePalette.ruleStrong, on: "ground2", FreesidePalette.ground2),
        border(
            "ruleStrong", FreesidePalette.ruleStrong, on: "ground3", FreesidePalette.ground3),
        border(
            "ruleStrong", FreesidePalette.ruleStrong, on: "sidebarGround",
            FreesidePalette.sidebarGround),

        border(
            "quoteRule", FreesidePalette.quoteRule, on: "quoteWash", FreesidePalette.quoteWash),

        fill("accentText", FreesidePalette.accentText, on: "ground3", FreesidePalette.ground3),
        fill("waxText", FreesidePalette.waxText, on: "ground3", FreesidePalette.ground3),

        text("ink", FreesidePalette.ink, on: "accentWash", FreesidePalette.accentWash),
        disabledText(
            "inkFaint", FreesidePalette.inkFaint, on: "accentWash", FreesidePalette.accentWash),

    ]

    private static func text(
        _ foregroundName: String, _ foreground: FreesideColorCuts,
        on backgroundName: String, _ background: FreesideColorCuts
    ) -> Pair {
        Pair(
            foregroundName: foregroundName, foreground: foreground,
            backgroundName: backgroundName, background: background, minimum: 4.5)
    }

    private static func disabledText(
        _ foregroundName: String, _ foreground: FreesideColorCuts,
        on backgroundName: String, _ background: FreesideColorCuts
    ) -> Pair {
        Pair(
            foregroundName: foregroundName, foreground: foreground,
            backgroundName: backgroundName, background: background, minimum: 3)
    }

    private static func border(
        _ foregroundName: String, _ foreground: FreesideColorCuts,
        on backgroundName: String, _ background: FreesideColorCuts
    ) -> Pair {
        Pair(
            foregroundName: foregroundName, foreground: foreground,
            backgroundName: backgroundName, background: background, minimum: 3)
    }

    private static func fill(
        _ foregroundName: String, _ foreground: FreesideColorCuts,
        on backgroundName: String, _ background: FreesideColorCuts
    ) -> Pair {
        Pair(
            foregroundName: foregroundName, foreground: foreground,
            backgroundName: backgroundName, background: background, minimum: 3)
    }

    private func contrastRatio(_ lhs: UInt32, _ rhs: UInt32) -> Double {
        let left = relativeLuminance(lhs)
        let right = relativeLuminance(rhs)
        return (max(left, right) + 0.05) / (min(left, right) + 0.05)
    }

    private func relativeLuminance(_ hex: UInt32) -> Double {
        let red = linear(Double((hex >> 16) & 0xFF) / 255)
        let green = linear(Double((hex >> 8) & 0xFF) / 255)
        let blue = linear(Double(hex & 0xFF) / 255)
        return 0.2126 * red + 0.7152 * green + 0.0722 * blue
    }

    private func linear(_ component: Double) -> Double {
        component <= 0.04045
            ? component / 12.92
            : pow((component + 0.055) / 1.055, 2.4)
    }
}

extension FreesideColorCuts {
    subscript(cut: DesignContrastTests.Cut) -> UInt32 {
        switch cut {
        case .day: day
        case .dusk: dusk
        case .dayIC: dayIC
        case .duskIC: duskIC
        }
    }
}
