import SwiftUI

extension LaunchInputs {
    public var colorScheme: ColorScheme? {
        switch colorSchemeRaw {
        case "light": .light
        case "dark": .dark
        default: nil
        }
    }

    public var dynamicTypeSize: DynamicTypeSize? {
        switch dynamicTypeSizeRaw {
        case "x-small": .xSmall
        case "small": .small
        case "medium": .medium
        case "large": .large
        case "x-large": .xLarge
        case "xx-large": .xxLarge
        case "xxx-large": .xxxLarge
        case "ax1": .accessibility1
        case "ax2": .accessibility2
        case "ax3": .accessibility3
        case "ax4": .accessibility4
        case "ax5": .accessibility5
        default: nil
        }
    }
}
